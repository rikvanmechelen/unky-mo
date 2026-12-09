package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rvanmech/unky-mo/internal/ops"
	"github.com/rvanmech/unky-mo/internal/project"
	"github.com/rvanmech/unky-mo/internal/state"
	moSync "github.com/rvanmech/unky-mo/internal/sync"
	mock_web "github.com/rvanmech/unky-mo/internal/web/mocks"
	"go.uber.org/mock/gomock"
)

// "Continue on another machine" (docs/plans/web-sync.md step 4).

const (
	thisMachine  = "11111111111111111111111111111111"
	otherMachine = "22222222222222222222222222222222"
)

type continueFixture struct {
	srv      *Server
	sync     *mock_web.MockSyncer
	sessions *mock_web.MockSessionOps
	history  *mock_web.MockSessionHistory
	// worktreeMade: a worktree for feat/search exists once WorktreeFromRemote ran.
	worktreeMade *bool
}

// newContinueFixture: this machine has project unky-mo (main checkout,
// worktree feat/login running aaaaaaaa-1111-0000-0000-000000000001 in @7) and a branch feat/search with
// no checkout.
func newContinueFixture(t *testing.T) continueFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	st := mock_web.NewMockStateReader(ctrl)
	st.EXPECT().Read().Return(&state.StateFile{Projects: []state.ProjectState{syncWindow, syncNoSess}}, nil).AnyTimes()
	pl := mock_web.NewMockProjectLister(ctrl)
	pl.EXPECT().LoadProjects().Return([]project.Project{{Name: "unky-mo", Path: "/ws/unky-mo"}}, nil).AnyTimes()
	made := false
	wt := mock_web.NewMockWorktreeReader(ctrl)
	wt.EXPECT().ListBranches("/ws/unky-mo").DoAndReturn(func(string) ([]project.Branch, error) {
		bs := []project.Branch{{Name: "main", IsMain: true}, {Name: "feat/login", WorktreePath: syncWindow.Path}}
		if made {
			bs = append(bs, project.Branch{Name: "feat/search", WorktreePath: "/ws/unky-mo.worktrees/feat/search"})
		}
		return bs, nil
	}).AnyTimes()
	sy := mock_web.NewMockSyncer(ctrl)
	sy.EXPECT().Configured().Return(true).AnyTimes()
	sy.EXPECT().Hostname().Return("laptop").AnyTimes()
	sessions := mock_web.NewMockSessionOps(ctrl)
	history := mock_web.NewMockSessionHistory(ctrl)
	srv := NewServer(Deps{
		State: st, Projects: pl, Worktrees: wt, Sync: sy, Sessions: sessions, History: history, Agents: testAgents,
		Hub: &HubInfo{Machine: thisMachine, Name: "laptop"},
	}, 0, "test")
	return continueFixture{srv: srv, sync: sy, sessions: sessions, history: history, worktreeMade: &made}
}

// ── Leaving: push with a hand-off ──────────────────────────────────────

