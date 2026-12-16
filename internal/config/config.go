// Package config loads herdarchy settings from the config directory.
//
// Settings come from herdarchy.toml, then private.toml in the same directory.
// A key set in private.toml replaces the same key from herdarchy.toml.
// Either file may be missing.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// File names read from the config directory, in override order.
const (
	PublicFile  = "herdarchy.toml"
	PrivateFile = "private.toml"
)

// Config holds every setting.
type Config struct {
	Patrol Patrol `toml:"patrol"`
	Notify Notify `toml:"notify"`
}

// Patrol configures `herdarchy patrol`.
type Patrol struct {
	// Leads are the agent names that patrol checks. Other agents are ignored.
	Leads []string `toml:"leads"`
	// DueToken is the pane metadata token that holds a Lead's next due time.
	DueToken string `toml:"due_token"`
	// WaitingTokens are pane metadata tokens that record a reason to wait.
	// A Lead with any of them set to a value other than "" or "0" is not stalled.
	WaitingTokens []string `toml:"waiting_tokens"`
	// ConfirmPasses is how many passes in a row must see a stalled Lead
	// before patrol notifies.
	ConfirmPasses int `toml:"confirm_passes"`
}

// Notify configures where patrol findings are delivered.
type Notify struct {
	// Title is the title of the herdr notification.
	Title string `toml:"title"`
	// QueueCommand, when set, replaces the herdr notification: each finding is
	// passed to `<QueueCommand> add --kind <kind> --from herdarchy -- <text>`.
	QueueCommand string `toml:"queue_command"`
}

// Default returns the settings used when no file sets a key.
func Default() Config {
	return Config{
		Patrol: Patrol{
			DueToken:      "due",
			ConfirmPasses: 2,
		},
		Notify: Notify{
			Title: "herdarchy",
		},
	}
}

// Load reads the config files in dir over the defaults and validates the result.
func Load(dir string) (Config, error) {
	cfg := Default()
	for _, name := range []string{PublicFile, PrivateFile} {
		if err := decodeFile(filepath.Join(dir, name), &cfg); err != nil {
			return Config{}, err
		}
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func decodeFile(path string, cfg *Config) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	md, err := toml.Decode(string(data), cfg)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		keys := make([]string, len(extra))
		for i, k := range extra {
			keys[i] = k.String()
		}
		return fmt.Errorf("%s: unknown keys: %s", path, strings.Join(keys, ", "))
	}
	return nil
}

func (c Config) validate() error {
	p := c.Patrol
	for _, name := range p.Leads {
		if strings.TrimSpace(name) == "" {
			return errors.New("patrol.leads: names must not be empty")
		}
	}
	if strings.TrimSpace(p.DueToken) == "" {
		return errors.New("patrol.due_token must not be empty")
	}
	for _, name := range p.WaitingTokens {
		if strings.TrimSpace(name) == "" {
			return errors.New("patrol.waiting_tokens: names must not be empty")
		}
	}
	if p.ConfirmPasses < 1 {
		return fmt.Errorf("patrol.confirm_passes must be at least 1, got %d", p.ConfirmPasses)
	}
	if strings.TrimSpace(c.Notify.Title) == "" {
		return errors.New("notify.title must not be empty")
	}
	return nil
}
