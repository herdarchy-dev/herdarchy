package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func planRequire(t *testing.T, ok bool, msg string) {
	t.Helper()
	if !ok {
		t.Fatal(msg)
	}
}

func planString(value string) *string { return &value }

func TestPlanTOMLAndValidation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "plan.toml")
	planRequire(t, os.WriteFile(p, []byte("plan_id='p'\nextra=1\n[[steps]]\nid='a'\nto='w1'\nbody='x'"), 0600) == nil, "write TOML")
	_, err := readPlan(p)
	planRequire(t, err != nil, "unknown TOML key")
	for _, tc := range []struct {
		name  string
		steps []planStep
	}{
		{"cycle", []planStep{{ID: "a", To: "w1", After: []string{"b"}, Body: "a"}, {ID: "b", To: "lead", After: []string{"a"}, Body: "b"}}},
		{"self", []planStep{{ID: "a", To: "w1", After: []string{"a"}, Body: "a"}}},
		{"missing ref", []planStep{{ID: "a", To: "w1", After: []string{"missing"}, Body: "a"}}},
		{"missing plan task ref", []planStep{{ID: "a", To: "w1", After: []string{"task:p/missing"}, Body: "a"}}},
		{"duplicate", []planStep{{ID: "a", To: "w1", Body: "a"}, {ID: "a", To: "lead", Body: "b"}}},
		{"note with after", []planStep{{ID: "a", To: "w1", Kind: "note", After: []string{"decision:x"}, Body: "a"}}},
		{"note prerequisite", []planStep{{ID: "a", To: "w1", After: []string{"b"}, Body: "a"}, {ID: "b", To: "lead", Kind: "note", Body: "b"}}},
	} {
		_, err := normalizePlan(planManifest{PlanID: "p", Steps: tc.steps}, "meta", clock)
		planRequire(t, err != nil, tc.name+" should fail")
	}
}

func TestPlanApplyDryRunAtomicIdempotentConflict(t *testing.T) {
	h := newDepWakeHarness(t)
	file := filepath.Join(t.TempDir(), "plan.toml")
	write := func(body, due, gatedDue string) error {
		return os.WriteFile(file, []byte("plan_id='phase1'\n[[steps]]\nid='gated'\nto='w1'\nafter=['decision:gate']\ndue='"+gatedDue+"'\nbody='"+body+"'\n[[steps]]\nid='direct'\nto='consumer'\ndue='"+due+"'\nbody='FYI'\n"), 0600)
	}
	for _, args := range [][]string{{"--dry-run"}, {"--dry-run", "--json"}} {
		planRequire(t, write("work", "+30m", "2030-01-01T09:30:00Z") == nil, "write manifest")
		planRequire(t, h.run(append([]string{"plan", "apply", "--file", file}, args...)...) == ExitOK, "dry-run")
	}
	check := func(q, want string) { planRequire(t, strings.Join(h.rows(q), ",") == want, q) }
	check("SELECT count(*) FROM messages", "0")
	h.run("plan", "apply", "--file", file)
	check("SELECT kind||'|'||state||'|'||recipient FROM messages ORDER BY seq", "ask|waiting|w1,ask|sent|consumer")
	check("SELECT count(*) FROM dep_edges", "1")
	id := h.rows("SELECT message_id FROM messages WHERE recipient='consumer'")[0]
	h.env = map[string]string{"HERDR_PANE_ID": "p-consumer"}
	planRequire(t, h.run("mail", "reply", id, "complete") == ExitOK, "reply to plan step")
	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	h.at = clock.Add(1e9)
	code, doc := h.result("plan", "apply", "--file", file)
	planRequire(t, code == ExitOK && doc["data"].(map[string]any)["idempotent"] == true, "idempotent reapply")
	planRequire(t, strings.Join(promptedPanes(h), ",") == "p-consumer", "idempotent reapply woke")
	h.env = map[string]string{"HERDR_PANE_ID": leadPane}
	code, doc = h.result("plan", "apply", "--file", file)
	planRequire(t, code == ExitRefused && doc["error"].(map[string]any)["code"] == "plan_conflict", "different caller conflict: "+h.stderr.String())
	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	planRequire(t, write("work", "+45m", "2030-01-01T09:30:00Z") == nil, "change due")
	code, doc = h.result("plan", "apply", "--file", file)
	planRequire(t, code == ExitRefused && doc["error"].(map[string]any)["code"] == "plan_conflict", "due conflict refused")
	check("SELECT count(*) FROM messages", "3")
	planRequire(t, os.WriteFile(file, []byte("plan_id='p'\n[[steps]]\nid='a'\nto='missing'\nbody='x'\n"), 0600) == nil, "write missing role plan")
	code, doc = h.result("plan", "apply", "--file", file, "--dry-run")
	planRequire(t, code == ExitRefused && doc["error"].(map[string]any)["code"] == "plan_invalid", "missing role refused")
}

