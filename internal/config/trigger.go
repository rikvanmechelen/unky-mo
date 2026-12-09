package config

import (
	"fmt"
	"regexp"
	"strings"
)

// TriggerConfig is one [[trigger]]: a Pub/Sub subscription whose signed
// events start sessions in a project (docs/plans/triggers.md). Everything
// that decides what runs is here; a message only carries the event.
type TriggerConfig struct {
	Name string `toml:"name"`
	// Subscription is the full name,
	// "projects/<project>/subscriptions/<subscription>".
	Subscription string `toml:"subscription"`
	// Project is the mo project whose main checkout the session runs in.
	Project string `toml:"project"`
	// Agent is an [[agent]] key; empty uses the default agent.
	Agent string `toml:"agent,omitempty"`
	// PermissionMode is "plan" (the default) or "default". Nothing that
	// skips permission prompts is accepted.
	PermissionMode string `toml:"permission_mode,omitempty"`
	// MaxRunning caps the live sessions this trigger started (default 2).
	MaxRunning int `toml:"max_running,omitempty"`
	// Prompt is the instruction the session gets, followed by the event.
	Prompt string `toml:"prompt,omitempty"`
}

var (
	triggerNamePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	subscriptionPattern  = regexp.MustCompile(`^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/subscriptions/[A-Za-z][A-Za-z0-9._~+%-]{2,254}$`)
	permissionModeFlags  = map[string]string{"plan": " --permission-mode plan", "default": ""}
	defaultTriggerPrompt = "An event arrived from an outside monitor (below). Investigate what caused it: " +
		"read the relevant code, logs and recent changes, and finish with a short summary of the likely " +
		"cause, the evidence, and what you'd do next. Don't change anything outside this investigation."
)

// DefaultMaxRunning is MaxRunning when unset.
const DefaultMaxRunning = 2

// ValidTriggerName checks a trigger's name, which also names its key file.
func ValidTriggerName(name string) error {
	if !triggerNamePattern.MatchString(name) {
		return fmt.Errorf("trigger name %q: use lowercase letters, digits and dashes", name)
	}
	return nil
}

// Validate checks one trigger and fills its defaults.
func (t *TriggerConfig) Validate() error {
	if err := ValidTriggerName(t.Name); err != nil {
		return err
	}
	if !subscriptionPattern.MatchString(t.Subscription) {
		return fmt.Errorf("trigger %s: subscription must be projects/<project>/subscriptions/<name>", t.Name)
	}
	if strings.TrimSpace(t.Project) == "" {
		return fmt.Errorf("trigger %s: project is required", t.Name)
	}
	if t.PermissionMode == "" {
		t.PermissionMode = "plan"
	}
	if _, ok := permissionModeFlags[t.PermissionMode]; !ok {
		return fmt.Errorf("trigger %s: permission_mode must be plan or default", t.Name)
	}
	if t.MaxRunning == 0 {
		t.MaxRunning = DefaultMaxRunning
	}
	if t.MaxRunning < 0 {
		return fmt.Errorf("trigger %s: max_running must be positive", t.Name)
	}
	if strings.TrimSpace(t.Prompt) == "" {
		t.Prompt = defaultTriggerPrompt
	}
	return nil
}

// PermissionFlag is what goes after the agent's command for the mode.
func (t TriggerConfig) PermissionFlag() string {
	return permissionModeFlags[t.PermissionMode]
}

// ValidateTriggers checks every trigger and that names are unique.
func ValidateTriggers(ts []TriggerConfig) error {
	seen := map[string]bool{}
	for i := range ts {
		if err := ts[i].Validate(); err != nil {
			return err
		}
		if seen[ts[i].Name] {
			return fmt.Errorf("trigger %s is defined twice", ts[i].Name)
		}
		seen[ts[i].Name] = true
	}
	return nil
}
