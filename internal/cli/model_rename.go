package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/policy"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const modelTranscriptTailLimit = 256 * 1024

func plannedModelRename(role store.RoleRecord, model string, engines map[string]string) (string, bool) {
	if role.Tier != store.TierWorker || role.State != store.RoleActive || len(engines) == 0 {
		return "", false
	}
	name, ok := strings.CutPrefix(role.Role, "worker-")
	if !ok {
		return "", false
	}
	knownEngines := make(map[string]bool, len(engines))
	for _, engine := range engines {
		if knownEngines[engine] {
			continue
		}
		knownEngines[engine] = true
	}
	curEngine, task := "", ""
	for engine := range knownEngines {
		if suffix, found := strings.CutPrefix(name, engine+"-"); found && suffix != "" {
			if curEngine != "" {
				return "", false
			}
			curEngine, task = engine, suffix
		}
	}
	if curEngine == "" {
		return "", false
	}
	newEngine, err := policy.Engine(strings.TrimSpace(model), engines)
	if err != nil || newEngine == curEngine {
		return "", false
	}
	candidate, err := policy.WorkerName(newEngine, task, engines)
	if err != nil {
		return "", false
	}
	return candidate, true
}

type sessionModelRow struct {
	Type    string `json:"type"`
	Model   string `json:"model"`
	Payload struct {
		Model             string `json:"model"`
		CollaborationMode struct {
			Settings struct {
				Model string `json:"model"`
			} `json:"settings"`
		} `json:"collaboration_mode"`
	} `json:"payload"`
	Message struct {
		Model string `json:"model"`
	} `json:"message"`
	Content   json.RawMessage `json:"content"`
	ToolCalls []modelToolCall `json:"tool_calls"`
}

