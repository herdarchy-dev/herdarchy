package store_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestTaskIDPersistsInheritsAndIsImmutable(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	now := time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)
	due := now.Add(30 * time.Minute)

	// Invalid task IDs are refused with CodeMailTask.
	for _, bad := range []string{"has space", "line\nbreak", strings.Repeat("a", 129)} {
		err := write(root, now, func(tx *store.Tx) error {
			_, err := tx.Send(store.Message{
				From: "lead", To: "w1", Kind: store.KindAsk, TaskID: bad, Body: "work", Due: &due,
			}, "mail send")
			return err
		})
		var se *store.Error
		if !errors.As(err, &se) || se.Code != store.CodeMailTask {
			t.Fatalf("bad task %q err = %v, want %s", bad, err, store.CodeMailTask)
		}
	}

	var askMsg, blocked, fwd, closeNote store.Message
	var replies []store.Message
	err := write(root, now, func(tx *store.Tx) error {
		var err error
		askMsg, err = tx.Send(store.Message{
			From: "lead", To: "w1", Kind: store.KindAsk, TaskID: "task-42", Body: "Build parser", Due: &due,
		}, "mail send")
		if err != nil {
			return err
		}
		if err := tx.ShowAsk(&askMsg, "hook:stop"); err != nil {
			return err
		}
		filed, err := tx.FileTurnEnd("w1", &askMsg, store.VerdictBlocked, "BLOCKED need schema", "hook:stop")
		if err != nil {
			return err
		}
		blocked = *filed
		fwd, err = tx.Forward("lead", blocked.ID, "meta", "", "mail forward")
		if err != nil {
			return err
		}
		replies, err = tx.Reply("meta", fwd.ID, "Use schema v6.", "mail reply")
		if err != nil {
			return err
		}
		closeNote, err = tx.Close("lead", askMsg.ID, "superseded", "mail close")
		return err
	})
	if err != nil {
		t.Fatalf("write task chain: %v", err)
	}
	for label, m := range map[string]store.Message{
		"ask":       askMsg,
		"blocked":   blocked,
		"forward":   fwd,
		"reply[0]":  replies[0],
		"reply[1]":  replies[1],
		"closeNote": closeNote,
	} {
		if m.TaskID != "task-42" {
			t.Errorf("%s.TaskID = %q, want task-42", label, m.TaskID)
		}
	}

	// task_id is immutable under messages_fixed_fields trigger.
	db, err := sql.Open("sqlite", filepath.Join(root, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE messages SET task_id = 'other' WHERE message_id = ?`, askMsg.ID); err == nil {
		t.Fatal("UPDATE messages.task_id succeeded, want trigger abort")
	}
}
