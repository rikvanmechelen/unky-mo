package sync

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rvanmech/unky-mo/internal/claude"
)

// Several sessions per checkout: each pushed session has a directory of its
// own (sessionDir), so a second session in a checkout doesn't replace the
// first. Directories of the old one-per-checkout layout (DirHash of the sync
// name) keep working, and older mo versions read the new ones: both hold the
// same two files, encrypted with the directory's name as associated data.

// multiFixture: a sync repo with a remote (seeded with one legacy session
// of another project), a key, a temporary HOME, and a checkout with the
// given transcripts in its Claude projects directory.
func multiFixture(t *testing.T, sessions ...string) (key Key, syncDir, checkout string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	t.Setenv("HOME", t.TempDir())
	key = freshKey(t)
	t.Setenv(keyEnvVar, base64.StdEncoding.EncodeToString(key[:]))
	syncDir = initTestSyncRepo(t, key, "other", "other-0001")
	checkout = filepath.Join(t.TempDir(), "alpha")
	for _, id := range sessions {
		writeTranscript(t, checkout, id, `{"type":"user","message":"`+id+`"}`)
	}
	return key, syncDir, checkout
}

func writeTranscript(t *testing.T, checkout, id, body string) string {
	t.Helper()
	dir := claude.ProjectsDirForPath(checkout)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(body+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func sessionIDs(t *testing.T, syncDir, project string) map[string]SessionMeta {
	t.Helper()
	list, err := ListLocal(syncDir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]SessionMeta{}
	for _, m := range list {
		if m.ProjectName == project {
			if _, dup := out[m.SessionID]; dup {
				t.Errorf("session %s listed twice", m.SessionID)
			}
			out[m.SessionID] = m
		}
	}
	return out
}

func TestPushKeepsSessionsApart(t *testing.T) {
	key, syncDir, checkout := multiFixture(t, "sess-aaaa1111", "sess-bbbb2222")
	for _, id := range []string{"sess-aaaa1111", "sess-bbbb2222"} {
		if err := Push("alpha", checkout, syncDir, id); err != nil {
			t.Fatalf("Push %s: %v", id, err)
		}
	}
	got := sessionIDs(t, syncDir, "alpha")
	if len(got) != 2 {
		t.Fatalf("want both sessions synced, got %v", got)
	}
	for _, id := range []string{"sess-aaaa1111", "sess-bbbb2222"} {
		if _, err := os.Stat(filepath.Join(syncDir, sessionDir(key, "alpha", id), metaFilename)); err != nil {
			t.Errorf("%s: no directory of its own: %v", id, err)
		}
	}
	// Pushing one again replaces only its own copy.
	if err := Push("alpha", checkout, syncDir, "sess-aaaa1111"); err != nil {
		t.Fatal(err)
	}
	if got := sessionIDs(t, syncDir, "alpha"); len(got) != 2 {
		t.Fatalf("after a second push: %v", got)
	}
	// The other project's session is untouched.
	if got := sessionIDs(t, syncDir, "other"); len(got) != 1 {
		t.Errorf("other project: %v", got)
	}
}

// A session in the old one-per-checkout directory moves to its own when it's
// pushed again; another session's push leaves the old directory alone.
func TestPushMovesItsLegacySlot(t *testing.T) {
	key, syncDir, checkout := multiFixture(t, "sess-bbbb2222")
	legacy := filepath.Join(syncDir, DirHash(key, "other"))

	writeTranscript(t, checkout, "other-0001", `{"type":"user","message":"again"}`)
	if err := Push("alpha", checkout, syncDir, "sess-bbbb2222"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("another session's push removed the legacy directory: %v", err)
	}

	// "other-0001" was synced in the old layout under "other": pushing it
	// again (from "other") moves it.
	otherCheckout := filepath.Join(t.TempDir(), "other")
	writeTranscript(t, otherCheckout, "other-0001", `{"type":"user","message":"again"}`)
	if err := Push("other", otherCheckout, syncDir, "other-0001"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Errorf("legacy directory still there after its session was pushed again: %v", err)
	}
	if _, err := os.Stat(filepath.Join(syncDir, sessionDir(key, "other", "other-0001"), sessionFilename)); err != nil {
		t.Errorf("session not in its own directory: %v", err)
	}
	if got := sessionIDs(t, syncDir, "other"); len(got) != 1 {
		t.Errorf("other: %v", got)
	}
}

// A session in both layouts (an older mo pushed it again after a newer one
// had) is listed once, the newest push.
func TestListDedupesBothLayouts(t *testing.T) {
	key, syncDir, _ := multiFixture(t)
	newer := time.Now().Truncate(time.Second)
	writeEntry(t, key, syncDir, sessionDir(key, "other", "other-0001"), SessionMeta{SessionID: "other-0001", ProjectName: "other", Hostname: "new", PushedAt: newer})
	got := sessionIDs(t, syncDir, "other")
	if len(got) != 1 || got["other-0001"].Hostname != "new" {
		t.Errorf("want the newest copy once, got %v", got)
	}
}

func TestPullSessionPullsThatOne(t *testing.T) {
	_, syncDir, checkout := multiFixture(t, "sess-aaaa1111", "sess-bbbb2222")
	for _, id := range []string{"sess-aaaa1111", "sess-bbbb2222"} {
		if err := Push("alpha", checkout, syncDir, id); err != nil {
			t.Fatal(err)
		}
	}
	// Another machine: the same checkout, no transcripts yet.
	t.Setenv("HOME", t.TempDir())
	there := filepath.Join(t.TempDir(), "alpha")
	meta, err := PullSession(syncDir, "alpha", "sess-aaaa1111", there)
	if err != nil {
		t.Fatalf("PullSession: %v", err)
	}
	if meta.SessionID != "sess-aaaa1111" {
		t.Errorf("pulled %s", meta.SessionID)
	}
	dir := claude.ProjectsDirForPath(there)
	if _, err := os.Stat(filepath.Join(dir, "sess-aaaa1111.jsonl")); err != nil {
		t.Errorf("not pulled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sess-bbbb2222.jsonl")); !os.IsNotExist(err) {
		t.Errorf("pulled a session that wasn't asked for: %v", err)
	}
	if _, err := PullSession(syncDir, "alpha", "sess-cccc3333", there); err == nil {
		t.Error("an unknown session: want an error")
	}
	if _, err := PullSession(syncDir, "beta", "sess-aaaa1111", there); err == nil {
		t.Error("a session of another checkout: want an error")
	}
}

// Pull without a session (mo sync pull <project>) takes the newest push.
func TestPullTakesTheNewest(t *testing.T) {
	_, syncDir, checkout := multiFixture(t, "sess-aaaa1111", "sess-bbbb2222")
	if err := Push("alpha", checkout, syncDir, "sess-aaaa1111"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // pushed_at has second precision in practice
	if err := Push("alpha", checkout, syncDir, "sess-bbbb2222"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	meta, err := Pull("alpha", filepath.Join(t.TempDir(), "alpha"), syncDir)
	if err != nil {
		t.Fatal(err)
	}
	if meta.SessionID != "sess-bbbb2222" {
		t.Errorf("want the newest push, got %s", meta.SessionID)
	}
}

func writeEntry(t *testing.T, key Key, syncDir, dirName string, meta SessionMeta) {
	t.Helper()
	dir := filepath.Join(syncDir, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeMeta(key, dir, dirName, meta); err != nil {
		t.Fatal(err)
	}
	if err := EncryptFile(key, writeTmp(t, []byte(`{"x":1}`)), filepath.Join(dir, sessionFilename), adSession(dirName)); err != nil {
		t.Fatal(err)
	}
}

// Two machines: the second pushes after the first without having pulled.
// The push catches up with the remote and goes through, and both sessions
// are in the repo.
func TestPushCatchesUpWithTheRemote(t *testing.T) {
	_, syncDir, checkout := multiFixture(t, "sess-aaaa1111", "sess-bbbb2222")
	remote := strings.TrimSpace(gitOut(t, syncDir, "remote", "get-url", "origin"))
	second := filepath.Join(t.TempDir(), "sync2")
	if out, err := exec.Command("git", "clone", "-q", "-b", "main", remote, second).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	gitOut(t, second, "config", "user.email", "t@t")
	gitOut(t, second, "config", "user.name", "t")

	if err := Push("alpha", checkout, syncDir, "sess-aaaa1111"); err != nil {
		t.Fatalf("first machine: %v", err)
	}
	if err := Push("alpha", checkout, second, "sess-bbbb2222"); err != nil {
		t.Fatalf("second machine, behind the remote: %v", err)
	}
	if err := gitRun(syncDir, "pull"); err != nil {
		t.Fatal(err)
	}
	if got := sessionIDs(t, syncDir, "alpha"); len(got) != 2 {
		t.Errorf("want both sessions in the repo, got %v", got)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return string(out)
}

// The same session pushed from two machines (continued on one, then back on
// the other): the push being made now wins, it doesn't fail.
func TestPushOfTheSameSessionFromTwoMachinesTheLastWins(t *testing.T) {
	_, syncDir, checkout := multiFixture(t, "sess-aaaa1111")
	remote := strings.TrimSpace(gitOut(t, syncDir, "remote", "get-url", "origin"))
	second := filepath.Join(t.TempDir(), "sync2")
	if out, err := exec.Command("git", "clone", "-q", "-b", "main", remote, second).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v %s", err, out)
	}
	gitOut(t, second, "config", "user.email", "t@t")
	gitOut(t, second, "config", "user.name", "t")

	if _, err := PushWith("alpha", checkout, syncDir, "sess-aaaa1111", PushOptions{HandoffTo: "first"}); err != nil {
		t.Fatal(err)
	}
	if _, err := PushWith("alpha", checkout, second, "sess-aaaa1111", PushOptions{HandoffTo: "second"}); err != nil {
		t.Fatalf("the later push of the same session: %v", err)
	}
	if err := gitRun(syncDir, "pull"); err != nil {
		t.Fatal(err)
	}
	if got := sessionIDs(t, syncDir, "alpha")["sess-aaaa1111"].HandoffTo; got != "second" {
		t.Errorf("hand-off = %q, want the later push's", got)
	}
	if out := gitOut(t, second, "status", "--porcelain"); out != "" {
		t.Errorf("second clone left dirty: %s", out)
	}
}