type modelToolCall struct {
	Name     string `json:"name"`
	ToolName string `json:"tool_name"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

func detectSessionModel(host, hookModel, transcriptPath string) string {
	if host != "agy" && strings.TrimSpace(hookModel) != "" {
		return strings.TrimSpace(hookModel)
	}
	lines := transcriptTailLines(transcriptPath)
	if host == "agy" {
		return detectAgyPrimaryModel(lines)
	}
	for i := len(lines) - 1; i >= 0; i-- {
		var row sessionModelRow
		if json.Unmarshal(lines[i], &row) != nil {
			continue
		}
		switch host {
		case "codex":
			if row.Type != "turn_context" {
				continue
			}
			if model := firstNonblank(row.Payload.Model, row.Payload.CollaborationMode.Settings.Model); model != "" {
				return model
			}
		case "claude":
			if model := firstNonblank(row.Message.Model, row.Model); model != "" {
				return model
			}
		}
	}
	return ""
}

func firstNonblank(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func transcriptTailLines(path string) [][]byte {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	offset := info.Size() - modelTranscriptTailLimit
	if offset < 0 {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, modelTranscriptTailLimit))
	if err != nil {
		return nil
	}
	if offset > 0 {
		if newline := bytes.IndexByte(data, '\n'); newline >= 0 {
			data = data[newline+1:]
		} else {
			return nil
		}
	}
	lines := bytes.Split(data, []byte{'\n'})
	if len(lines) > 0 && len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func detectAgyPrimaryModel(lines [][]byte) string {
	inExecutionPhase := false
	model := ""
	for _, line := range lines {
		var row sessionModelRow
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		switch row.Type {
		case "USER_INPUT":
			inExecutionPhase = false
		case "SYSTEM_MESSAGE":
			joined := strings.ToLower(string(row.Content))
			if strings.Contains(joined, "plan mode is off: this turn runs on the execution model") {
				inExecutionPhase = true
			} else if strings.Contains(joined, "[plan review]") {
				inExecutionPhase = false
			}
		case "PLANNER_RESPONSE":
			calls := row.ToolCalls
			if len(calls) == 0 {
				var content struct {
					ToolCalls []modelToolCall `json:"tool_calls"`
				}
				_ = json.Unmarshal(row.Content, &content)
				calls = content.ToolCalls
			}
			if hasToolCall(calls, "enter_plan_mode") {
				inExecutionPhase = false
			}
			if !inExecutionPhase && strings.TrimSpace(row.Model) != "" {
				model = stripModelScheme(row.Model)
			}
			if hasToolCall(calls, "exit_plan_mode") {
				inExecutionPhase = true
			}
		}
	}
	return model
}

func hasToolCall(calls []modelToolCall, target string) bool {
	for _, c := range calls {
		if c.Name == target || c.ToolName == target || c.Function.Name == target {
			return true
		}
	}
	return false
}

func stripModelScheme(model string) string {
	model = strings.TrimSpace(model)
	if _, rest, ok := strings.Cut(model, "://"); ok && rest != "" {
		return rest
	}
	return model
}

func findSessionTranscript(getenv func(string) string, host, sessionID string) string {
	if getenv == nil || sessionID == "" || strings.ContainsAny(sessionID, `/\\*?[]`) {
		return ""
	}
	home := strings.TrimSpace(getenv("HOME"))
	var candidates []string
	switch host {
	case "codex":
		base := strings.TrimSpace(getenv("CODEX_HOME"))
		if base == "" {
			if home == "" {
				return ""
			}
			base = filepath.Join(home, ".codex")
		}
		root := filepath.Join(base, "sessions")
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasPrefix(entry.Name(), "rollout-") ||
				!strings.HasSuffix(entry.Name(), "-"+sessionID+".jsonl") {
				return nil
			}
			candidates = append(candidates, path)
			return nil
		})
	case "claude":
		if home == "" {
			return ""
		}
		pattern := filepath.Join(home, ".claude", "projects", "*", sessionID+".jsonl")
		candidates, _ = filepath.Glob(pattern)
	case "agy":
		if home == "" {
			return ""
		}
		path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sessionID, ".system_generated", "logs", "transcript.jsonl")
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
		return ""
	default:
		return ""
	}
	return newestTranscript(candidates)
}

func newestTranscript(paths []string) string {
	var newest string
	var newestTime int64
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if newest == "" || info.ModTime().UnixNano() > newestTime {
			newest, newestTime = path, info.ModTime().UnixNano()
		}
	}
	return newest
}

func syncWorkerModelRoleNameBestEffort(ctx context.Context, env Env, d deployment, roleName, paneID, host, hookModel, transcriptPath string, requireIdle bool) string {
	if len(d.cfg.Naming.Engines) == 0 || roleName == "" || roleName == store.Meta || paneID == "" {
		return ""
	}
	model := detectSessionModel(host, hookModel, transcriptPath)
	if model == "" {
		return ""
	}
	var role store.RoleRecord
	var ok, openHandoff bool
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var err error
		role, ok, err = s.Role(roleName)
		if err != nil || !ok {
			return err
		}
		if role.Tier != store.TierWorker || role.State != store.RoleActive || role.PaneID != paneID {
			ok = false
			return nil
		}
		_, openHandoff, err = s.OpenHandoffForRole(roleName)
		return err
	}); err != nil || !ok || openHandoff {
		return ""
	}
	newName, planned := plannedModelRename(role, model, d.cfg.Naming.Engines)
	if !planned {
		return ""
	}
	collision := false
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		other, exists, err := s.Role(newName)
		collision = err == nil && exists && other.State == store.RoleActive && other.Role != roleName
		return err
	}); err != nil || collision {
		return ""
	}
	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		return ""
	}
	currentLive := false
	for _, agent := range agents {
		if agent.PaneID == paneID && agent.Name == roleName {
			currentLive = true
			if requireIdle && agent.Status != "idle" && agent.Status != "done" {
				return ""
			}
		}
		if agent.Name == newName && agent.PaneID != paneID {
			return ""
		}
	}
	if !currentLive {
		return ""
	}
	applyStarted := false
	err = store.RenameRole(ctx, d.root, d.seed(), env.Now(), roleName, newName, func() error {
		applyStarted = true
		return client.AgentRename(ctx, paneID, newName)
	})
	if err != nil {
		if applyStarted {
			_ = client.AgentRename(ctx, paneID, roleName)
		}
		return ""
	}
	role.Role = newName
	syncDedicatedWorkspaceLabel(ctx, client, d.root, role)
	_ = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		_, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "model_rename", Host: host, Role: newName, Decision: "ok",
			Detail: roleName + " -> " + newName + " (model=" + model + ")",
		})
		return err
	})
	return newName
}
