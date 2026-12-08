//go:build integration

package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A terminal created parked in a mo-terms-style session is listed, can be
// typed into, and its output reads back through CapturePane.
func TestIntegrationParkedTerminalRoundTrip(t *testing.T) {
	c := newTestClient(t)
	// A plain shell, so the host's interactive-shell first-run wizards
	// (zsh-newuser, prompt configurators) don't eat the typed command.
	if err := c.runTmux("set-option", "-g", "default-shell", "/bin/sh"); err != nil {
		t.Fatalf("set default-shell: %v", err)
	}
	if _, err := c.NewDetachedSession("mo-terms-x", "/tmp"); err != nil {
		t.Fatalf("NewDetachedSession: %v", err)
	}
	pane, err := c.NewWindowInSession("mo-terms-x", "/tmp")
	if err != nil {
		t.Fatalf("NewWindowInSession: %v", err)
	}

	// Right after the fork, Linux reports the new pane's process as "tmux"
	// in the server's cwd until it execs the shell in /tmp; wait for that.
	tmp, _ := filepath.EvalSymlinks("/tmp") // /private/tmp on macOS
	var panes []TermPane
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if panes, err = c.ListSessionPanes("mo-terms-x"); err != nil {
			t.Fatalf("ListSessionPanes: %v", err)
		}
		if len(panes) == 2 && panes[1].ID == pane && panes[1].Cwd == tmp && panes[1].Command != "" && panes[1].Command != "tmux" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("want the initial pane plus %s running a shell in %s, got %+v", pane, tmp, panes)
		}
	}
	if d, err := c.PaneDetails(pane); err != nil || d.ID != pane {
		t.Fatalf("PaneDetails: %+v, %v", d, err)
	}

	time.Sleep(200 * time.Millisecond) // let the shell prompt settle
	if err := c.SendLiteralText(pane, "printf 'mo-%s\\n' web"); err != nil {
		t.Fatalf("SendLiteralText: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		out, err := c.CapturePane(pane, 50)
		if err != nil {
			t.Fatalf("CapturePane: %v", err)
		}
		if strings.Contains(out, "\nmo-web") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("command output never showed up:\n%s", out)
		}
		time.Sleep(100 * time.Millisecond)
	}

	if _, err := c.ListSessionPanes("no-such-session"); err == nil {
		t.Error("ListSessionPanes on a missing session should error")
	}
}

