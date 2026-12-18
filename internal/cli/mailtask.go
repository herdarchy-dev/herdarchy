package cli

import (
	"context"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const (
	taskStatusWorking = "working"
	taskStatusBlocked = "blocked"
	taskStatusDone    = "done"
)

// notifyTask invokes taskCmd best-effort after a store commit for a message
// that carries a task_id. It runs directly (no shell) and ignores failures so
// mail commands and hooks never fail on external task-tracker errors.
func notifyTask(ctx context.Context, env Env, taskCmd, status string, m *store.Message) {
	if taskCmd == "" || status == "" || m == nil || m.TaskID == "" || env.Runner == nil {
		return
	}
	summary := firstLine(m.Body, 200)
	_, _ = env.Runner.Run(ctx, taskCmd, status,
		"--task", m.TaskID,
		"--message", m.ID,
		"--from", m.From,
		"--to", m.To,
		"--", summary)
}

// taskStatusForAnswer returns taskStatusWorking when answering a BLOCKED or
// QUESTION ask (or a forward chain rooted in one, since the worker's task is
// resuming), and taskStatusDone when answering a normal task ask.
func taskStatusForAnswer(s *store.Snapshot, ask *store.Message) (string, error) {
	if ask == nil {
		return "", nil
	}
	cur := ask
	for cur.Kind == store.KindForward && cur.Re != nil {
		parent, err := s.Message(*cur.Re)
		if err != nil {
			return "", err
		}
		if parent == nil {
			break
		}
		cur = parent
	}
	if cur.Kind == store.KindAsk && cur.Re != nil {
		return taskStatusWorking, nil
	}
	return taskStatusDone, nil
}

// firstLine returns the first non-empty line of s, trimmed and cut to n runes.
func firstLine(s string, n int) string {
	for line := range strings.Lines(s) {
		if line = strings.TrimSpace(line); line != "" {
			if r := []rune(line); len(r) > n {
				return string(r[:n-1]) + "…"
			}
			return line
		}
	}
	return ""
}
