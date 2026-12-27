package cli

import (
	"fmt"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// applyWorkerPolicy enforces configured [worker] default_model, default_effort,
// and default_permission_mode on `worker spawn`, auto-injecting missing flags
// and refusing any conflicting override (including repeated flags and bypass
// switches) unless allowOverride is true.
func applyWorkerPolicy(kind string, extraArgs []string, policy config.Worker, allowOverride bool) ([]string, error) {
	out := append([]string(nil), extraArgs...)
	model := strings.TrimSpace(policy.DefaultModel)
	effort := strings.TrimSpace(policy.DefaultEffort)
	perm := strings.TrimSpace(policy.DefaultPermissionMode)

	findFlagValues := func(args []string, names ...string) []string {
		var vals []string
		for i := 0; i < len(args); i++ {
			a := args[i]
			for _, name := range names {
				if a == name && i+1 < len(args) {
					vals = append(vals, args[i+1])
					i++
					break
				}
				if strings.HasPrefix(a, name+"=") {
					vals = append(vals, strings.TrimPrefix(a, name+"="))
					break
				}
			}
		}
		return vals
	}

	findCodexConfigs := func(args []string, key string) []string {
		var vals []string
		for i := 0; i < len(args); i++ {
			var kv string
			switch {
			case (args[i] == "-c" || args[i] == "--config") && i+1 < len(args):
				kv = args[i+1]
				i++
			case strings.HasPrefix(args[i], "-c="):
				kv = strings.TrimPrefix(args[i], "-c=")
			case strings.HasPrefix(args[i], "--config="):
				kv = strings.TrimPrefix(args[i], "--config=")
			}
			k, v, hasEq := strings.Cut(kv, "=")
			if hasEq && strings.TrimSpace(k) == key {
				vals = append(vals, strings.Trim(strings.TrimSpace(v), `"'`))
			}
		}
		return vals
	}

	checkValues := func(flagName, cfgKey, want string, vals []string) error {
		if allowOverride {
			return nil
		}
		for _, got := range vals {
			if got != want {
				return &store.Error{
					Code: store.CodePolicyRefused,
					Err:  fmt.Errorf("worker spawn refused: %s %q conflicts with configured %s %q (pass --allow-policy-override to override)", flagName, got, cfgKey, want),
				}
			}
		}
		return nil
	}

	switch kind {
	case "claude":
		if model != "" {
			vals := findFlagValues(out, "--model")
			if err := checkValues("--model", "worker.default_model", model, vals); err != nil {
				return nil, err
			}
			if len(vals) == 0 {
				out = append(out, "--model", model)
			}
		}
		if effort != "" {
			vals := findFlagValues(out, "--effort")
			if err := checkValues("--effort", "worker.default_effort", effort, vals); err != nil {
				return nil, err
			}
			if len(vals) == 0 {
				out = append(out, "--effort", effort)
			}
		}
		if perm != "" {
			vals := findFlagValues(out, "--permission-mode")
			if err := checkValues("--permission-mode", "worker.default_permission_mode", perm, vals); err != nil {
				return nil, err
			}
			hasBypass := false
			for _, a := range out {
				if a == "--dangerously-skip-permissions" || a == "--allow-dangerously-skip-permissions" {
					hasBypass = true
					if perm != "bypassPermissions" && !allowOverride {
						return nil, &store.Error{
							Code: store.CodePolicyRefused,
							Err:  fmt.Errorf("worker spawn refused: %s conflicts with configured worker.default_permission_mode %q (pass --allow-policy-override to override)", a, perm),
						}
					}
				}
			}
			if len(vals) == 0 && !hasBypass {
				out = append(out, "--permission-mode", perm)
			}
		}
	case "codex":
		if model != "" {
			vals := findFlagValues(out, "--model", "-m")
			if err := checkValues("--model", "worker.default_model", model, vals); err != nil {
				return nil, err
			}
			if len(vals) == 0 {
				out = append(out, "--model", model)
			}
		}
		if effort != "" {
			vals := findCodexConfigs(out, "model_reasoning_effort")
			if err := checkValues("model_reasoning_effort", "worker.default_effort", effort, vals); err != nil {
				return nil, err
			}
			if len(vals) == 0 {
				out = append(out, "-c", "model_reasoning_effort="+effort)
			}
		}
		if perm != "" {
			type permSpec struct {
				flag string
				val  string
			}
			var specs []permSpec
			for _, got := range findFlagValues(out, "-s", "--sandbox") {
				specs = append(specs, permSpec{flag: "--sandbox", val: got})
			}
			for _, a := range out {
				switch a {
				case "--dangerously-bypass-approvals-and-sandbox":
					specs = append(specs, permSpec{flag: a, val: "dangerously-bypass-approvals-and-sandbox"})
				case "--approve-for-me":
					specs = append(specs, permSpec{flag: a, val: "approve-for-me"})
				}
			}
			if len(specs) == 0 {
				if perm == "approve-for-me" {
					out = append(out, "--approve-for-me")
				} else {
					out = append(out, "-s", perm)
				}
			} else if !allowOverride {
				for _, sp := range specs {
					if sp.val != perm {
						return nil, &store.Error{
							Code: store.CodePolicyRefused,
							Err:  fmt.Errorf("worker spawn refused: %s (%q) conflicts with configured worker.default_permission_mode %q (pass --allow-policy-override to override)", sp.flag, sp.val, perm),
						}
					}
				}
			}
		}
	case "agy":
		if model != "" {
			vals := findFlagValues(out, "--model", "-m")
			if err := checkValues("--model", "worker.default_model", model, vals); err != nil {
				return nil, err
			}
			if len(vals) == 0 {
				out = append(out, "--model", model)
			}
		}
	}
	return out, nil
}

func tierEnginePolicyRefusal(tier, kind, setting string) *failure {
	return &failure{
		code:    store.CodePolicyRefused,
		scope:   "policy",
		exit:    ExitRefused,
		message: fmt.Sprintf("%s tier cannot use engine %q; it is not in %s", tier, kind, setting),
		next:    fmt.Sprintf("Choose an engine listed in %s or update the private [spawn] allowlist.", setting),
	}
}
