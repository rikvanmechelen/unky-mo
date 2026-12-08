package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/rvanmech/unky-mo/internal/notify"
)

// A NotifyRestart socket message (`mo restart`, the web's "Restart mo")
// restarts like ctrl+alt+r: it flags the re-exec and quits.
func TestRestartNotificationQuitsForReExec(t *testing.T) {
	m := Model{}
	next, cmd := m.Update(notificationMsg(notify.Notification{Type: notify.NotifyRestart}))
	if !next.(Model).restartRequested {
		t.Fatal("restartRequested should be set")
	}
	if cmd == nil {
		t.Fatal("expected a quit command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %T", cmd())
	}
}

// The session tick re-binds a hook socket whose file vanished and says so;
// with the file intact, or no server, it does nothing.
func TestHealHookSocket(t *testing.T) {
	if cmd := (Model{}).healHookSocket(); cmd != nil {
		t.Fatal("no server: want no command")
	}
	dir, err := os.MkdirTemp("/tmp", "mo-tui-test-*") // short: macOS socket path limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "hook.sock")
	srv := notify.NewServer(path)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	m := Model{notifServer: srv}

	if cmd := m.healHookSocket(); cmd != nil {
		t.Fatalf("socket intact: want no command, got %v", cmd())
	}
	os.Remove(path)
	cmd := m.healHookSocket()
	if cmd == nil {
		t.Fatal("socket gone: want a status message")
	}
	if msg, ok := cmd().(statusMsgEvent); !ok || !strings.Contains(string(msg), "listening again") {
		t.Errorf("got %#v", cmd())
	}
	if !notify.Answering(path) {
		t.Error("socket not answering after the heal")
	}
}