func TestContinueOnPushesAHandoff(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Handoff("unky-mo@feat/login", syncWindow.Path, "aaaaaaaa-1111-0000-0000-000000000001", otherMachine).Return(nil, nil)
	rec := do(t, f.srv, http.MethodPost, "/api/sessions/@7/sync/continue", `{"machine":"`+otherMachine+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var got struct{ Next string }
	json.Unmarshal(rec.Body.Bytes(), &got)
	want := "/continue?" + url.Values{"name": {"unky-mo@feat/login"}, "session": {"aaaaaaaa-1111-0000-0000-000000000001"}}.Encode()
	if got.Next != want {
		t.Errorf("next = %q, want %q", got.Next, want)
	}
}

func TestContinueOnRefusals(t *testing.T) {
	f := newContinueFixture(t) // no Handoff expectation: any call fails the test
	for name, tc := range map[string]struct {
		window, body string
		want         int
	}{
		"not a machine id": {"@7", `{"machine":"../x"}`, 400},
		"this machine":     {"@7", `{"machine":"` + thisMachine + `"}`, 400},
		"no session":       {"@8", `{"machine":"` + otherMachine + `"}`, 409},
		"unknown window":   {"@99", `{"machine":"` + otherMachine + `"}`, 404},
		"not JSON":         {"@7", `nope`, 400},
	} {
		if rec := do(t, f.srv, http.MethodPost, "/api/sessions/"+tc.window+"/sync/continue", tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d, want %d (%s)", name, rec.Code, tc.want, rec.Body)
		}
	}
}

// ── Arriving: the preview ──────────────────────────────────────────────

// The preview always looks in the sync repo first: the hand-off was just
// pushed, so the once-a-minute limit doesn't apply.
func TestContinuePreview(t *testing.T) {
	f := newContinueFixture(t)
	handoff := meta("cccccccc-0000-0000-0000-000000000003", "unky-mo@feat/search", "gcp", syncPushedAt)
	handoff.Machine, handoff.HandoffTo = otherMachine, thisMachine
	f.sync.EXPECT().Sessions(true).Return([]moSync.SessionMeta{handoff}, nil).Times(2)
	for range 2 {
		rec := do(t, f.srv, http.MethodGet, "/api/sync/continue?name=unky-mo%40feat%2Fsearch&session=cccccccc-0000-0000-0000-000000000003", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var got struct {
			Entry struct {
				State     string `json:"state"`
				Machine   string `json:"machine"`
				HandoffTo string `json:"handoffTo"`
			} `json:"entry"`
			Project     bool   `json:"project"`
			Checkout    string `json:"checkout"`
			NewWorktree bool   `json:"newWorktree"`
		}
		json.Unmarshal(rec.Body.Bytes(), &got)
		if got.Entry.State != "elsewhere" || got.Entry.Machine != otherMachine || got.Entry.HandoffTo != thisMachine || !got.Project || got.Checkout != "" || !got.NewWorktree {
			t.Errorf("preview: %s", rec.Body)
		}
	}
}

func TestContinuePreviewUnknown(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Sessions(true).Return(nil, nil)
	if rec := do(t, f.srv, http.MethodGet, "/api/sync/continue?name=unky-mo&session=eeeeeeee-0000-0000-0000-000000000005", ""); rec.Code != http.StatusNotFound {
		t.Errorf("want 404, got %d", rec.Code)
	}
}

// ── Arriving: continue here ────────────────────────────────────────────

// A branch with no checkout here: the worktree is made from the remote, the
// session pulled into it, the hand-off to this machine cleared, and the
// session resumed there.
func TestContinueHereNewWorktree(t *testing.T) {
	f := newContinueFixture(t)
	handoff := meta("cccccccc-0000-0000-0000-000000000003", "unky-mo@feat/search", "gcp", syncPushedAt)
	handoff.HandoffTo = thisMachine
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{handoff}, nil).AnyTimes()
	wtPath := "/ws/unky-mo.worktrees/feat/search"
	gomock.InOrder(
		f.sessions.EXPECT().WorktreeFromRemote("/ws/unky-mo", "feat/search").DoAndReturn(func(string, string) (string, string, error) {
			*f.worktreeMade = true
			return wtPath, "", nil
		}),
		f.sync.EXPECT().Pull("unky-mo@feat/search", "cccccccc-0000-0000-0000-000000000003", wtPath).Return(nil),
		f.sync.EXPECT().ClearHandoff("unky-mo@feat/search", "cccccccc-0000-0000-0000-000000000003").Return(nil),
	)
	f.history.EXPECT().TranscriptExists(wtPath, "cccccccc-0000-0000-0000-000000000003").Return(true)
	f.sessions.EXPECT().WindowExists("unky-mo@feat/search").Return(false)
	f.sessions.EXPECT().Launch(gomock.Any()).DoAndReturn(func(p ops.LaunchParams) (*ops.LaunchResult, error) {
		if p.Cwd != wtPath || !strings.Contains(p.ShellCmd, "--resume cccccccc-0000-0000-0000-000000000003") {
			t.Errorf("launch: %+v", p)
		}
		return &ops.LaunchResult{Target: "mo:@12"}, nil
	})
	rec := do(t, f.srv, http.MethodPost, "/api/sync/continue", `{"name":"unky-mo@feat/search","sessionId":"cccccccc-0000-0000-0000-000000000003"}`)
	if got := decodeWindowID(t, rec); got != "@12" {
		t.Errorf("window %q", got)
	}
}

// The main checkout: no worktree, a pull (it's newer elsewhere), resume.
func TestContinueHereMainCheckout(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{meta("dddddddd-0000-0000-0000-000000000004", "unky-mo", "gcp", syncPushedAt)}, nil).AnyTimes()
	f.sync.EXPECT().Transcript("/ws/unky-mo", "dddddddd-0000-0000-0000-000000000004").Return(time.Time{}, false).AnyTimes()
	f.sync.EXPECT().Pull("unky-mo", "dddddddd-0000-0000-0000-000000000004", "/ws/unky-mo").Return(nil)
	f.history.EXPECT().TranscriptExists("/ws/unky-mo", "dddddddd-0000-0000-0000-000000000004").Return(true)
	f.sessions.EXPECT().WindowExists("unky-mo").Return(false)
	f.sessions.EXPECT().Launch(gomock.Any()).Return(&ops.LaunchResult{Target: "mo:@13"}, nil)
	rec := do(t, f.srv, http.MethodPost, "/api/sync/continue", `{"name":"unky-mo","sessionId":"dddddddd-0000-0000-0000-000000000004"}`)
	if got := decodeWindowID(t, rec); got != "@13" {
		t.Errorf("window %q", got)
	}
}

