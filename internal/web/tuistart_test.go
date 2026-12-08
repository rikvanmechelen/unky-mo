package web

import "testing"

func TestPlanTUIStart(t *testing.T) {
	for _, c := range []struct {
		command string
		found   bool
		want    tuiStart
	}{
		{"", false, tuiStartWindow},
		{"mo", true, tuiStartRunning},
		{"fish", true, tuiStartType},
		{"zsh", true, tuiStartType},
		{"-zsh", true, tuiStartType}, // a login shell
		{"bash", true, tuiStartType},
		{"vim", true, tuiStartBusy},
		{"claude", true, tuiStartBusy},
		{"", true, tuiStartBusy},
	} {
		if got := planTUIStart(c.command, c.found); got != c.want {
			t.Errorf("planTUIStart(%q, %v) = %d, want %d", c.command, c.found, got, c.want)
		}
	}
}
