package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rvanmech/unky-mo/internal/project"
	"github.com/rvanmech/unky-mo/internal/state"
	moSync "github.com/rvanmech/unky-mo/internal/sync"
	mock_web "github.com/rvanmech/unky-mo/internal/web/mocks"
	"go.uber.org/mock/gomock"
)

// Window @7 runs session "aaaaaaaa-1111-0000-0000-000000000001" in the worktree unky-mo@feat/login; its
// sync name is "unky-mo@feat/login" (from the window name, like the
// sidebar's). Window @8 has no session.
var (
	syncWindow   = state.ProjectState{Name: "unky-mo", Parent: "unky-mo", WindowName: "unky-mo@feat/login [Fix login]", WindowID: "@7", SessionID: "aaaaaaaa-1111-0000-0000-000000000001", Path: "/ws/unky-mo.worktrees/feat-login", Status: "idle"}
	syncNoSess   = state.ProjectState{Name: "unky-mo", WindowName: "unky-mo", WindowID: "@8", Path: "/ws/unky-mo", Status: "none"}
	syncPushedAt = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
)

func syncFixture(t *testing.T) (*Server, *mock_web.MockSyncer) {
	t.Helper()
	ctrl := gomock.NewController(t)
	st := mock_web.NewMockStateReader(ctrl)
	st.EXPECT().Read().Return(&state.StateFile{Projects: []state.ProjectState{syncWindow, syncNoSess}}, nil).AnyTimes()
	sy := mock_web.NewMockSyncer(ctrl)
	sy.EXPECT().Configured().Return(true).AnyTimes()
	sy.EXPECT().Hostname().Return("laptop").AnyTimes()
	return NewServer(Deps{State: st, Sync: sy}, 0, "test"), sy
}

type syncBody struct {
	Configured bool   `json:"configured"`
	Name       string `json:"name"`
	Live       *struct {
		SessionID string `json:"sessionId"`
		State     string `json:"state"`
		Host      string `json:"host"`
	} `json:"live"`
	Sessions []struct {
		SessionID string `json:"sessionId"`
		Title     string `json:"title"`
		Host      string `json:"host"`
		State     string `json:"state"`
		Live      bool   `json:"live"`
	} `json:"sessions"`
	CheckedAt string `json:"checkedAt"`
}