func TestIntegrationWindowOptionRoundTrip(t *testing.T) {
	c := newTestClient(t)
	target, err := c.CreateWindow("opt", "/tmp")
	if err != nil {
		t.Fatalf("CreateWindow: %v", err)
	}
	if got := c.WindowOption(target, DrawerPaneOption); got != "" {
		t.Errorf("unset option: want \"\", got %q", got)
	}
	if err := c.SetWindowOption(target, DrawerPaneOption, "%42"); err != nil {
		t.Fatalf("SetWindowOption: %v", err)
	}
	if got := c.WindowOption(target, DrawerPaneOption); got != "%42" {
		t.Errorf("want %%42, got %q", got)
	}
	if err := c.SetWindowOption(target, DrawerPaneOption, ""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if got := c.WindowOption(target, DrawerPaneOption); got != "" {
		t.Errorf("cleared option: want \"\", got %q", got)
	}
}

// bracketedCat opens a window whose program switches on bracketed paste and
// writes what it receives, made visible by cat -v, to the returned file.
func bracketedCat(t *testing.T, c *Client) (pane, out string) {
	t.Helper()
	out = filepath.Join(t.TempDir(), "received")
	script := `printf '\033[?2004h'; stty raw -echo; exec cat -v > ` + out
	id, err := c.tmuxCmd("new-window", "-d", "-t", c.SessionName, "-P", "-F", "#{pane_id}", "sh", "-c", script).Output()
	if err != nil {
		t.Fatalf("new-window: %v", err)
	}
	time.Sleep(300 * time.Millisecond) // let printf and stty take effect
	return strings.TrimSpace(string(id)), out
}

// SendKeySequence types text literally and key names as keys, in order —
// including a trailing ";", which tmux would otherwise read as a command
// separator and drop — and PasteText brackets a paste without an Enter.
func TestIntegrationSendKeySequenceAndPaste(t *testing.T) {
	c := newTestClient(t)
	pane, out := bracketedCat(t, c)

	err := c.SendKeySequence(pane, []Key{{Text: "Up"}, {Name: "Tab"}, {Text: "a;"}, {Name: "C-a"}, {Name: "Up"}, {Text: ";"}})
	if err != nil {
		t.Fatalf("SendKeySequence: %v", err)
	}
	if err := c.PasteText(pane, "x;\ny;"); err != nil {
		t.Fatalf("PasteText: %v", err)
	}
	time.Sleep(300 * time.Millisecond)

	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := "Up\ta;^A^[[A;^[[200~x;^My;^[[201~"
	if string(got) != want {
		t.Errorf("pane received %q, want %q", got, want)
	}
}

// SendLiteralText keeps trailing semicolons too.
func TestIntegrationSendLiteralTextKeepsTrailingSemicolon(t *testing.T) {
	c := newTestClient(t)
	pane, out := bracketedCat(t, c)
	if err := c.SendLiteralText(pane, `echo a\;`); err != nil {
		t.Fatalf("SendLiteralText: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	got, _ := os.ReadFile(out)
	if want := `echo a\;^M`; string(got) != want {
		t.Errorf("pane received %q, want %q", got, want)
	}
}

// CaptureScreen returns colours and puts the cursor where the typed text ends.
func TestIntegrationCaptureScreen(t *testing.T) {
	c := newTestClient(t)
	if err := c.runTmux("set-option", "-g", "default-shell", "/bin/sh"); err != nil {
		t.Fatalf("set default-shell: %v", err)
	}
	pane, err := c.NewWindowInSession(c.SessionName, "/tmp")
	if err != nil {
		t.Fatalf("NewWindowInSession: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := c.SendLiteralText(pane, `PS1='$ '; printf '\033[31mred\033[0m\n'`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := c.SendKeySequence(pane, []Key{{Text: "abc"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	sc, err := c.CaptureScreen(pane, 50)
	if err != nil {
		t.Fatalf("CaptureScreen: %v", err)
	}
	if !strings.Contains(sc.Text, "\x1b[31mred") {
		t.Errorf("colours missing from capture:\n%q", sc.Text)
	}
	lines := strings.Split(sc.Text, "\n")
	if sc.CursorLine >= len(lines) || lines[sc.CursorLine] != "$ abc" || sc.CursorCol != 5 || !sc.CursorVisible {
		t.Errorf("cursor at line %d col %d (visible %v), want after \"$ abc\" in:\n%q", sc.CursorLine, sc.CursorCol, sc.CursorVisible, sc.Text)
	}
}

// A session made by NewDetachedSession starts roomy, ResizeParkedPane sizes
// a parked pane's window, and the window goes back to "latest" so a popup
// attaching later can still resize it.
func TestIntegrationResizeParkedPane(t *testing.T) {
	c := newTestClient(t)
	if _, err := c.NewDetachedSession("mo-terms-x", "/tmp"); err != nil {
		t.Fatalf("NewDetachedSession: %v", err)
	}
	if err := c.runTmux("set-option", "-t", "mo-terms-x", "default-size", "200x50"); err != nil {
		t.Fatalf("set default-size: %v", err)
	}
	pane, err := c.NewWindowInSession("mo-terms-x", "/tmp")
	if err != nil {
		t.Fatalf("NewWindowInSession: %v", err)
	}
	size := func() string {
		out, err := c.tmuxCmd("display-message", "-p", "-t", pane, "#{window_width}x#{window_height} #{window_flags}").Output()
		if err != nil {
			t.Fatalf("display-message: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := size(); !strings.HasPrefix(got, "200x50") {
		t.Errorf("new window starts at %q, want 200x50", got)
	}
	if err := c.ResizeParkedPane(pane, 49, 24); err != nil {
		t.Fatalf("ResizeParkedPane: %v", err)
	}
	if got := size(); !strings.HasPrefix(got, "49x24") {
		t.Errorf("after resize %q, want 49x24", got)
	}
	if got := c.WindowOption(pane, "window-size"); got != "latest" {
		t.Errorf("window-size = %q, want latest", got)
	}
	if err := c.ResizeParkedPane("%9999", 49, 24); err == nil {
		t.Error("resizing a missing pane should fail")
	}
}

// TUIPane reads window 0 of the session (never another window), and
// StartTUIWindow puts the command back at index 0, or creates the session.
func TestIntegrationTUIPaneAndStart(t *testing.T) {
	c := newTestClient(t)
	p, attached, err := c.TUIPane("test")
	if err != nil || !strings.HasPrefix(p.ID, "%") || attached {
		t.Fatalf("TUIPane: %+v attached=%v err=%v", p, attached, err)
	}

	// Window 0 gone (another window keeps the session): no TUI pane.
	if _, err := c.NewWindowInSession("test", "/tmp"); err != nil {
		t.Fatalf("NewWindowInSession: %v", err)
	}
	if err := c.runTmux("kill-window", "-t", "=test:0"); err != nil {
		t.Fatalf("kill-window: %v", err)
	}
	if _, _, err := c.TUIPane("test"); err == nil {
		t.Fatal("TUIPane with no window 0: want an error")
	}

	waitCmd := func(session, want string) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			p, _, err := c.TUIPane(session)
			if err == nil && p.Command == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("window 0 of %s: want %s, got %+v (%v)", session, want, p, err)
			}
		}
	}
	if err := c.StartTUIWindow("test", "sleep 30"); err != nil {
		t.Fatalf("StartTUIWindow: %v", err)
	}
	waitCmd("test", "sleep")

	// No session at all: it's created, running the command.
	if err := c.StartTUIWindow("other", "sleep 31"); err != nil {
		t.Fatalf("StartTUIWindow (new session): %v", err)
	}
	waitCmd("other", "sleep")
	// "=" makes the session match exact: "oth" is not "other".
	if _, _, err := c.TUIPane("oth"); err == nil {
		t.Fatal("TUIPane matched a session by prefix")
	}
}

// ActiveWindow names the window in front of a session and its first pane
// (never another session's: "=" matches exactly), and SelectWindowIndex
// brings window 0 back in front.
func TestIntegrationActiveWindowAndSelect(t *testing.T) {
	c := newTestClient(t)
	w0, err := c.ActiveWindow("test")
	if err != nil || !strings.HasPrefix(w0.ID, "@") || w0.Index != 0 || w0.Attached || !strings.HasPrefix(w0.Pane, "%") {
		t.Fatalf("ActiveWindow: %+v %v", w0, err)
	}
	first, err := c.NewWindowInSession("test", "/tmp")
	if err != nil {
		t.Fatalf("NewWindowInSession: %v", err)
	}
	// A second pane, like a Claude window's sidebar: the first stays the one.
	if err := c.runTmux("split-window", "-d", "-t", "=test:1", "sleep 30"); err != nil {
		t.Fatalf("split-window: %v", err)
	}
	if err := c.runTmux("rename-window", "-t", "=test:1", "proj"); err != nil {
		t.Fatalf("rename-window: %v", err)
	}
	if err := c.runTmux("select-window", "-t", "=test:1"); err != nil {
		t.Fatalf("select-window: %v", err)
	}
	w1, err := c.ActiveWindow("test")
	if err != nil || w1.ID == w0.ID || w1.Index != 1 || w1.Name != "proj" || w1.Pane != first {
		t.Fatalf("after selecting window 1: %+v %v (first pane %s)", w1, err, first)
	}
	if err := c.SelectWindowIndex("test", 0); err != nil {
		t.Fatalf("SelectWindowIndex: %v", err)
	}
	if w, err := c.ActiveWindow("test"); err != nil || w.ID != w0.ID || w.Index != 0 {
		t.Fatalf("after SelectWindowIndex: %+v %v", w, err)
	}
	if _, err := c.ActiveWindow("tes"); err == nil {
		t.Fatal("ActiveWindow matched a session by prefix")
	}
}
