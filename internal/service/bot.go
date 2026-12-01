package service

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strings"
	"syscall"
	"time"

	tele "gopkg.in/telebot.v4"

	"github.com/qrave1/atlas/internal/config"
	"github.com/qrave1/atlas/internal/model"
)

// Telebot does not accept a context on API calls. Cancel requests when Atlas stops.
func newTelegram(ctx context.Context, settings tele.Settings, logger *slog.Logger) (*tele.Bot, error) {
	client := *settings.Client
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = telegramTransport{ctx: ctx, base: base, logger: logger}
	settings.Client = &client
	var api *tele.Bot
	started := time.Now()
	err := retryTelegram(ctx, func() error {
		var err error
		api, err = tele.NewBot(settings)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("Telegram startup check (getMe): %w", err)
	}
	if !settings.Offline {
		if api.Me == nil || api.Me.ID == 0 {
			return nil, errors.New("invalid getMe response")
		}
		logger.Info("Telegram connectivity check passed", "method", "getMe", "duration_ms", time.Since(started).Milliseconds())
	}
	return api, nil
}

type telegramTransport struct {
	ctx    context.Context
	base   http.RoundTripper
	logger *slog.Logger
}

type telegramFailure struct{ reason string }

func (e telegramFailure) Error() string { return e.reason }

func networkFailure(err error) error {
	var tlsErr *tls.CertificateVerificationError
	var dns *net.DNSError
	var netErr net.Error
	switch {
	case errors.As(err, &tlsErr):
		return telegramFailure{"TLS certificate verification failed"}
	case errors.Is(err, syscall.ECONNRESET):
		return telegramFailure{"Telegram connection reset"}
	case errors.As(err, &dns):
		return telegramFailure{"Telegram connection: DNS lookup failed"}
	case errors.As(err, &netErr) && netErr.Timeout():
		return telegramFailure{"Telegram connection timed out"}
	case errors.Is(err, syscall.ECONNREFUSED):
		return telegramFailure{"Telegram connection refused"}
	default:
		return telegramFailure{"Telegram connection failed during dial or TLS"}
	}
}

func (t telegramTransport) RoundTrip(req *http.Request) (result *http.Response, requestErr error) {
	started := time.Now()
	status := 0
	method := "unknown"
	switch name := path.Base(req.URL.Path); name {
	case "getMe", "deleteWebhook", "getUpdates", "sendMessage", "answerCallbackQuery", "getFile":
		method = name
	}
	if req.Method == http.MethodGet {
		method = "downloadFile"
	}
	defer func() {
		if t.ctx.Err() != nil {
			return
		}
		if requestErr != nil || status == http.StatusTooManyRequests {
			reason := "rate limited"
			if requestErr != nil {
				reason = "request interrupted"
				var failure telegramFailure
				if errors.As(requestErr, &failure) {
					reason = failure.reason
				}
			}
			t.logger.Warn("Telegram request failed", "method", method, "status", status, "duration_ms", time.Since(started).Milliseconds(), "reason", reason)
		}
	}()
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	stop := context.AfterFunc(t.ctx, cancel)
	defer stop()
	if err := t.ctx.Err(); err != nil {
		return nil, err
	}
	resp, err := t.base.RoundTrip(req.Clone(ctx))
	if err != nil {
		return nil, networkFailure(err)
	}
	status = resp.StatusCode
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusTooManyRequests {
		return nil, telegramFailure{fmt.Sprintf("Telegram HTTP %d", resp.StatusCode)}
	}
	limit := int64(4 << 20)
	if req.Method == http.MethodGet {
		limit = maxVoiceBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, telegramFailure{"failed to read Telegram response"}
	}
	if int64(len(data)) > limit || (req.Method != http.MethodGet && !json.Valid(data)) {
		return nil, telegramFailure{"invalid Telegram response"}
	}

	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}

type Transcriber interface {
	Transcribe(context.Context, []byte) (string, error)
}

type Assistant interface {
	Invalidate(context.Context) error
	Text(context.Context, string) (model.Reply, error)
	Tasks(context.Context) (model.Reply, error)
	Epics(context.Context) (model.Reply, error)
	EpicAction(context.Context, string, string) (model.Reply, error)
	Confirm(context.Context, string) (model.Reply, error)
	Cancel(context.Context, string, bool) (model.Reply, error)
	Resume(context.Context) (model.Reply, error)
	Today(context.Context) (model.Reply, error)
	DailyAction(context.Context, string, string) (model.Reply, error)
	Scheduled(context.Context) ([]model.Reply, error)
	ScheduleSent(context.Context, string, string) error
	Reminder(context.Context, string, string) (model.Reply, error)
}

type StateRepository interface {
	Load(context.Context) (model.State, error)
	Save(context.Context, model.State) error
}

type Bot struct {
	telegram    *tele.Bot
	assistant   Assistant
	repo        StateRepository
	transcriber Transcriber
	log         *slog.Logger
}

func New(ctx context.Context, cfg config.Telegram, service Assistant, repo StateRepository, transcriber Transcriber, logger *slog.Logger) (*Bot, error) {
	client := config.HTTPClient(70 * time.Second)
	api, err := newTelegram(ctx, tele.Settings{Token: cfg.Token, Client: client, Updates: 1}, logger)
	if err != nil {
		return nil, err
	}
	return &Bot{api, service, repo, transcriber, logger}, nil
}

func (b *Bot) Run(ctx context.Context) error {

	if err := retryTelegram(ctx, func() error { return b.telegram.RemoveWebhook(false) }); err != nil {
		return fmt.Errorf("deleteWebhook: %w", err)
	}
	for ctx.Err() == nil {
		if err := b.sendScheduled(ctx); err != nil {
			b.log.Warn("Scheduled Telegram message failed", "error", err)
		}
		state, err := b.repo.Load(ctx)
		if err != nil {
			return err
		}
		updates, err := pollUpdates(ctx, b.telegram, state.Offset)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			b.log.Warn("Telegram polling failed", "error", err)
			timer := time.NewTimer(5 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			continue
		}
		if err := b.sendScheduled(ctx); err != nil {
			b.log.Warn("Scheduled Telegram message failed", "error", err)
		}
		for _, u := range updates {
			if int64(u.ID) < state.Offset {
				continue
			}
			// Authorization precedes acknowledgements and all external requests.
			if Authorized(u) {
				opCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
				err = b.handleUpdate(opCtx, u)
				cancel()
				if err != nil {
					return err
				}
			}
			state, err = b.repo.Load(ctx)
			if err != nil {
				return err
			}
			state.Offset = int64(u.ID) + 1
			if err = b.repo.Save(ctx, state); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

func (b *Bot) handleUpdate(ctx context.Context, u tele.Update) error {
	if !Authorized(u) {
		return nil
	}

	var reply model.Reply
	var err error

	if u.Callback != nil {
		if err = retryTelegram(ctx, func() error { return b.telegram.Respond(u.Callback) }); err != nil {
			b.log.Warn("Callback acknowledgement failed", "error", err)
		}
		kind, id, ok := strings.Cut(u.Callback.Data, ":")
		if !ok {
			return nil
		}
		switch kind {
		case "model":
			return b.selectModel(ctx, id)
		case "settings":
			switch id {
			case "open":
				return b.showSettings(ctx)
			case "chat", "speech":
				return b.showModelChoices(ctx, id)
			default:
				return nil
			}
		case "confirm":
			reply, err = b.assistant.Confirm(ctx, id)
		case "cancel":
			reply, err = b.assistant.Cancel(ctx, id, false)
		case "today":
			reply, err = b.assistant.Today(ctx)
		case "daily":
			action, taskID, _ := strings.Cut(id, ":")
			reply, err = b.assistant.DailyAction(ctx, action, taskID)
		case "epic":
			action, epicID, _ := strings.Cut(id, ":")
			reply, err = b.assistant.EpicAction(ctx, action, epicID)
		case "remind":
			action, taskID, _ := strings.Cut(id, ":")
			reply, err = b.assistant.Reminder(ctx, action, taskID)
		case "quick":
			reply, err = b.beginQuickAdd(ctx)
		default:
			return nil
		}
	} else {
		message := u.Message
		text := strings.TrimSpace(message.Text)
		if message.Voice != nil {
			if err = b.assistant.Invalidate(ctx); err != nil {
				return sendReply(ctx, b.telegram, model.Reply{Text: err.Error()})
			}
			if message.Voice.Duration > 300 || message.Voice.FileSize > maxVoiceBytes {
				return sendReply(ctx, b.telegram, model.Reply{Text: "Пришлите голосовое до 5 минут и 20 МБ."})
			}
			if err = sendReply(ctx, b.telegram, model.Reply{Text: "Распознаю голосовое…"}); err != nil {
				return err
			}
			var audio []byte
			audio, err = downloadVoice(ctx, b.telegram, message.Voice.File)
			if err == nil {
				audio, err = convertVoice(ctx, audio)
			}
			if err == nil {
				text, err = b.transcriber.Transcribe(ctx, audio)
			}
			if err != nil {
				b.log.Warn("Voice processing failed", "error", err)
				return sendReply(ctx, b.telegram, model.Reply{Text: "Не удалось распознать голосовое. Повторите или напишите текстом. Предыдущий черновик больше не подтверждается."})
			}
			if err = sendReply(ctx, b.telegram, model.Reply{Text: "Распознано: " + text}); err != nil {
				return err
			}
		}
		switch text {
		case "/start", "/help":
			reply.Text = "Я Atlas, ваш личный помощник и планировщик. Отправьте задачу голосом или текстом. Утренний план — ежедневно в 10:00, обзор — в 22:00 (МСК). Изменения, предложенные AI, записываются после подтверждения.\n\n/today — план на сегодня\n/add — быстро добавить задачу\n/epics — учебные и другие крупные цели\n/settings — настройки моделей\n/tasks — мои задачи\n/cancel — отменить диалог\n/resume — продолжить прерванную запись\n/discard — прекратить оставшиеся действия без отката уже выполненных"
		case "/settings", "/models":
			return b.showSettings(ctx)
		case "/epics":
			reply, err = b.assistant.Epics(ctx)
		case "/tasks":
			reply, err = b.assistant.Tasks(ctx)
		case "/add":
			reply, err = b.beginQuickAdd(ctx)
		case "/cancel":
			reply, err = b.assistant.Cancel(ctx, "", false)
		case "/discard":
			reply, err = b.assistant.Cancel(ctx, "", true)
		case "/resume":
			reply, err = b.assistant.Resume(ctx)
		default:
			if text == "" {
				reply.Text = "Поддерживаются текст и голосовые сообщения."
			} else {
				state, loadErr := b.repo.Load(ctx)
				if loadErr != nil {
					return loadErr
				}
				if state.QuickAddPending {
					state.QuickAddPending = false
					if err = b.repo.Save(ctx, state); err != nil {
						return err
					}
					text = "Быстро добавь самостоятельную задачу без родителя. Не задавай уточняющих вопросов о сроке, времени, длительности или эпике, если пользователь сам их не указал. Если достаточно названия, предложи её сразу. Запрос пользователя: " + text
				} else if state.EpicInputMode != "" {
					epicID, mode := state.EpicInputID, state.EpicInputMode
					state.EpicInputID, state.EpicInputMode = "", ""
					if err = b.repo.Save(ctx, state); err != nil {
						return err
					}
					switch mode {
					case "create":
						text = "Создай эпик type=epic: " + text
					case "add":
						text = "Добавь одну задачу в эпик task_id=" + epicID + ": " + text
					case "breakdown":
						text = "Разбей эпик task_id=" + epicID + " на конкретные подзадачи по этому запросу: " + text
					}
				} else if state.RescheduleTaskID != "" {
					taskID := state.RescheduleTaskID
					state.RescheduleTaskID = ""
					if err = b.repo.Save(ctx, state); err != nil {
						return err
					}
					if err = b.assistant.Invalidate(ctx); err != nil {
						return sendReply(ctx, b.telegram, model.Reply{Text: err.Error()})
					}
					text = "Перенеси задачу task_id=" + taskID + " на указанное пользователем время: " + text
				} else if message.Voice != nil {
					text = "Обработай это голосовое как самостоятельную задачу без родителя. Не спрашивай, к какому эпику её привязать; создай обычную задачу, если пользователь явно не попросил добавить её в конкретный эпик. Текст распознавания: " + text
				}
				reply, err = b.assistant.Text(ctx, text)
			}
		}
	}
	if err != nil {
		// Never send upstream response bodies, URLs, API keys, or OAuth tokens.
		b.log.Error("Request processing failed", "error", err)
		state, loadErr := b.repo.Load(ctx)
		if loadErr != nil {
			return loadErr
		}
		if state.TaskPending != nil && state.TaskPending.Status == "applying" {
			reply.Text = "Запись началась. Используйте /resume для продолжения или /discard для остановки оставшихся действий."
		} else {
			reply.Text = "Не удалось обработать запрос. Повторите сообщение. Если идёт запись, используйте /resume."
		}
	}
	return sendReply(ctx, b.telegram, reply)
}

func (b *Bot) sendScheduled(ctx context.Context) error {
	replies, err := b.assistant.Scheduled(ctx)
	if err != nil {
		return err
	}
	for _, reply := range replies {
		if err := sendReply(ctx, b.telegram, reply); err != nil {
			return err
		}
		if reply.Schedule != "" {
			if err := b.assistant.ScheduleSent(ctx, reply.Schedule, reply.ScheduleDate); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *Bot) beginQuickAdd(ctx context.Context) (model.Reply, error) {
	state, err := b.repo.Load(ctx)
	if err != nil {
		return model.Reply{}, err
	}
	state.QuickAddPending = true
	state.EpicInputID, state.EpicInputMode, state.RescheduleTaskID = "", "", ""
	if err := b.repo.Save(ctx, state); err != nil {
		return model.Reply{}, err
	}
	return model.Reply{Text: "Опиши или надиктуй задачу одной фразой. Срок, время, длительность и эпик необязательны; сначала покажу короткий черновик."}, nil
}

func Authorized(u tele.Update) bool {
	var sender *tele.User
	message := u.Message
	if u.Callback != nil {
		sender = u.Callback.Sender
		message = u.Callback.Message
	} else if message != nil {
		sender = message.Sender
	}
	return sender != nil && sender.ID == config.OwnerID && message != nil && message.Chat != nil &&
		message.Chat.ID == config.OwnerID && message.Chat.Type == tele.ChatPrivate
}

// Poll uses the persisted offset. Telebot exposes batch getUpdates only through Raw.
func pollUpdates(ctx context.Context, api *tele.Bot, offset int64) ([]tele.Update, error) {
	var response struct{ Result []tele.Update }
	err := retryTelegram(ctx, func() error {
		data, err := api.Raw("getUpdates", map[string]any{"offset": offset, "timeout": 40, "limit": 10, "allowed_updates": []string{"message", "callback_query"}})
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &response)
	})
	return response.Result, err
}