// Already running here: its window, nothing pulled or started.
func TestContinueHereAlreadyLive(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{meta("aaaaaaaa-1111-0000-0000-000000000001", "unky-mo@feat/login", "gcp", syncPushedAt)}, nil).AnyTimes()
	f.sync.EXPECT().Transcript(gomock.Any(), gomock.Any()).Return(syncPushedAt, true).AnyTimes()
	rec := do(t, f.srv, http.MethodPost, "/api/sync/continue", `{"name":"unky-mo@feat/login","sessionId":"aaaaaaaa-1111-0000-0000-000000000001"}`)
	if got := decodeWindowID(t, rec); got != "@7" {
		t.Errorf("window %q", got)
	}
}

func TestContinueHereRefusals(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{
		meta("ffffffff-0000-0000-0000-000000000006", "other-proj@x", "gcp", syncPushedAt),
		meta("dddddddd-0000-0000-0000-000000000004", "unky-mo", "gcp", syncPushedAt),
	}, nil).AnyTimes()
	f.sync.EXPECT().Transcript(gomock.Any(), gomock.Any()).Return(syncPushedAt.Add(time.Hour), true).AnyTimes()
	f.sync.EXPECT().Pull("unky-mo", "dddddddd-0000-0000-0000-000000000004", "/ws/unky-mo").Return(fmt.Errorf("x: %w", moSync.ErrLocalNewer)).AnyTimes()
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"not listed":                  {`{"name":"unky-mo","sessionId":"eeeeeeee-0000-0000-0000-000000000005"}`, 404},
		"project not on this machine": {`{"name":"other-proj@x","sessionId":"ffffffff-0000-0000-0000-000000000006"}`, 404},
		"not JSON":                    {`nope`, 400},
	} {
		if rec := do(t, f.srv, http.MethodPost, "/api/sync/continue", tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d, want %d (%s)", name, rec.Code, tc.want, rec.Body)
		}
	}
}

// The copy here changed after the push: it's "ahead", so there's nothing to
// pull; the session resumes from the copy here.
func TestContinueHereKeepsANewerLocalCopy(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{meta("dddddddd-0000-0000-0000-000000000004", "unky-mo", "gcp", syncPushedAt)}, nil).AnyTimes()
	f.sync.EXPECT().Transcript("/ws/unky-mo", "dddddddd-0000-0000-0000-000000000004").Return(syncPushedAt.Add(time.Hour), true).AnyTimes()
	f.history.EXPECT().TranscriptExists("/ws/unky-mo", "dddddddd-0000-0000-0000-000000000004").Return(true)
	f.sessions.EXPECT().WindowExists("unky-mo").Return(false)
	f.sessions.EXPECT().Launch(gomock.Any()).Return(&ops.LaunchResult{Target: "mo:@14"}, nil)
	rec := do(t, f.srv, http.MethodPost, "/api/sync/continue", `{"name":"unky-mo","sessionId":"dddddddd-0000-0000-0000-000000000004"}`)
	if got := decodeWindowID(t, rec); got != "@14" {
		t.Errorf("window %q", got)
	}
}

// GET /api/sync names this machine and each entry's hand-off, for the
// dashboard's banner.
func TestSyncAllNamesHandoffs(t *testing.T) {
	f := newContinueFixture(t)
	h := meta("cccccccc-0000-0000-0000-000000000003", "unky-mo@feat/search", "gcp", syncPushedAt)
	h.Machine, h.HandoffTo, h.HandoffAt = otherMachine, thisMachine, syncPushedAt
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{h}, nil)
	rec := do(t, f.srv, http.MethodGet, "/api/sync", "")
	var got struct {
		Machine string `json:"machine"`
		Entries []struct {
			Machine   string `json:"machine"`
			HandoffTo string `json:"handoffTo"`
			HandoffAt string `json:"handoffAt"`
		} `json:"entries"`
	}
	json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Machine != thisMachine || len(got.Entries) != 1 || got.Entries[0].HandoffTo != thisMachine || got.Entries[0].Machine != otherMachine || got.Entries[0].HandoffAt == "" {
		t.Errorf("got %s", rec.Body)
	}
}

