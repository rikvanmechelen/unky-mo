package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	gosync "sync"
	"time"

	moSync "github.com/rvanmech/unky-mo/internal/sync"
	"github.com/rvanmech/unky-mo/internal/tmux"
)

// Session sync in the chat view (docs/plans/web-sync.md): the Sync section
// at the bottom of the Files panel and the mark on its rail tab. Everything
// is about the window's checkout: its sync name comes from the state row's
// window name (tmux.SyncName, as the sidebar's), its path from the row.

// syncFetchEvery: ?fetch=1 pulls the sync repo (a network call) at most
// this often; in between, what's here is read.
const syncFetchEvery = time.Minute

// syncSlack: modification times within this of a push count as that push
// (sync.localNewer's slack; a pull stamps the file with the push time).
const syncSlack = time.Second

// syncState runs one push, pull or fetch at a time (the sync repo is one
// git checkout) and remembers when the remote was last checked.
type syncState struct {
	busy      gosync.Mutex
	mu        gosync.Mutex
	fetchedAt time.Time
	filledAt  map[string]time.Time // project -> last /api/sync/fill
	origins   map[string]bool      // addresses browsers reached this machine at
	written   string               // the machine record last written ("" none)
}

type syncSessionView struct {
	SessionID string    `json:"sessionId"`
	Title     string    `json:"title"`
	Host      string    `json:"host"`
	PushedAt  time.Time `json:"pushedAt"`
	// State: "current" (the pushed copy is what's here), "ahead" (changed
	// here since the push), "behind" (another machine pushed a newer copy,
	// or it isn't here yet).
	State string `json:"state"`
	Live  bool   `json:"live"` // the window's own session
}

type syncLiveView struct {
	SessionID string     `json:"sessionId"`
	State     string     `json:"state"` // a syncSessionView state, or "unsynced"
	Host      string     `json:"host,omitempty"`
	PushedAt  *time.Time `json:"pushedAt,omitempty"`
}

type syncView struct {
	Configured bool              `json:"configured"`
	Machine    string            `json:"machine,omitempty"` // this machine's id ("Continue on…" leaves it out)
	Name       string            `json:"name"`
	Live       *syncLiveView     `json:"live"`
	Sessions   []syncSessionView `json:"sessions"`
	CheckedAt  string            `json:"checkedAt"`
	FetchError string            `json:"fetchError,omitempty"`
}

// syncEntryState compares a synced session with the copy here.
func syncEntryState(m moSync.SessionMeta, local time.Time, here bool, host string) string {
	switch {
	case !here:
		return "behind"
	case local.After(m.PushedAt.Add(syncSlack)):
		return "ahead"
	case m.Hostname != host && local.Before(m.PushedAt.Add(-syncSlack)):
		// Another machine pushed after the last change here.
		return "behind"
	}
	return "current"
}

func (s *Server) handleSyncStatus(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	row, ok := s.windowRow(r.PathValue("windowID"))
	if !ok || row.Path == "" {
		writeError(w, http.StatusNotFound, fmt.Errorf("no window %s", r.PathValue("windowID")))
		return
	}
	view := syncView{Name: tmux.SyncName(row.WindowName), Machine: s.machineID(), Sessions: []syncSessionView{}}
	if !s.deps.Sync.Configured() {
		writeJSON(w, view)
		return
	}
	view.Configured = true

	metas, fetchErr, err := s.syncSessions(r.URL.Query().Get("fetch") == "1")
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	view.FetchError, view.CheckedAt = fetchErr, s.syncCheckedAt()

	host := s.deps.Sync.Hostname()
	for _, m := range metas {
		if m.ProjectName != view.Name {
			continue
		}
		local, here := s.deps.Sync.Transcript(row.Path, m.SessionID)
		view.Sessions = append(view.Sessions, syncSessionView{
			SessionID: m.SessionID, Title: m.Title, Host: m.Hostname, PushedAt: m.PushedAt,
			State: syncEntryState(m, local, here, host), Live: m.SessionID == row.SessionID && row.SessionID != "",
		})
	}
	sort.SliceStable(view.Sessions, func(i, j int) bool { return view.Sessions[i].PushedAt.After(view.Sessions[j].PushedAt) })
	if row.SessionID != "" {
		view.Live = &syncLiveView{SessionID: row.SessionID, State: "unsynced"}
		for _, v := range view.Sessions {
			if v.Live {
				at := v.PushedAt
				view.Live = &syncLiveView{SessionID: v.SessionID, State: v.State, Host: v.Host, PushedAt: &at}
			}
		}
	}
	writeJSON(w, view)
}

