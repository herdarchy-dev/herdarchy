package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMailSweepRemoteSourceDisplayNameAndPrintFeed(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.set("lead", "idle")
	r.send(leadPane, "--to", "w-gone", "--ask", "--due", "+30m", "Check remote")
	r.env = map[string]string{"HOME": r.home()}
	defer func() { r.env = nil }()

	code := r.run("mail", "sweep", "--every", "2m",
		"--source", "herdarchy-mail-gpu1",
		"--display-name", "Herdarchy (gpu1)",
		"--print-feed")
	if code != ExitOK {
		t.Fatalf("sweep --print-feed exit = %d, stderr %q", code, r.stderr.String())
	}
	var doc struct {
		Version      int    `json:"version"`
		Source       string `json:"source"`
		DisplayName  string `json:"displayName"`
		Target       string `json:"target"`
		NoExpiry     bool   `json:"noExpiry"`
		StaleAfterMs int64  `json:"staleAfterMs"`
		Entries      []struct {
			Key   string `json:"key"`
			Title string `json:"title"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(r.stdout.String()), &doc); err != nil {
		t.Fatalf("decode printed feed: %v (%q)", err, r.stdout.String())
	}
	if doc.Version != 1 || doc.Source != "herdarchy-mail-gpu1" ||
		doc.DisplayName != "Herdarchy (gpu1)" || doc.Target != "asks" ||
		!doc.NoExpiry || doc.StaleAfterMs != 240000 || len(doc.Entries) != 1 {
		t.Fatalf("printed feed = %+v", doc)
	}

	// Partial pass (herdr down) keeps the custom-source gone row and still prints the feed JSON.
	r.herdrDown()
	code = r.run("mail", "sweep", "--every", "2m",
		"--source", "herdarchy-mail-gpu1",
		"--display-name", "Herdarchy (gpu1)",
		"--print-feed")
	if code != ExitTempFail {
		t.Fatalf("partial sweep --print-feed exit = %d, want 75", code)
	}
	doc.Entries = nil
	if err := json.Unmarshal([]byte(r.stdout.String()), &doc); err != nil {
		t.Fatalf("decode partial printed feed: %v (%q)", err, r.stdout.String())
	}
	if doc.Source != "herdarchy-mail-gpu1" || len(doc.Entries) != 2 ||
		doc.Entries[0].Key != "mail/sweep/herdr_unavailable" ||
		!strings.HasSuffix(doc.Entries[1].Key, "/gone") {
		t.Fatalf("partial printed feed = %+v", doc)
	}

	// Invalid --source and mutually exclusive --json --print-feed are rejected cleanly.
	if code := r.run("mail", "sweep", "--source", "bad/name"); code != ExitError {
		t.Fatalf("bad --source exit = %d, want 1", code)
	}
	if code := r.run("mail", "sweep", "--json", "--print-feed"); code != ExitError {
		t.Fatalf("--json --print-feed exit = %d, want 1", code)
	}
}