func readSync(t *testing.T, srv *Server, path string) syncBody {
	t.Helper()
	rec := do(t, srv, http.MethodGet, path, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	var b syncBody
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func meta(id, name, host string, at time.Time) moSync.SessionMeta {
	return moSync.SessionMeta{SessionID: id, Title: "t-" + id, ProjectName: name, Hostname: host, PushedAt: at}
}

// The states, for the window's checkout only (another checkout's sessions
// aren't listed): synced, changed here since the push, a newer push from
// another machine (or not here at all), and a live session never synced.
func TestSyncStates(t *testing.T) {
	const name = "unky-mo@feat/login"
	cases := []struct {
		name     string
		metas    []moSync.SessionMeta
		local    map[string]time.Time // session id -> local transcript's mtime (absent: not here)
		live     string               // want the live session's state
		sessions map[string]string    // want each listed session's state
	}{
		{"current", []moSync.SessionMeta{meta("aaaaaaaa-1111-0000-0000-000000000001", name, "laptop", syncPushedAt)},
			map[string]time.Time{"aaaaaaaa-1111-0000-0000-000000000001": syncPushedAt.Add(-time.Minute)}, "current", map[string]string{"aaaaaaaa-1111-0000-0000-000000000001": "current"}},
		{"ahead", []moSync.SessionMeta{meta("aaaaaaaa-1111-0000-0000-000000000001", name, "laptop", syncPushedAt)},
			map[string]time.Time{"aaaaaaaa-1111-0000-0000-000000000001": syncPushedAt.Add(time.Hour)}, "ahead", map[string]string{"aaaaaaaa-1111-0000-0000-000000000001": "ahead"}},
		{"behind: pushed elsewhere after the local copy", []moSync.SessionMeta{meta("aaaaaaaa-1111-0000-0000-000000000001", name, "gcp", syncPushedAt)},
			map[string]time.Time{"aaaaaaaa-1111-0000-0000-000000000001": syncPushedAt.Add(-time.Hour)}, "behind", map[string]string{"aaaaaaaa-1111-0000-0000-000000000001": "behind"}},
		{"pulled: stamped with the push", []moSync.SessionMeta{meta("aaaaaaaa-1111-0000-0000-000000000001", name, "gcp", syncPushedAt)},
			map[string]time.Time{"aaaaaaaa-1111-0000-0000-000000000001": syncPushedAt}, "current", map[string]string{"aaaaaaaa-1111-0000-0000-000000000001": "current"}},
		{"unsynced live, another one waiting", []moSync.SessionMeta{meta("other-2", name, "gcp", syncPushedAt), meta("x-3", "unky-mo", "gcp", syncPushedAt)},
			map[string]time.Time{"aaaaaaaa-1111-0000-0000-000000000001": syncPushedAt}, "unsynced", map[string]string{"other-2": "behind"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, sy := syncFixture(t)
			sy.EXPECT().Sessions(false).Return(c.metas, nil)
			sy.EXPECT().Transcript(syncWindow.Path, gomock.Any()).DoAndReturn(func(_, id string) (time.Time, bool) {
				at, ok := c.local[id]
				return at, ok
			}).AnyTimes()
			b := readSync(t, srv, "/api/sessions/@7/sync")
			if !b.Configured || b.Name != name {
				t.Errorf("configured %v name %q", b.Configured, b.Name)
			}
			if b.Live == nil || b.Live.SessionID != "aaaaaaaa-1111-0000-0000-000000000001" || b.Live.State != c.live {
				t.Errorf("live = %+v, want state %s", b.Live, c.live)
			}
			got := map[string]string{}
			for _, s := range b.Sessions {
				got[s.SessionID] = s.State
				if s.Live != (s.SessionID == "aaaaaaaa-1111-0000-0000-000000000001") {
					t.Errorf("%s: live %v", s.SessionID, s.Live)
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(c.sessions) {
				t.Errorf("sessions = %v, want %v", got, c.sessions)
			}
		})
	}
}

// ?fetch=1 checks the remote at most once a minute; the rest read what's
// here.
func TestSyncFetchIsRateLimited(t *testing.T) {
	srv, sy := syncFixture(t)
	sy.EXPECT().Transcript(gomock.Any(), gomock.Any()).Return(time.Time{}, false).AnyTimes()
	gomock.InOrder(
		sy.EXPECT().Sessions(true).Return(nil, nil),
		sy.EXPECT().Sessions(false).Return(nil, nil),
	)
	if b := readSync(t, srv, "/api/sessions/@7/sync?fetch=1"); b.CheckedAt == "" {
		t.Error("checkedAt missing after a fetch")
	}
	readSync(t, srv, "/api/sessions/@7/sync?fetch=1")
}

func TestSyncNotConfigured(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := mock_web.NewMockStateReader(ctrl)
	st.EXPECT().Read().Return(&state.StateFile{Projects: []state.ProjectState{syncWindow}}, nil).AnyTimes()
	sy := mock_web.NewMockSyncer(ctrl)
	sy.EXPECT().Configured().Return(false).AnyTimes()
	srv := NewServer(Deps{State: st, Sync: sy}, 0, "test")
	if b := readSync(t, srv, "/api/sessions/@7/sync"); b.Configured || len(b.Sessions) != 0 {
		t.Errorf("got %+v", b)
	}
	// Nothing to push to: no Push call.
	if rec := do(t, srv, http.MethodPost, "/api/sessions/@7/sync", ""); rec.Code != http.StatusConflict {
		t.Errorf("push: want 409, got %d", rec.Code)
	}
}

// A push sends the window's live session, its sync name and checkout from
// the state row; nothing the browser names.
func TestSyncPush(t *testing.T) {
	srv, sy := syncFixture(t)
	sy.EXPECT().Push("unky-mo@feat/login", syncWindow.Path, "aaaaaaaa-1111-0000-0000-000000000001").Return(nil, nil)
	if rec := do(t, srv, http.MethodPost, "/api/sessions/@7/sync", `{"sessionId":"evil"}`); rec.Code != http.StatusOK {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
	// No session in the window, or an unknown window: no Push call.
	if rec := do(t, srv, http.MethodPost, "/api/sessions/@8/sync", ""); rec.Code != http.StatusConflict {
		t.Errorf("no session: want 409, got %d", rec.Code)
	}
	if rec := do(t, srv, http.MethodPost, "/api/sessions/@99/sync", ""); rec.Code != http.StatusNotFound {
		t.Errorf("unknown window: want 404, got %d", rec.Code)
	}
}

func TestSyncPushError(t *testing.T) {
	srv, sy := syncFixture(t)
	sy.EXPECT().Push(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, errors.New("git push: rejected"))
	rec := do(t, srv, http.MethodPost, "/api/sessions/@7/sync", "")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "rejected") {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// A pull takes only a session the listing has for this checkout.
func TestSyncPull(t *testing.T) {
	srv, sy := syncFixture(t)
	sy.EXPECT().Sessions(false).Return([]moSync.SessionMeta{
		meta("other-2", "unky-mo@feat/login", "gcp", syncPushedAt),
		meta("x-3", "unky-mo", "gcp", syncPushedAt),
	}, nil).AnyTimes()
	sy.EXPECT().Pull("unky-mo@feat/login", "other-2", syncWindow.Path).Return(nil)
	if rec := do(t, srv, http.MethodPost, "/api/sessions/@7/sync/pull", `{"sessionId":"other-2"}`); rec.Code != http.StatusOK {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
	for _, body := range []string{`{"sessionId":"x-3"}`, `{"sessionId":"nope"}`, `{}`} {
		if rec := do(t, srv, http.MethodPost, "/api/sessions/@7/sync/pull", body); rec.Code != http.StatusNotFound {
			t.Errorf("%s: want 404, got %d", body, rec.Code)
		}
	}
}

// The local copy changed after the push: refused, never forced.
func TestSyncPullLocalNewer(t *testing.T) {
	srv, sy := syncFixture(t)
	sy.EXPECT().Sessions(false).Return([]moSync.SessionMeta{meta("other-2", "unky-mo@feat/login", "gcp", syncPushedAt)}, nil)
	sy.EXPECT().Pull(gomock.Any(), gomock.Any(), gomock.Any()).Return(fmt.Errorf("x: %w", moSync.ErrLocalNewer))
	if rec := do(t, srv, http.MethodPost, "/api/sessions/@7/sync/pull", `{"sessionId":"other-2"}`); rec.Code != http.StatusConflict {
		t.Errorf("want 409, got %d %s", rec.Code, rec.Body)
	}
}

// One sync at a time: the repo is one git checkout.
func TestSyncOneAtATime(t *testing.T) {
	srv, sy := syncFixture(t)
	release := make(chan struct{})
	started := make(chan struct{})
	sy.EXPECT().Push(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_, _, _ string) ([]moSync.SessionMeta, error) {
		close(started)
		<-release
		return nil, nil
	})
	done := make(chan int)
	go func() { done <- do(t, srv, http.MethodPost, "/api/sessions/@7/sync", "").Code }()
	<-started
	if rec := do(t, srv, http.MethodPost, "/api/sessions/@7/sync", ""); rec.Code != http.StatusConflict {
		t.Errorf("second push while one runs: want 409, got %d", rec.Code)
	}
	close(release)
	if code := <-done; code != http.StatusOK {
		t.Errorf("first push: %d", code)
	}
}

// The window's own live session is never pulled over: Claude is writing
// to that transcript. (No Pull call.)
func TestSyncPullRefusesTheLiveSession(t *testing.T) {
	srv, sy := syncFixture(t)
	sy.EXPECT().Sessions(false).Return([]moSync.SessionMeta{meta("aaaaaaaa-1111-0000-0000-000000000001", "unky-mo@feat/login", "gcp", syncPushedAt)}, nil).AnyTimes()
	if rec := do(t, srv, http.MethodPost, "/api/sessions/@7/sync/pull", `{"sessionId":"aaaaaaaa-1111-0000-0000-000000000001"}`); rec.Code != http.StatusConflict {
		t.Errorf("want 409, got %d %s", rec.Code, rec.Body)
	}
}

// ── GET /api/sync: every synced session, and where it stands here ──────

type syncAllBody struct {
	Configured bool `json:"configured"`
	Entries    []struct {
		Name      string `json:"name"`
		Project   string `json:"project"`
		Branch    string `json:"branch"`
		SessionID string `json:"sessionId"`
		State     string `json:"state"`
		Here      bool   `json:"here"`
		WindowID  string `json:"windowId"`
	} `json:"entries"`
	CheckedAt string `json:"checkedAt"`
}

// syncAllFixture: project unky-mo at /ws/unky-mo (main checkout on main,
// a worktree for feat/login, a branch feat/old with no checkout), and
// window @7 running aaaaaaaa-1111-0000-0000-000000000001 in the worktree.
func syncAllFixture(t *testing.T) (*Server, *mock_web.MockSyncer) {
	t.Helper()
	ctrl := gomock.NewController(t)
	st := mock_web.NewMockStateReader(ctrl)
	st.EXPECT().Read().Return(&state.StateFile{Projects: []state.ProjectState{syncWindow, syncNoSess}}, nil).AnyTimes()
	pl := mock_web.NewMockProjectLister(ctrl)
	pl.EXPECT().LoadProjects().Return([]project.Project{{Name: "unky-mo", Path: "/ws/unky-mo"}}, nil).AnyTimes()
	wt := mock_web.NewMockWorktreeReader(ctrl)
	wt.EXPECT().ListBranches("/ws/unky-mo").Return([]project.Branch{
		{Name: "main", IsMain: true},
		{Name: "feat/login", WorktreePath: syncWindow.Path},
		{Name: "feat/old"},
	}, nil).AnyTimes()
	sy := mock_web.NewMockSyncer(ctrl)
	sy.EXPECT().Configured().Return(true).AnyTimes()
	sy.EXPECT().Hostname().Return("laptop").AnyTimes()
	return NewServer(Deps{State: st, Projects: pl, Worktrees: wt, Sync: sy}, 0, "test"), sy
}

func readSyncAll(t *testing.T, srv *Server, path string) syncAllBody {
	t.Helper()
	rec := do(t, srv, http.MethodGet, path, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	var b syncAllBody
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSyncAllMapsCheckouts(t *testing.T) {
	srv, sy := syncAllFixture(t)
	sy.EXPECT().Sessions(false).Return([]moSync.SessionMeta{
		meta("main-1", "unky-mo", "laptop", syncPushedAt),                                            // the main checkout
		meta("aaaaaaaa-1111-0000-0000-000000000001", "unky-mo@feat/login", "laptop", syncPushedAt),   // the worktree, live in @7
		meta("old-1", "unky-mo@feat/old", "gcp", syncPushedAt),                                       // a branch with no checkout here
		meta("ffffffff-0000-0000-0000-000000000006", "elsewhere-proj@x", "gcp", syncPushedAt.Add(1)), // a project not on this machine
	}, nil)
	sy.EXPECT().Transcript("/ws/unky-mo", "main-1").Return(syncPushedAt.Add(-time.Hour), true)
	sy.EXPECT().Transcript(syncWindow.Path, "aaaaaaaa-1111-0000-0000-000000000001").Return(syncPushedAt.Add(time.Hour), true)
	b := readSyncAll(t, srv, "/api/sync")
	got := map[string]string{}
	for _, e := range b.Entries {
		got[e.SessionID] = fmt.Sprintf("%s here=%v win=%s %s|%s", e.State, e.Here, e.WindowID, e.Project, e.Branch)
	}
	want := map[string]string{
		"main-1":                               "current here=true win= unky-mo|",
		"aaaaaaaa-1111-0000-0000-000000000001": "ahead here=true win=@7 unky-mo|feat/login",
		"old-1":                                "elsewhere here=false win= unky-mo|feat/old",
		"ffffffff-0000-0000-0000-000000000006": "elsewhere here=false win= elsewhere-proj|x",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("entries:\n got %v\nwant %v", got, want)
	}
	if b.Entries[0].SessionID != "ffffffff-0000-0000-0000-000000000006" {
		t.Errorf("newest push first: %s", b.Entries[0].SessionID)
	}
}

// A checkout here without the transcript: behind (pull it).
func TestSyncAllMissingHereIsBehind(t *testing.T) {
	srv, sy := syncAllFixture(t)
	sy.EXPECT().Sessions(false).Return([]moSync.SessionMeta{meta("main-2", "unky-mo", "gcp", syncPushedAt)}, nil)
	sy.EXPECT().Transcript("/ws/unky-mo", "main-2").Return(time.Time{}, false)
	b := readSyncAll(t, srv, "/api/sync")
	if len(b.Entries) != 1 || b.Entries[0].State != "behind" || !b.Entries[0].Here {
		t.Errorf("got %+v", b.Entries)
	}
}

// One fetch a minute, whichever endpoint asks.
func TestSyncAllSharesTheFetchLimit(t *testing.T) {
	srv, sy := syncAllFixture(t)
	sy.EXPECT().Transcript(gomock.Any(), gomock.Any()).Return(time.Time{}, false).AnyTimes()
	gomock.InOrder(
		sy.EXPECT().Sessions(true).Return(nil, nil),
		sy.EXPECT().Sessions(false).Return(nil, nil),
	)
	if b := readSyncAll(t, srv, "/api/sync?fetch=1"); b.CheckedAt == "" {
		t.Error("no checkedAt after a fetch")
	}
	readSync(t, srv, "/api/sessions/@7/sync?fetch=1")
}

func TestSyncAllNotConfigured(t *testing.T) {
	ctrl := gomock.NewController(t)
	sy := mock_web.NewMockSyncer(ctrl)
	sy.EXPECT().Configured().Return(false).AnyTimes()
	srv := NewServer(Deps{Sync: sy}, 0, "test")
	if b := readSyncAll(t, srv, "/api/sync"); b.Configured || len(b.Entries) != 0 {
		t.Errorf("got %+v", b)
	}
}
