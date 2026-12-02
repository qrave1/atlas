package service

import (
	"context"
	"fmt"

	"github.com/qrave1/atlas/internal/config"
	"github.com/qrave1/atlas/internal/model"
	"github.com/qrave1/atlas/internal/store"
	tele "gopkg.in/telebot.v4"
)

func (b *Bot) setupTopics(ctx context.Context) (model.Reply, error) {
	state, err := b.repo.Load(ctx)
	if err != nil {
		return model.Reply{}, err
	}
	for _, topic := range []struct {
		name string
		id   *int
	}{
		{"Входящие", &state.Topics.Inbox},
		{"План и напоминания", &state.Topics.Plan},
		{"Эпики", &state.Topics.Epics},
	} {
		if *topic.id != 0 {
			continue
		}
		var created *tele.Topic
		err := retryTelegram(ctx, func() error {
			var err error
			created, err = b.telegram.CreateTopic(&tele.Chat{ID: config.OwnerID}, &tele.Topic{Name: topic.name})
			return err
		})
		if err != nil {
			b.log.Warn("Topic setup failed", "topic", topic.name, "error", err)
			return model.Reply{Text: fmt.Sprintf("Не удалось создать тему «%s». Проверь, что режим тем включён в BotFather, и повтори /setup_topics.", topic.name)}, nil
		}
		if created == nil || created.ThreadID <= 0 {
			return model.Reply{}, fmt.Errorf("Telegram returned no thread ID for %s", topic.name)
		}
		*topic.id = created.ThreadID
		if err := b.repo.Save(ctx, state); err != nil {
			return model.Reply{}, err
		}
	}
	return model.Reply{Text: "Темы подключены: «Входящие», «План и напоминания», «Эпики». Задачи можно отправлять из любой темы."}, nil
}

func topicContext(ctx context.Context, id int) context.Context {
	return store.WithConversation(context.WithValue(ctx, topicKey{}, id), id)
}

type topicKey struct{}

func conversationTopic(ctx context.Context) int {
	id, _ := ctx.Value(topicKey{}).(int)
	return id
}