// syncSessions lists the sync repo's sessions. wantFetch pulls the repo
// first, at most once a minute whichever endpoint asks, and not while a
// push or pull runs; a failed fetch still answers with what's here, its
// error in fetchErr.
func (s *Server) syncSessions(wantFetch bool) (metas []moSync.SessionMeta, fetchErr string, err error) {
	return s.listSync(wantFetch, false)
}

// listSync is syncSessions; force skips the once-a-minute limit (the
// /continue preview: a hand-off was just pushed).
func (s *Server) listSync(wantFetch, force bool) (metas []moSync.SessionMeta, fetchErr string, err error) {
	fetch := false
	if wantFetch {
		s.sync.mu.Lock()
		if (force || time.Since(s.sync.fetchedAt) >= syncFetchEvery) && s.sync.busy.TryLock() {
			fetch = true
			s.sync.fetchedAt = time.Now()
		}
		s.sync.mu.Unlock()
	}
	metas, err = s.deps.Sync.Sessions(fetch)
	if fetch {
		s.sync.busy.Unlock()
		if err != nil {
			fetchErr = err.Error()
			metas, err = s.deps.Sync.Sessions(false)
		}
	}
	return metas, fetchErr, err
}

// syncCheckedAt: when the remote was last fetched, "" if never.
func (s *Server) syncCheckedAt() string {
	s.sync.mu.Lock()
	defer s.sync.mu.Unlock()
	if s.sync.fetchedAt.IsZero() {
		return ""
	}
	return s.sync.fetchedAt.UTC().Format(time.RFC3339)
}

type syncEntryView struct {
	Name      string    `json:"name"`
	Project   string    `json:"project"`
	Branch    string    `json:"branch"`
	SessionID string    `json:"sessionId"`
	Title     string    `json:"title"`
	Host      string    `json:"host"`
	PushedAt  time.Time `json:"pushedAt"`
	// State: as syncSessionView's, or "elsewhere": its checkout doesn't
	// exist on this machine.
	State    string `json:"state"`
	Here     bool   `json:"here"`               // its checkout exists here
	WindowID string `json:"windowId,omitempty"` // live in this window here
	// Machine pushed it (an id, when the pusher knew its own); HandoffTo
	// was asked to continue it ("Continue on…"), at HandoffAt.
	Machine   string    `json:"machine,omitempty"`
	HandoffTo string    `json:"handoffTo,omitempty"`
	HandoffAt time.Time `json:"handoffAt,omitzero"`
	path      string    // the checkout here
	missing   bool      // the checkout is here, the transcript isn't
}

// syncCheckouts maps sync names to checkouts here, the TUI's rule
// (autoSyncPull): "project" is the project's path, "project@branch" the
// checkout of that branch. Only the projects named are looked at.
func (s *Server) syncCheckouts(metas []moSync.SessionMeta) map[string]string {
	out := map[string]string{}
	if s.deps.Projects == nil {
		return out
	}
	projects, err := s.deps.Projects.LoadProjects()
	if err != nil {
		return out
	}
	wanted := map[string]bool{}
	for _, m := range metas {
		p, _, _ := strings.Cut(m.ProjectName, "@")
		wanted[p] = true
	}
	for _, p := range projects {
		if !wanted[p.Name] {
			continue
		}
		out[p.Name] = p.Path
		if s.deps.Worktrees == nil {
			continue
		}
		branches, err := s.deps.Worktrees.ListBranches(p.Path)
		if err != nil {
			continue
		}
		for _, b := range branches {
			if path := checkoutPath(p.Path, b); path != "" {
				out[p.Name+"@"+b.Name] = path
			}
		}
	}
	return out
}

// syncEntries is every synced session and where it stands here, newest
// push first.
func (s *Server) syncEntries(metas []moSync.SessionMeta) []syncEntryView {
	checkouts := s.syncCheckouts(metas)
	live := map[string]string{} // session id -> window id
	if s.deps.State != nil {
		if st, err := s.deps.State.Read(); err == nil && st != nil {
			for _, p := range st.Projects {
				if p.SessionID != "" && p.WindowID != "" {
					live[p.SessionID] = p.WindowID
				}
			}
		}
	}
	host := s.deps.Sync.Hostname()
	out := []syncEntryView{}
	for _, m := range metas {
		project, branch, _ := strings.Cut(m.ProjectName, "@")
		e := syncEntryView{
			Name: m.ProjectName, Project: project, Branch: branch, SessionID: m.SessionID,
			Title: m.Title, Host: m.Hostname, PushedAt: m.PushedAt, WindowID: live[m.SessionID],
			Machine: m.Machine, HandoffTo: m.HandoffTo, HandoffAt: m.HandoffAt,
		}
		if path, ok := checkouts[m.ProjectName]; ok {
			local, here := s.deps.Sync.Transcript(path, m.SessionID)
			e.State, e.Here, e.path, e.missing = syncEntryState(m, local, here, host), true, path, !here
		} else {
			e.State = "elsewhere"
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].PushedAt.After(out[j].PushedAt) })
	return out
}

