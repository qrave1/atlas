// Package store persists the single-owner bot state in SQLite.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/qrave1/atlas/internal/model"
	_ "modernc.org/sqlite"
)

type Store struct{ db *sql.DB }

func New(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	// A single durable snapshot is sufficient for one owner and one sequential worker.
	_, err = db.ExecContext(ctx, `PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;
	CREATE TABLE IF NOT EXISTS state (id INTEGER PRIMARY KEY CHECK(id=1), value BLOB NOT NULL);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db}
	_, err = s.Load(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		state := model.State{InstallationID: NewID(), Tasks: map[string]model.Task{}, TaskOperations: map[string]string{}, TaskStorageVersion: 2}
		err = s.Save(ctx, state)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func (s *Store) Load(ctx context.Context) (model.State, error) {
	var raw []byte
	var state model.State
	if err := s.db.QueryRowContext(ctx, "SELECT value FROM state WHERE id=1").Scan(&raw); err != nil {
		return state, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, err
	}
	migrated := false
	if state.TaskStorageVersion == 0 {
		// Old snapshots had no local task data; start the local planner with an empty task set.
		state.Tasks = map[string]model.Task{}
		state.TaskOperations = map[string]string{}
		state.TaskPending = nil
		state.DailyPlanIDs = nil
		state.RescheduleTaskID = ""
		state.TaskStorageVersion = 1
		migrated = true
	}
	if state.Tasks == nil {
		state.Tasks = map[string]model.Task{}
	}
	if state.TaskOperations == nil {
		state.TaskOperations = map[string]string{}
	}
	if state.TaskStorageVersion < 2 {
		parents := make(map[string]bool)
		for _, task := range state.Tasks {
			if task.ParentID != "" {
				parents[task.ParentID] = true
			}
		}
		for id, task := range state.Tasks {
			if task.Type == "" {
				task.Type = "task"
				if parents[id] {
					task.Type = "epic"
					if task.Status == "needsAction" {
						task.Status = "active"
					}
				}
				state.Tasks[id] = task
			}
		}
		state.TaskStorageVersion = 2
		migrated = true
	}
	if migrated {
		migrated, err := json.Marshal(state)
		if err != nil {
			return state, err
		}
		if _, err = s.db.ExecContext(ctx, "UPDATE state SET value=? WHERE id=1", migrated); err != nil {
			return state, err
		}
	}
	if id := conversationID(ctx); id != 0 {
		state.DefaultConversation = conversationFrom(state)
		useConversation(&state, state.Conversations[id])
	}
	return state, nil
}

func conversationFrom(state model.State) model.Conversation {
	return model.Conversation{History: state.History, TaskPending: state.TaskPending, RescheduleTaskID: state.RescheduleTaskID, EpicInputID: state.EpicInputID, EpicInputMode: state.EpicInputMode, QuickAddPending: state.QuickAddPending}
}

func useConversation(state *model.State, conversation model.Conversation) {
	state.History = conversation.History
	state.TaskPending = conversation.TaskPending
	state.RescheduleTaskID = conversation.RescheduleTaskID
	state.EpicInputID = conversation.EpicInputID
	state.EpicInputMode = conversation.EpicInputMode
	state.QuickAddPending = conversation.QuickAddPending
}

func (s *Store) Save(ctx context.Context, state model.State) error {
	if id := conversationID(ctx); id != 0 {
		if state.Conversations == nil {
			state.Conversations = make(map[int]model.Conversation)
		}
		state.Conversations[id] = conversationFrom(state)
		useConversation(&state, state.DefaultConversation)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO state(id,value) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET value=excluded.value", raw)
	return err
}

func (s *Store) Close() error { return s.db.Close() }
