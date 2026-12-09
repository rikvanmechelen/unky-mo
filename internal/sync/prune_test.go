package sync

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rvanmech/unky-mo/internal/claude"
)

func projectsDir(checkout string) string { return claude.ProjectsDirForPath(checkout) }

// Removing and pruning (docs/plans/web-sync.md step 8): every pushed
// session stays until removed, so a push prunes automatically.

func TestRemove(t *testing.T) {
	key, syncDir, checkout := multiFixture(t, "sess-aaaa1111", "sess-bbbb2222")
	for _, id := range []string{"sess-aaaa1111", "sess-bbbb2222"} {
		if err := Push("alpha", checkout, syncDir, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := Remove(syncDir, "alpha", "sess-aaaa1111"); err != nil {
		t.Fatal(err)
	}
	got := sessionIDs(t, syncDir, "alpha")
	if _, ok := got["sess-aaaa1111"]; ok || len(got) != 1 {
		t.Errorf("after remove: %v", got)
	}
	if _, err := os.Stat(filepath.Join(syncDir, sessionDir(key, "alpha", "sess-aaaa1111"))); !os.IsNotExist(err) {
		t.Errorf("directory still there: %v", err)
	}
	// The local transcript is never touched.
	if _, err := os.Stat(filepath.Join(projectsDir(checkout), "sess-aaaa1111.jsonl")); err != nil {
		t.Errorf("local transcript gone: %v", err)
	}
	if err := Remove(syncDir, "alpha", "sess-aaaa1111"); err == nil {
		t.Error("removing it twice: want an error")
	}
	// The old layout's directory goes too.
	if err := Remove(syncDir, "other", "other-0001"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(syncDir, DirHash(key, "other"))); !os.IsNotExist(err) {
		t.Errorf("legacy directory still there: %v", err)
	}
}

// A push keeps its checkout's newest N; the pushed session and a pending
// hand-off are kept whatever their age in that count.
func TestPushPrunesItsCheckout(t *testing.T) {
	key, syncDir, checkout := multiFixture(t, "sess-new00001")
	old := time.Now().Add(-48 * time.Hour)
	for i, id := range []string{"sess-old00001", "sess-old00002", "sess-old00003"} {
		m := SessionMeta{SessionID: id, ProjectName: "alpha", Hostname: "h", PushedAt: old.Add(time.Duration(i) * time.Hour)}
		if id == "sess-old00001" {
			m.HandoffTo, m.HandoffAt = "somewhere", m.PushedAt // a pending hand-off
		}
		writeEntry(t, key, syncDir, sessionDir(key, "alpha", id), m)
	}
	// Another checkout's sessions don't count towards alpha's.
	writeEntry(t, key, syncDir, sessionDir(key, "beta", "sess-beta0001"), SessionMeta{SessionID: "sess-beta0001", ProjectName: "beta", PushedAt: old})
	if err := commitAndPush(syncDir); err != nil {
		t.Fatal(err)
	}
	res, err := PushWith("alpha", checkout, syncDir, "sess-new00001", PushOptions{Limits: &Limits{KeepPerCheckout: 2}})
	if err != nil {
		t.Fatal(err)
	}
	got := sessionIDs(t, syncDir, "alpha")
	// Kept: the pushed one, the hand-off, and the newest other (old00003).
	for _, id := range []string{"sess-new00001", "sess-old00001", "sess-old00003"} {
		if _, ok := got[id]; !ok {
			t.Errorf("%s pruned", id)
		}
	}
	if _, ok := got["sess-old00002"]; ok {
		t.Error("sess-old00002 kept: want it pruned")
	}
	if len(res.Pruned) != 1 || res.Pruned[0].SessionID != "sess-old00002" {
		t.Errorf("reported %v", res.Pruned)
	}
	if len(sessionIDs(t, syncDir, "beta")) != 1 {
		t.Error("another checkout was pruned")
	}
}

// Anything older than the age limit goes on any push, hand-off or not;
// never the pushed session.
func TestPushPrunesOldSessions(t *testing.T) {
	key, syncDir, checkout := multiFixture(t, "sess-new00001")
	ancient := time.Now().Add(-100 * 24 * time.Hour)
	writeEntry(t, key, syncDir, sessionDir(key, "beta", "sess-anc00001"), SessionMeta{SessionID: "sess-anc00001", ProjectName: "beta", PushedAt: ancient, HandoffTo: "x", HandoffAt: ancient})
	writeEntry(t, key, syncDir, sessionDir(key, "beta", "sess-rec00001"), SessionMeta{SessionID: "sess-rec00001", ProjectName: "beta", PushedAt: time.Now().Add(-time.Hour)})
	if err := commitAndPush(syncDir); err != nil {
		t.Fatal(err)
	}
	res, err := PushWith("alpha", checkout, syncDir, "sess-new00001", PushOptions{Limits: &Limits{MaxAge: 90 * 24 * time.Hour}})
	if err != nil {
		t.Fatal(err)
	}
	beta := sessionIDs(t, syncDir, "beta")
	if _, ok := beta["sess-anc00001"]; ok {
		t.Error("a 100-day-old session survived a 90-day limit")
	}
	if _, ok := beta["sess-rec00001"]; !ok {
		t.Error("a recent session was pruned")
	}
	if len(res.Pruned) != 1 {
		t.Errorf("reported %v", res.Pruned)
	}
}

// Limits of 0 turn pruning off.
func TestPushPrunesNothingWhenOff(t *testing.T) {
	key, syncDir, checkout := multiFixture(t, "sess-new00001")
	writeEntry(t, key, syncDir, sessionDir(key, "alpha", "sess-anc00001"), SessionMeta{SessionID: "sess-anc00001", ProjectName: "alpha", PushedAt: time.Now().Add(-1000 * 24 * time.Hour)})
	if err := commitAndPush(syncDir); err != nil {
		t.Fatal(err)
	}
	if _, err := PushWith("alpha", checkout, syncDir, "sess-new00001", PushOptions{Limits: &Limits{}}); err != nil {
		t.Fatal(err)
	}
	if len(sessionIDs(t, syncDir, "alpha")) != 2 {
		t.Error("pruned with pruning off")
	}
}

// mo sync prune: every checkout to its newest N, and the age limit;
// a dry run says what it would remove and removes nothing.
func TestPrune(t *testing.T) {
	key, syncDir, _ := multiFixture(t)
	now := time.Now()
	for i, id := range []string{"sess-a0000001", "sess-a0000002", "sess-a0000003"} {
		writeEntry(t, key, syncDir, sessionDir(key, "alpha", id), SessionMeta{SessionID: id, ProjectName: "alpha", PushedAt: now.Add(-time.Duration(3-i) * time.Hour)})
	}
	if err := commitAndPush(syncDir); err != nil {
		t.Fatal(err)
	}
	dry, err := Prune(syncDir, PruneOptions{Limits: Limits{KeepPerCheckout: 1}, DryRun: true})
	if err != nil || len(dry) != 2 {
		t.Fatalf("dry run: %v %v", dry, err)
	}
	if len(sessionIDs(t, syncDir, "alpha")) != 3 {
		t.Fatal("the dry run removed something")
	}
	gone, err := Prune(syncDir, PruneOptions{Limits: Limits{KeepPerCheckout: 1}})
	if err != nil || len(gone) != 2 {
		t.Fatalf("prune: %v %v", gone, err)
	}
	if got := sessionIDs(t, syncDir, "alpha"); len(got) != 1 || got["sess-a0000003"].SessionID == "" {
		t.Errorf("kept %v, want the newest", got)
	}
}