// A listed session whose id isn't a Claude session id is refused before
// anything changes: no worktree, no pull, no hand-off cleared.
func TestContinueHereChecksTheIDFirst(t *testing.T) {
	f := newContinueFixture(t)
	odd := meta("not-a-uuid-1", "unky-mo@feat/search", "gcp", syncPushedAt)
	odd.HandoffTo = thisMachine
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{odd}, nil).AnyTimes()
	// No WorktreeFromRemote, Pull or ClearHandoff expectations.
	if rec := do(t, f.srv, http.MethodPost, "/api/sync/continue", `{"name":"unky-mo@feat/search","sessionId":"not-a-uuid-1"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("want 400, got %d %s", rec.Code, rec.Body)
	}
}

// ── The project page (step 6): pull one, and fill in what's missing ─────

const (
	pullID  = "abababab-0000-0000-0000-000000000007"
	fillID1 = "cdcdcdcd-0000-0000-0000-000000000008"
	fillID2 = "efefefef-0000-0000-0000-000000000009"
)

func TestSyncPullAny(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{
		meta(pullID, "unky-mo@feat/login", "gcp", syncPushedAt),
		meta(fillID1, "unky-mo@feat/search", "gcp", syncPushedAt), // no checkout here
	}, nil).AnyTimes()
	f.sync.EXPECT().Transcript(syncWindow.Path, pullID).Return(syncPushedAt.Add(-time.Hour), true).AnyTimes()
	f.sync.EXPECT().Pull("unky-mo@feat/login", pullID, syncWindow.Path).Return(nil)
	if rec := do(t, f.srv, http.MethodPost, "/api/sync/pull", `{"name":"unky-mo@feat/login","sessionId":"`+pullID+`"}`); rec.Code != http.StatusOK {
		t.Errorf("pull: %d %s", rec.Code, rec.Body)
	}
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"not listed":       {`{"name":"unky-mo","sessionId":"` + fillID2 + `"}`, 404},
		"no checkout here": {`{"name":"unky-mo@feat/search","sessionId":"` + fillID1 + `"}`, 409},
		"not a session id": {`{"name":"unky-mo","sessionId":"../x"}`, 400},
	} {
		if rec := do(t, f.srv, http.MethodPost, "/api/sync/pull", tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d, want %d (%s)", name, rec.Code, tc.want, rec.Body)
		}
	}
}

// The live session's own transcript is never pulled over.
func TestSyncPullAnyRefusesALiveSession(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{meta(syncWindow.SessionID, "unky-mo@feat/login", "gcp", syncPushedAt)}, nil).AnyTimes()
	f.sync.EXPECT().Transcript(gomock.Any(), gomock.Any()).Return(syncPushedAt.Add(-time.Hour), true).AnyTimes()
	if rec := do(t, f.srv, http.MethodPost, "/api/sync/pull", `{"name":"unky-mo@feat/login","sessionId":"`+syncWindow.SessionID+`"}`); rec.Code != http.StatusConflict {
		t.Errorf("want 409, got %d %s", rec.Code, rec.Body)
	}
}

// Opening the project page pulls the project's sessions that have a
// checkout here but no copy at all; an existing copy (older or not), a
// branch with no checkout and another project are left alone. Once a
// minute per project.
func TestSyncFill(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{
		meta(fillID1, "unky-mo", "gcp", syncPushedAt),            // missing here: pulled
		meta(fillID2, "unky-mo@feat/login", "gcp", syncPushedAt), // an older copy here: left
		meta(pullID, "unky-mo@feat/search", "gcp", syncPushedAt), // no checkout: left
		meta("aaaaaaaa-9999-0000-0000-000000000010", "other@x", "gcp", syncPushedAt),
	}, nil).AnyTimes()
	f.sync.EXPECT().Transcript("/ws/unky-mo", fillID1).Return(time.Time{}, false).AnyTimes()
	f.sync.EXPECT().Transcript(syncWindow.Path, fillID2).Return(syncPushedAt.Add(-time.Hour), true).AnyTimes()
	f.sync.EXPECT().Pull("unky-mo", fillID1, "/ws/unky-mo").Return(nil).Times(1)
	for i, want := range []string{`{"pulled":1}`, `{"pulled":0}`} {
		rec := do(t, f.srv, http.MethodPost, "/api/sync/fill", `{"project":"unky-mo"}`)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("fill %d: %d %s, want %s", i, rec.Code, rec.Body, want)
		}
	}
}

// ── Removing and pruning (step 8) ──────────────────────────────────────

// A push says what it pruned.
func TestSyncPushReportsPruned(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Push("unky-mo@feat/login", syncWindow.Path, syncWindow.SessionID).Return([]moSync.SessionMeta{{SessionID: "x"}, {SessionID: "y"}}, nil)
	rec := do(t, f.srv, http.MethodPost, "/api/sessions/@7/sync", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"pruned":2}` {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// Removing from the sync repo is confirmed first (409 + choices), like the
// web's other destructive actions, and only for a listed session.
func TestSyncRemove(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Sessions(false).Return([]moSync.SessionMeta{meta(pullID, "unky-mo@feat/login", "gcp", syncPushedAt)}, nil).AnyTimes()
	f.sync.EXPECT().Transcript(gomock.Any(), gomock.Any()).Return(syncPushedAt, true).AnyTimes()
	rec := do(t, f.srv, http.MethodPost, "/api/sync/remove", `{"name":"unky-mo@feat/login","sessionId":"`+pullID+`"}`)
	var conflict struct {
		Error   string   `json:"error"`
		Choices []string `json:"choices"`
	}
	json.Unmarshal(rec.Body.Bytes(), &conflict)
	if rec.Code != http.StatusConflict || strings.Join(conflict.Choices, ",") != "remove" || !strings.Contains(conflict.Error, `"t-`+pullID+`"`) {
		t.Fatalf("unconfirmed: %d %s", rec.Code, rec.Body)
	}
	f.sync.EXPECT().Remove("unky-mo@feat/login", pullID).Return(nil)
	if rec := do(t, f.srv, http.MethodPost, "/api/sync/remove", `{"name":"unky-mo@feat/login","sessionId":"`+pullID+`","confirm":true}`); rec.Code != http.StatusOK {
		t.Errorf("confirmed: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, f.srv, http.MethodPost, "/api/sync/remove", `{"name":"unky-mo","sessionId":"`+pullID+`","confirm":true}`); rec.Code != http.StatusNotFound {
		t.Errorf("not listed: %d", rec.Code)
	}
}

// ── Machines in the sync repo ("Continue on…" lists them) ──────────────

func TestSyncHereRegistersThisMachine(t *testing.T) {
	f := newContinueFixture(t)
	f.srv.deps.Hub.Addrs = func() []string { return []string{"https://laptop.local:7890"} }
	f.sync.EXPECT().Register(gomock.Any()).DoAndReturn(func(m moSync.MachineRecord) error {
		if m.ID != thisMachine || m.Name != "laptop" || strings.Join(m.Addrs, " ") != "https://laptop.local:7890 https://unky.run.app" {
			t.Errorf("record = %+v", m)
		}
		return nil
	}).Times(1)
	for range 2 { // the same address again: nothing new to write
		if rec := do(t, f.srv, http.MethodPost, "/api/sync/here", `{"origin":"https://unky.run.app"}`); rec.Code != http.StatusOK {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	}
	for _, bad := range []string{`{"origin":"javascript:alert(1)"}`, `{"origin":"https://x/path"}`, `{"origin":""}`, `nope`} {
		if rec := do(t, f.srv, http.MethodPost, "/api/sync/here", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", bad, rec.Code)
		}
	}
}

func TestSyncMachinesListsTheOthers(t *testing.T) {
	f := newContinueFixture(t)
	f.sync.EXPECT().Machines().Return([]moSync.MachineRecord{
		{ID: thisMachine, Name: "laptop"},
		{ID: otherMachine, Name: "GCP", Addrs: []string{"https://unky.run.app"}, SeenAt: syncPushedAt},
	}, nil)
	rec := do(t, f.srv, http.MethodGet, "/api/sync/machines", "")
	var got struct {
		Self     string `json:"self"`
		Machines []struct {
			ID    string   `json:"id"`
			Name  string   `json:"name"`
			Addrs []string `json:"addrs"`
		} `json:"machines"`
	}
	json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Self != thisMachine || len(got.Machines) != 1 || got.Machines[0].Name != "GCP" || got.Machines[0].Addrs[0] != "https://unky.run.app" {
		t.Errorf("got %s", rec.Body)
	}
}
