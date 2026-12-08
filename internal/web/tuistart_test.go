package web

import "testing"

func TestPlanTUIStart(t *testing.T) {
	for _, c := range []struct {
		command        string
		found, running bool
		want           tuiStart
	}{
		{"", false, false, tuiStartWindow},
		{"mo", true, false, tuiStartRunning},
		{"fish", true, false, tuiStartType},
		{"zsh", true, false, tuiStartType},
		{"-zsh", true, false, tuiStartType}, // a login shell
		{"bash", true, false, tuiStartType},
		{"vim", true, false, tuiStartBusy},
		{"claude", true, false, tuiStartBusy},
		{"", true, false, tuiStartBusy},
		// The hook socket answers. Under `fish -c mo` tmux reports window 0
		// as "fish": that's the TUI, never typed into.
		{"fish", true, true, tuiStartRunning},
		{"-zsh", true, true, tuiStartRunning},
		{"mo", true, true, tuiStartRunning},
		// It answers, but window 0 isn't the TUI (gone, or another program).
		{"", false, true, tuiStartElsewhere},
		{"vim", true, true, tuiStartElsewhere},
	} {
		if got := planTUIStart(c.command, c.found, c.running); got != c.want {
			t.Errorf("planTUIStart(%q, found=%v, running=%v) = %d, want %d", c.command, c.found, c.running, got, c.want)
		}
	}
}

// Window 0 is listed as the TUI when it runs mo, or a shell while the hook
// socket answers (the `fish -c mo` wrapper); never another program.
func TestIsTUIPane(t *testing.T) {
	for _, c := range []struct {
		command   string
		answering bool
		want      bool
	}{
		{"mo", false, true},
		{"mo", true, true},
		{"fish", true, true},
		{"fish", false, false}, // a plain shell: nothing answers
		{"vim", true, false},
		{"claude", true, false},
	} {
		if got := isTUIPane(c.command, c.answering); got != c.want {
			t.Errorf("isTUIPane(%q, %v) = %v, want %v", c.command, c.answering, got, c.want)
		}
	}
}