// handleSyncAll is GET /api/sync: every synced session and where it stands
// on this machine (the dashboard's column, the project page, the overview).
func (s *Server) handleSyncAll(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	view := struct {
		Configured bool            `json:"configured"`
		Machine    string          `json:"machine,omitempty"` // this machine's id: hand-offs to it
		Entries    []syncEntryView `json:"entries"`
		CheckedAt  string          `json:"checkedAt"`
		FetchError string          `json:"fetchError,omitempty"`
	}{Entries: []syncEntryView{}}
	if !s.deps.Sync.Configured() {
		writeJSON(w, view)
		return
	}
	view.Configured, view.Machine = true, s.machineID()
	metas, fetchErr, err := s.syncSessions(r.URL.Query().Get("fetch") == "1")
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	view.Entries, view.FetchError, view.CheckedAt = s.syncEntries(metas), fetchErr, s.syncCheckedAt()
	writeJSON(w, view)
}

// handleSyncPush pushes the window's live session (the sidebar's `s`).
func (s *Server) handleSyncPush(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	row, ok := s.windowRow(r.PathValue("windowID"))
	if !ok || row.Path == "" {
		writeError(w, http.StatusNotFound, fmt.Errorf("no window %s", r.PathValue("windowID")))
		return
	}
	if !s.deps.Sync.Configured() {
		writeError(w, http.StatusConflict, fmt.Errorf("sync isn't set up on this machine: run mo sync init <repo>"))
		return
	}
	if row.SessionID == "" {
		writeError(w, http.StatusConflict, fmt.Errorf("no session in this window to sync"))
		return
	}
	if !s.sync.busy.TryLock() {
		writeError(w, http.StatusConflict, fmt.Errorf("a sync is running; try again in a moment"))
		return
	}
	defer s.sync.busy.Unlock()
	pruned, err := s.deps.Sync.Push(tmux.SyncName(row.WindowName), row.Path, row.SessionID)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	// What the push pruned (automatic, sync.PushWith): the page says so.
	writeJSON(w, map[string]int{"pruned": len(pruned)})
}

// handleSyncPull pulls one of the checkout's synced sessions here: only
// one the listing has under the window's sync name.
func (s *Server) handleSyncPull(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSmallBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	row, ok := s.windowRow(r.PathValue("windowID"))
	if !ok || row.Path == "" {
		writeError(w, http.StatusNotFound, fmt.Errorf("no window %s", r.PathValue("windowID")))
		return
	}
	if !s.deps.Sync.Configured() {
		writeError(w, http.StatusConflict, fmt.Errorf("sync isn't set up on this machine"))
		return
	}
	name := tmux.SyncName(row.WindowName)
	metas, err := s.deps.Sync.Sessions(false)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	found := false
	for _, m := range metas {
		if m.ProjectName == name && m.SessionID == req.SessionID && req.SessionID != "" {
			found = true
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, fmt.Errorf("no synced session %q for %s", req.SessionID, name))
		return
	}
	if req.SessionID == row.SessionID {
		writeError(w, http.StatusConflict, fmt.Errorf("this session is running here: stop it before pulling another machine's copy over it"))
		return
	}
	if !s.sync.busy.TryLock() {
		writeError(w, http.StatusConflict, fmt.Errorf("a sync is running; try again in a moment"))
		return
	}
	defer s.sync.busy.Unlock()
	if err := s.deps.Sync.Pull(name, req.SessionID, row.Path); err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, moSync.ErrLocalNewer) {
			code = http.StatusConflict
		}
		writeError(w, code, err)
		return
	}
	writeJSON(w, map[string]string{})
}

// machineID is this machine's id (the launcher's), "" when unknown.
func (s *Server) machineID() string {
	if s.deps.Hub == nil {
		return ""
	}
	return s.deps.Hub.Machine
}