func TestPlanJSONManifestStrictDecode(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"valid uppercase extension", `{"plan_id":"p","steps":[{"id":"a","to":"w1","body":"x"}]}`, ""},
		{"unknown key", `{"plan_id":"p","unknown":true,"steps":[{"id":"a","to":"w1","body":"x"}]}`, "unknown field"},
		{"trailing value", `{"plan_id":"p","steps":[{"id":"a","to":"w1","body":"x"}]} {}`, "trailing JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "manifest.JSON")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := readPlan(path)
			if tc.want != "" {
				if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.want)) {
					t.Fatalf("readPlan error = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil || got.PlanID != "p" || len(got.Steps) != 1 || got.Steps[0].Body != "x" {
				t.Fatalf("readPlan = %#v, %v", got, err)
			}
		})
	}
}

func TestPlanBodyFileResolutionAndBoundaries(t *testing.T) {
	root := t.TempDir()
	manifestDir := filepath.Join(root, "manifest")
	if err := os.Mkdir(manifestDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manifestDir, "body.md"), []byte("\n  body from file \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(manifestDir, "plan.JSON")
	writePlanJSON(t, path, planManifest{PlanID: "p", Steps: []planStep{{ID: "a", To: "w1", BodyFile: "body.md"}}})
	got, err := readPlan(path)
	if err != nil || got.Steps[0].Body != "body from file" || got.Steps[0].BodyFile != "" {
		t.Fatalf("readPlan = %#v, %v", got, err)
	}
	outside := filepath.Join(root, "outside.md")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(manifestDir, "outside-link.md")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("cannot create symlink fixture: %v", err)
	}
	insideLink := filepath.Join(manifestDir, "inside-absolute-link.md")
	if err := os.Symlink(filepath.Join(manifestDir, "body.md"), insideLink); err != nil {
		t.Fatalf("create in-directory symlink fixture: %v", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relativeManifest, err := filepath.Rel(cwd, path)
	if err != nil {
		t.Fatal(err)
	}
	writePlanJSON(t, path, planManifest{PlanID: "p", Steps: []planStep{{ID: "a", To: "w1", BodyFile: "inside-absolute-link.md"}}})
	got, err = readPlan(relativeManifest)
	if err != nil || got.Steps[0].Body != "body from file" {
		t.Fatalf("readPlan with relative manifest and in-directory absolute symlink = %#v, %v", got, err)
	}
	empty := filepath.Join(manifestDir, "empty.md")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		step planStep
	}{
		{"body and body_file", planStep{ID: "a", To: "w1", Body: "inline", BodyFile: "body.md"}},
		{"whitespace body and body_file", planStep{ID: "a", To: "w1", Body: " ", BodyFile: "body.md"}},
		{"body and whitespace body_file", planStep{ID: "a", To: "w1", Body: "inline", BodyFile: " "}},
		{"both empty", planStep{ID: "a", To: "w1"}},
		{"whitespace body", planStep{ID: "a", To: "w1", Body: " \n\t "}},
		{"absolute path", planStep{ID: "a", To: "w1", BodyFile: outside}},
		{"path traversal", planStep{ID: "a", To: "w1", BodyFile: "../outside.md"}},
		{"symlink escape", planStep{ID: "a", To: "w1", BodyFile: "outside-link.md"}},
		{"empty file", planStep{ID: "a", To: "w1", BodyFile: "empty.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badPath := filepath.Join(manifestDir, "bad.json")
			writePlanJSON(t, badPath, planManifest{PlanID: "p", Steps: []planStep{tc.step}})
			if _, err := readPlan(badPath); err == nil {
				t.Fatalf("readPlan accepted invalid body source: %#v", tc.step)
			}
		})
	}
}

func TestPlanFormatsAndJSONBodyFileLifecycle(t *testing.T) {
	h := newDepWakeHarness(t)
	root := t.TempDir()
	bodyFile := filepath.Join(root, "work.md")
	if err := os.WriteFile(bodyFile, []byte("  implement this  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(root, "plan.json")
	manifest := planManifest{PlanID: "format-plan", Steps: []planStep{
		{ID: "b", To: "consumer", After: []string{"a"}, Body: "review"},
		{ID: "a", To: "consumer", Resource: "codex", After: []string{"pr:example/repo#12"}, BodyFile: "work.md"},
	}}
	writePlanJSON(t, manifestPath, manifest)

	var mermaid string
	var data map[string]any
	for _, tc := range []struct{ format, want string }{{"text", "plan format-plan:"}, {"mermaid", "flowchart LR"}, {"json", `"plan_id":"format-plan"`}} {
		t.Run(tc.format, func(t *testing.T) {
			code := h.run("plan", "apply", "--file", manifestPath, "--dry-run", "--format", tc.format)
			if code != ExitOK || !strings.Contains(h.stdout.String(), tc.want) {
				t.Fatalf("format %s: code=%d stdout=%q stderr=%q", tc.format, code, h.stdout.String(), h.stderr.String())
			}
			if tc.format == "mermaid" {
				mermaid = h.stdout.String()
			}
			if tc.format == "json" {
				var doc map[string]any
				if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
					t.Fatalf("--format json output: %v (%s)", err, h.stdout.String())
				}
				data = doc["data"].(map[string]any)
			}
		})
	}
	if !strings.HasPrefix(mermaid, "flowchart LR\n") || !strings.Contains(mermaid, `prerequisite#58; pr#58;example/repo#35;12`) || !strings.Contains(mermaid, `prerequisite#58; slot#58;codex`) || !strings.Contains(mermaid, "step0 --> step1") || !strings.Contains(mermaid, "prereq0 --> step0") {
		t.Fatalf("Mermaid graph missing expected nodes or edges: %s", mermaid)
	}
	if code := h.run("plan", "apply", "--file", manifestPath, "--dry-run", "--format", "mermaid"); code != ExitOK || h.stdout.String() != mermaid {
		t.Fatalf("Mermaid output is not deterministic: code=%d\nfirst=%s\nsecond=%s", code, mermaid, h.stdout.String())
	}
	if code := h.run("plan", "apply", "--file", manifestPath, "--dry-run", "--format", "unknown"); code != ExitError || !strings.Contains(h.stderr.String(), "valid formats: text, mermaid, json") {
		t.Fatalf("invalid format accepted or unclear: code=%d stderr=%q", code, h.stderr.String())
	}

	if data["plan_id"] != "format-plan" || data["dry_run"] != true || len(data["message_ids"].([]any)) != 0 || len(data["steps"].([]any)) != 2 {
		t.Fatalf("JSON format dry-run: data=%v", data)
	}
	var after []any
	for _, raw := range data["steps"].([]any) {
		step := raw.(map[string]any)
		if step["id"] == "a" {
			after = step["after"].([]any)
		}
	}
	if len(after) != 2 || after[1] != "slot:codex" {
		t.Fatalf("JSON resource normalization: after=%v", after)
	}
	code, doc := h.result("plan", "apply", "--file", manifestPath, "--dry-run", "--format", "mermaid")
	data = doc["data"].(map[string]any)
	if code != ExitOK || data["preview"] != mermaid {
		t.Fatalf("JSON Mermaid preview differs: code=%d preview=%v graph=%q", code, data["preview"], mermaid)
	}
	if got := h.rows("SELECT count(*) FROM messages"); len(got) != 1 || got[0] != "0" {
		t.Fatalf("dry-run wrote messages: %v", got)
	}

	code, doc = h.result("plan", "apply", "--file", manifestPath)
	data = doc["data"].(map[string]any)
	ids := data["message_ids"].([]any)
	if code != ExitOK || len(ids) != 2 || data["idempotent"] != false || h.rows("SELECT body FROM messages WHERE task_id='format-plan/a'")[0] != "implement this" || strings.Join(h.rows("SELECT provider_ref||'|'||state FROM dep_edges WHERE provider_ref='slot:codex'"), ",") != "slot:codex|pending" {
		t.Fatalf("JSON body_file apply: code=%d doc=%v rows=%v", code, doc, h.rows("SELECT body FROM messages"))
	}
	code, again := h.result("plan", "apply", "--file", manifestPath)
	againData := again["data"].(map[string]any)
	if code != ExitOK || againData["idempotent"] != true || !reflect.DeepEqual(againData["message_ids"], ids) || h.rows("SELECT count(*) FROM messages")[0] != "2" {
		t.Fatalf("idempotent JSON re-apply: code=%d doc=%v", code, again)
	}
}

func TestPlanResourceNormalizationDeduplicatesAndValidates(t *testing.T) {
	steps, err := normalizePlan(planManifest{PlanID: "resource-plan", Steps: []planStep{{ID: "a", To: "worker-a", Resource: "codex", After: []string{"slot:codex"}, Body: "work"}}}, "meta", clock)
	if err != nil || !reflect.DeepEqual(steps[0].After, []string{"slot:codex"}) {
		t.Fatalf("resource dependencies = %#v, %v", steps, err)
	}
	if _, err := normalizePlan(planManifest{PlanID: "resource-plan", Steps: []planStep{{ID: "a", To: "worker-a", Resource: "not valid", Body: "work"}}}, "meta", clock); err == nil {
		t.Fatal("invalid resource accepted")
	}
}

func writePlanJSON(t *testing.T, path string, manifest planManifest) {
	t.Helper()
	b, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPlanPresetParsingValidationAndBaseDependency(t *testing.T) {
	root := t.TempDir()
	tomlPath := filepath.Join(root, "preset.toml")
	toml := "plan_id='preset-toml'\n[[steps]]\nid='ship'\nto='w1'\npreset='pr-rollout'\ndecision='review'\nrollout_to='consumer'\nbody='brief'\n"
	if err := os.WriteFile(tomlPath, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := readPlan(tomlPath)
	if err != nil || manifest.Steps[0].Preset != "pr-rollout" {
		t.Fatalf("TOML preset parse = %#v, %v", manifest, err)
	}
	expanded, err := expandPlanPresets(manifest)
	if err != nil || len(expanded.Steps) != 4 || expanded.Steps[2].After[1] != "decision:review" {
		t.Fatalf("TOML preset expansion = %#v, %v", expanded, err)
	}

	jsonPath := filepath.Join(root, "preset.json")
	writePlanJSON(t, jsonPath, planManifest{PlanID: "preset-json", Steps: []planStep{{
		ID: "ship", To: "w1", Preset: "pr-rollout", GateTo: planString("lead"), Decision: planString("decision:review"), Body: "brief",
	}}})
	manifest, err = readPlan(jsonPath)
	if err != nil || manifest.Steps[0].Decision == nil || *manifest.Steps[0].Decision != "decision:review" {
		t.Fatalf("JSON preset parse = %#v, %v", manifest, err)
	}
	expanded, err = expandPlanPresets(manifest)
	if err != nil || expanded.Steps[1].To != "lead" {
		t.Fatalf("JSON gate_to expansion = %#v, %v", expanded, err)
	}

	for ext, input := range map[string]string{
		"toml": "plan_id='p'\n[[steps]]\nid='plain'\nto='w1'\nbody='brief'\ngate_to=''\n",
		"json": `{"plan_id":"p","steps":[{"id":"plain","to":"w1","body":"brief","gate_to":""}]}`,
	} {
		path := filepath.Join(root, "empty-field."+ext)
		if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
			t.Fatal(err)
		}
		plain, err := readPlan(path)
		if err != nil {
			t.Fatalf("read %s empty preset field: %v", ext, err)
		}
		if _, err := expandPlanPresets(plain); err == nil {
			t.Errorf("%s accepted an explicitly empty preset-only field on a plain step", ext)
		}
	}

	for _, tc := range []struct {
		name string
		step planStep
	}{
		{"unknown preset", planStep{ID: "ship", To: "w1", Preset: "unknown", Decision: planString("review"), Body: "brief"}},
		{"missing decision", planStep{ID: "ship", To: "w1", Preset: "pr-rollout", Body: "brief"}},
		{"preset field on plain step", planStep{ID: "plain", To: "w1", RolloutTo: planString("target"), Body: "brief"}},
		{"note preset", planStep{ID: "ship", To: "w1", Kind: "note", Preset: "pr-rollout", Decision: planString("review"), Body: "brief"}},
		{"invalid kind", planStep{ID: "ship", To: "w1", Kind: "invalid", Preset: "pr-rollout", Decision: planString("review"), Body: "brief"}},
		{"empty preset id", planStep{To: "w1", Preset: "pr-rollout", Decision: planString("review"), Body: "brief"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := expandPlanPresets(planManifest{PlanID: "p", Steps: []planStep{tc.step}}); err == nil {
				t.Fatal("invalid preset accepted")
			}
		})
	}

	manifest = planManifest{PlanID: "p", Steps: []planStep{
		{ID: "ship", To: "w1", Preset: "pr-rollout", Decision: planString("review"), RolloutTo: planString("consumer"), Body: "brief"},
		{ID: "follow", To: "consumer", After: []string{"ship"}, Body: "follow up"},
	}}
	expanded, err = expandPlanPresets(manifest)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := normalizePlan(expanded, "lead", clock)
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].dueAt == nil || steps[0].dueOffset != 30*60*1e9 || steps[1].dueAfter != 1800 || !strings.Contains(steps[0].Body, "brief") || !strings.Contains(steps[0].Body, "local evidence") || !strings.Contains(steps[0].Body, "independent review") {
		t.Fatalf("preset implementation step lost its brief, evidence, review, or default due: %#v", steps[0])
	}
	if !slices.Contains(steps[4].providers, "task:p/ship-rollout") {
		t.Fatalf("base ID dependency did not resolve to terminal step: %v", steps[4].providers)
	}

	_, err = expandPlanPresets(planManifest{PlanID: "p", Steps: []planStep{
		{ID: "ship-impl", To: "consumer", Body: "explicit"},
		{ID: "ship", To: "w1", Preset: "pr-rollout", Decision: planString("review"), Body: "brief"},
	}})
	if err == nil {
		t.Fatal("expanded ID collision accepted")
	}
	if _, err := expandPlanPresets(planManifest{PlanID: "p", Steps: []planStep{
		{ID: "ship", To: "w1", Preset: "pr-rollout", Decision: planString("review"), Body: "brief"},
		{ID: "ship-impl", To: "w2", Preset: "pr-rollout", Decision: planString("review"), Body: "other"},
	}}); err == nil {
		t.Fatal("expanded ID colliding with another preset base ID accepted")
	}
}

func TestPlanPresetDryRunGoldenPreviews(t *testing.T) {
	for _, rollout := range []bool{false, true} {
		name := "without rollout"
		var rolloutTarget *string
		if rollout {
			name = "with rollout"
			rolloutTarget = planString("consumer")
		}
		t.Run(name, func(t *testing.T) {
			h := newDepWakeHarness(t)
			h.env = map[string]string{"HERDR_PANE_ID": leadPane}
			path := filepath.Join(t.TempDir(), "plan.json")
			writePlanJSON(t, path, planManifest{PlanID: "p", Steps: []planStep{{
				ID: "ship", To: "w1", Preset: "pr-rollout", Decision: planString("review"), RolloutTo: rolloutTarget, Body: "brief",
			}}})
			if code := h.run("plan", "apply", "--file", path, "--dry-run", "--format", "mermaid"); code != ExitOK {
				t.Fatalf("Mermaid preview: code=%d stderr=%q", code, h.stderr.String())
			}
			wantMermaid := "flowchart LR\n" +
				"step0[\"id#58; ship-approve-merge<br/>to#58; meta<br/>kind#58; ask\"]\n" +
				"step1[\"id#58; ship-impl<br/>to#58; w1<br/>kind#58; ask\"]\n" +
				"step2[\"id#58; ship-merge-and-collect<br/>to#58; w1<br/>kind#58; ask\"]\n"
			if rollout {
				wantMermaid += "step3[\"id#58; ship-rollout<br/>to#58; consumer<br/>kind#58; ask\"]\n"
			}
			wantMermaid += "prereq0[\"prerequisite#58; decision#58;review\"]\n" +
				"prereq0 --> step2\nstep0 --> step2\nstep1 --> step0\n"
			if rollout {
				wantMermaid += "step2 --> step3\n"
			}
			if got := h.stdout.String(); got != wantMermaid {
				t.Fatalf("Mermaid snapshot mismatch\n got: %q\nwant: %q", got, wantMermaid)
			}

			code, doc := h.result("plan", "apply", "--file", path, "--dry-run", "--format", "json")
			data := doc["data"].(map[string]any)
			gotJSON, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			wantJSON := `{"dry_run":true,"idempotent":false,"message_ids":[],"plan_id":"p","steps":[{"after":[],"id":"ship-impl","kind":"ask","task_id":"p/ship-impl","to":"w1"},{"after":["task:p/ship-impl"],"id":"ship-approve-merge","kind":"ask","task_id":"p/ship-approve-merge","to":"meta"},{"after":["decision:review","task:p/ship-approve-merge"],"id":"ship-merge-and-collect","kind":"ask","task_id":"p/ship-merge-and-collect","to":"w1"}`
			if rollout {
				wantJSON += `,{"after":["task:p/ship-merge-and-collect"],"id":"ship-rollout","kind":"ask","task_id":"p/ship-rollout","to":"consumer"}`
			}
			wantJSON += "]}"
			if code != ExitOK || string(gotJSON) != wantJSON {
				t.Fatalf("JSON snapshot mismatch: code=%d\n got: %s\nwant: %s", code, gotJSON, wantJSON)
			}
			if h.rows("SELECT count(*) FROM messages")[0] != "0" {
				t.Fatal("dry-run wrote plan messages")
			}
		})
	}
}

func TestPlanPresetApplyIsAtomicAndIdempotent(t *testing.T) {
	h := newDepWakeHarness(t)
	h.env = map[string]string{"HERDR_PANE_ID": leadPane}
	path := filepath.Join(t.TempDir(), "plan.json")
	writePlanJSON(t, path, planManifest{PlanID: "preset-apply", Steps: []planStep{{
		ID: "ship", To: "w1", Preset: "pr-rollout", Decision: planString("review"), Body: "brief",
	}}})
	code, doc := h.result("plan", "apply", "--file", path)
	data := doc["data"].(map[string]any)
	if code != ExitOK || len(data["message_ids"].([]any)) != 3 || h.rows("SELECT count(*) FROM messages")[0] != "3" || h.rows("SELECT count(*) FROM dep_edges")[0] != "3" {
		t.Fatalf("preset apply did not store its full DAG: code=%d doc=%v", code, doc)
	}
	code, again := h.result("plan", "apply", "--file", path)
	if code != ExitOK || again["data"].(map[string]any)["idempotent"] != true || h.rows("SELECT count(*) FROM messages")[0] != "3" {
		t.Fatalf("preset re-apply was not an idempotent no-op: code=%d doc=%v", code, again)
	}
}
