package cli

import (
	"strings"
	"testing"
)

// runningShell is a background_tasks entry of a Claude Code Stop input
// for a test run that the turn started in the background.
var runningShell = []any{map[string]any{
	"id": "task-001", "type": "shell", "status": "running",
	"description": "run the tests", "command": "go test ./...",
}}

// endTurnWith ends the turn of w1 with last, the Stop input listing
// background, following each Stop hook block as Claude Code does.
func (r *replay) endTurnWith(last string, background []any) {
	r.t.Helper()
	active := false
	for range stopBlockLimit + 1 {
		res := r.hook(workerPane, "stop", r.turnInput(workerPane, "stop", map[string]any{
			"last_assistant_message": last, "stop_hook_active": active, "background_tasks": background,
		}))
		if res.code != ExitOK {
			r.t.Fatalf("Stop: %+v", res)
		}
		if !strings.HasPrefix(res.stdout, `{"decision":"block"`) {
			return
		}
		active = true
	}
	r.t.Fatalf("the Stop hook did not let the turn end")
}

// A worker ends its turn while a test run it started in the background
// still runs. It is not silent while it waits on that job, though herdr
// lists it as done. When the job ends, Claude Code wakes the session; the
// worker ends that turn with nothing running and files nothing, and the
// silent rule applies again.
func TestMailSweepWorkerWaitingOnItsBackgroundJobIsNotSilent(t *testing.T) {
	r := newReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
	r.ask("Run the full tests")
	r.at = hm(t, "09:00:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "09:01:00"))
	r.prompt(workerPane)
	r.endTurnWith("The tests run in the background; I wait for them.", runningShell)
	r.set("w1", "done")
	r.passTo(hm(t, "09:20:00"))
	for _, line := range r.timeline {
		if strings.Contains(line, " silent ") {
			t.Fatalf("silent while the background job runs:\n%s", strings.Join(r.timeline, "\n"))
		}
	}

	// The job ends and Claude Code wakes the session.
	r.set("w1", "working")
	r.do(hm(t, "09:21:00"))
	r.prompt(workerPane)
	r.endTurnWith("The tests finished.", []any{})
	r.set("w1", "done")
	r.timeline = nil
	r.passTo(hm(t, "09:40:00"))
	silent := false
	for _, line := range r.timeline {
		silent = silent || strings.Contains(line, " silent w1 is done")
	}
	if !silent {
		t.Fatalf("not silent after the background job ended:\n%s", strings.Join(r.timeline, "\n"))
	}
}
