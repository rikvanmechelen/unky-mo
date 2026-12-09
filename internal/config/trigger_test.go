package config

import "testing"

func TestTriggerValidate(t *testing.T) {
	ok := TriggerConfig{Name: "status-page", Subscription: "projects/moma-membership/subscriptions/unky-mo-status-page", Project: "status_page"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if ok.PermissionMode != "plan" || ok.PermissionFlag() != " --permission-mode plan" || ok.MaxRunning != DefaultMaxRunning || ok.Prompt == "" {
		t.Errorf("defaults: %+v", ok)
	}
	def := ok
	def.PermissionMode = "default"
	if err := def.Validate(); err != nil || def.PermissionFlag() != "" {
		t.Errorf("default mode: %v %q", err, def.PermissionFlag())
	}

	bad := map[string]func(*TriggerConfig){
		"name with slash":       func(c *TriggerConfig) { c.Name = "../x" },
		"upper-case name":       func(c *TriggerConfig) { c.Name = "Status" },
		"bare subscription":     func(c *TriggerConfig) { c.Subscription = "unky-mo" },
		"topic, not sub":        func(c *TriggerConfig) { c.Subscription = "projects/moma-membership/topics/unky-mo" },
		"no project":            func(c *TriggerConfig) { c.Project = " " },
		"bypass":                func(c *TriggerConfig) { c.PermissionMode = "bypassPermissions" },
		"accept edits":          func(c *TriggerConfig) { c.PermissionMode = "acceptEdits" },
		"negative max":          func(c *TriggerConfig) { c.MaxRunning = -1 },
		"space in subscription": func(c *TriggerConfig) { c.Subscription = "projects/moma-membership/subscriptions/x y" },
	}
	for name, change := range bad {
		c := TriggerConfig{Name: "sp", Subscription: ok.Subscription, Project: "status_page"}
		change(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := ValidateTriggers([]TriggerConfig{ok, ok}); err == nil {
		t.Error("duplicate names accepted")
	}
}
