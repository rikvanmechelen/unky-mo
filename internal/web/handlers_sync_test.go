package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rvanmech/unky-mo/internal/state"
	moSync "github.com/rvanmech/unky-mo/internal/sync"
	mock_web "github.com/rvanmech/unky-mo/internal/web/mocks"
	"go.uber.org/mock/gomock"
)

// Window @7 runs session "live-1" in the worktree unky-mo@feat/login; its
// sync name is "unky-mo@feat/login" (from the window name, like the
// sidebar's). Window @8 has no session.
var (
	syncWindow   = state.ProjectState{Name: "unky-mo", Parent: "unky-mo", WindowName: "unky-mo@feat/login [Fix login]", WindowID: "@7", SessionID: "live-1", Path: "/ws/unky-mo.worktrees/feat-login", Status: "idle"}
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
		{"current", []moSync.SessionMeta{meta("live-1", name, "laptop", syncPushedAt)},
			map[string]time.Time{"live-1": syncPushedAt.Add(-time.Minute)}, "current", map[string]string{"live-1": "current"}},
		{"ahead", []moSync.SessionMeta{meta("live-1", name, "laptop", syncPushedAt)},
			map[string]time.Time{"live-1": syncPushedAt.Add(time.Hour)}, "ahead", map[string]string{"live-1": "ahead"}},
		{"behind: pushed elsewhere after the local copy", []moSync.SessionMeta{meta("live-1", name, "gcp", syncPushedAt)},
			map[string]time.Time{"live-1": syncPushedAt.Add(-time.Hour)}, "behind", map[string]string{"live-1": "behind"}},
		{"pulled: stamped with the push", []moSync.SessionMeta{meta("live-1", name, "gcp", syncPushedAt)},
			map[string]time.Time{"live-1": syncPushedAt}, "current", map[string]string{"live-1": "current"}},
		{"unsynced live, another one waiting", []moSync.SessionMeta{meta("other-2", name, "gcp", syncPushedAt), meta("x-3", "unky-mo", "gcp", syncPushedAt)},
			map[string]time.Time{"live-1": syncPushedAt}, "unsynced", map[string]string{"other-2": "behind"}},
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
			if b.Live == nil || b.Live.SessionID != "live-1" || b.Live.State != c.live {
				t.Errorf("live = %+v, want state %s", b.Live, c.live)
			}
			got := map[string]string{}
			for _, s := range b.Sessions {
				got[s.SessionID] = s.State
				if s.Live != (s.SessionID == "live-1") {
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
	sy.EXPECT().Push("unky-mo@feat/login", syncWindow.Path, "live-1").Return(nil)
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
	sy.EXPECT().Push(gomock.Any(), gomock.Any(), gomock.Any()).Return(errors.New("git push: rejected"))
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
	sy.EXPECT().Push(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_, _, _ string) error {
		close(started)
		<-release
		return nil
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
	sy.EXPECT().Sessions(false).Return([]moSync.SessionMeta{meta("live-1", "unky-mo@feat/login", "gcp", syncPushedAt)}, nil).AnyTimes()
	if rec := do(t, srv, http.MethodPost, "/api/sessions/@7/sync/pull", `{"sessionId":"live-1"}`); rec.Code != http.StatusConflict {
		t.Errorf("want 409, got %d %s", rec.Code, rec.Body)
	}
}
