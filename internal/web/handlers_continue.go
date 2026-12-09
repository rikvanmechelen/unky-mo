package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	moSync "github.com/rvanmech/unky-mo/internal/sync"
	"github.com/rvanmech/unky-mo/internal/tmux"
)

// Continue a session on another machine (docs/plans/web-sync.md step 4).
// Leaving: the session is pushed with a hand-off naming the target machine
// (handleContinueOn), then the browser goes there through the launcher.
// Arriving: /continue shows what will happen (handleContinuePreview), and
// "Continue here" finds or makes the checkout, pulls, clears the hand-off
// and resumes (handleContinueHere). The hand-off lives in the synced
// session, so the target's dashboard offers it even when the browser never
// got there.

// handleContinueOn pushes the window's live session with a hand-off to the
// machine named, and answers the page to open there.
func (s *Server) handleContinueOn(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Machine string `json:"machine"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSmallBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	if !isHexID(req.Machine) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("not a machine id"))
		return
	}
	if req.Machine == s.machineID() {
		writeError(w, http.StatusBadRequest, fmt.Errorf("that's this machine"))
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
		writeError(w, http.StatusConflict, fmt.Errorf("no session in this window to continue elsewhere"))
		return
	}
	if !s.sync.busy.TryLock() {
		writeError(w, http.StatusConflict, fmt.Errorf("a sync is running; try again in a moment"))
		return
	}
	defer s.sync.busy.Unlock()
	name := tmux.SyncName(row.WindowName)
	pruned, err := s.deps.Sync.Handoff(name, row.Path, row.SessionID, req.Machine)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]any{"next": continuePath(name, row.SessionID), "pruned": len(pruned)})
}

// continuePath is the /continue page for a synced session.
func continuePath(name, sessionID string) string {
	return "/continue?" + url.Values{"name": {name}, "session": {sessionID}}.Encode()
}

// syncEntry finds one synced session in a listing, with where it stands
// here (syncEntries).
func (s *Server) syncEntry(metas []moSync.SessionMeta, name, sessionID string) (syncEntryView, bool) {
	if name == "" || sessionID == "" {
		return syncEntryView{}, false
	}
	for _, e := range s.syncEntries(metas) {
		if e.Name == name && e.SessionID == sessionID {
			return e, true
		}
	}
	return syncEntryView{}, false
}

// projectPath is the path of a project configured on this machine.
func (s *Server) projectPath(name string) (string, bool) {
	if s.deps.Projects == nil {
		return "", false
	}
	projects, err := s.deps.Projects.LoadProjects()
	if err != nil {
		return "", false
	}
	for _, p := range projects {
		if p.Name == name {
			return p.Path, true
		}
	}
	return "", false
}

// handleContinuePreview is GET /api/sync/continue?name=&session=: what
// "Continue here" would do, for the /continue page. It always looks in the
// sync repo first (unless a push or pull is running).
func (s *Server) handleContinuePreview(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	type preview struct {
		Configured  bool          `json:"configured"`
		Entry       syncEntryView `json:"entry"`
		Project     bool          `json:"project"`     // the project exists here
		Checkout    string        `json:"checkout"`    // its checkout here, "" when none
		NewWorktree bool          `json:"newWorktree"` // continuing makes a worktree
		FetchError  string        `json:"fetchError,omitempty"`
	}
	if !s.deps.Sync.Configured() {
		writeJSON(w, preview{})
		return
	}
	metas, fetchErr, err := s.listSync(true, true)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	q := r.URL.Query()
	e, ok := s.syncEntry(metas, q.Get("name"), q.Get("session"))
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Errorf("no synced session %q for %q", q.Get("session"), q.Get("name")))
		return
	}
	_, known := s.projectPath(e.Project)
	writeJSON(w, preview{
		Configured: true, Entry: e, Project: known, Checkout: e.path,
		NewWorktree: known && !e.Here && e.Branch != "", FetchError: fetchErr,
	})
}

// handleContinueHere is POST /api/sync/continue {name, sessionId, mode,
// agent}: continue a synced session on this machine. The session must be
// in the listing and its project here; the checkout is found, or a
// worktree made from the remote; the session is pulled unless the copy
// here is as new or newer; a hand-off to this machine is cleared; then it
// resumes through the usual launch (its busy-window 409 and choices). A
// failure after the worktree exists leaves it.
func (s *Server) handleContinueHere(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Name      string `json:"name"`
		SessionID string `json:"sessionId"`
		Mode      string `json:"mode"`
		Agent     string `json:"agent"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSmallBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	// The launch checks the id too, but only after the worktree, the pull
	// and the hand-off: refuse first, so a refusal changes nothing.
	if !sessionIDPattern.MatchString(req.SessionID) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid session id"))
		return
	}
	if !s.deps.Sync.Configured() {
		writeError(w, http.StatusConflict, fmt.Errorf("sync isn't set up on this machine"))
		return
	}
	metas, _, err := s.syncSessions(false)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	e, ok := s.syncEntry(metas, req.Name, req.SessionID)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Errorf("no synced session %q for %q", req.SessionID, req.Name))
		return
	}
	projPath, known := s.projectPath(e.Project)
	if !known {
		writeError(w, http.StatusNotFound, fmt.Errorf("%s isn't a project on this machine", e.Project))
		return
	}
	if e.WindowID != "" {
		// Already running here: just its window.
		s.respondWindow(w, e.WindowID, false)
		return
	}

	checkout, branch := e.path, e.Branch
	if !e.Here {
		if branch == "" {
			writeError(w, http.StatusNotFound, fmt.Errorf("no checkout of %s here", e.Project))
			return
		}
		wtPath, _, err := s.deps.Sessions.WorktreeFromRemote(projPath, branch)
		if err != nil {
			writeError(w, http.StatusBadGateway, fmt.Errorf("couldn't make a worktree for %s: %w", branch, err))
			return
		}
		checkout = wtPath
	}
	if branch == "" {
		// The main checkout: launch names it by its branch.
		if b, ok := s.mainBranch(projPath); ok {
			branch = b
		}
	}

	// Pull unless the copy here is as new (current) or newer (ahead).
	if !e.Here || e.State == "behind" {
		if !s.sync.busy.TryLock() {
			writeError(w, http.StatusConflict, fmt.Errorf("a sync is running; try again in a moment"))
			return
		}
		err := s.deps.Sync.Pull(e.Name, e.SessionID, checkout)
		s.sync.busy.Unlock()
		if err != nil {
			code := http.StatusBadGateway
			if errors.Is(err, moSync.ErrLocalNewer) {
				code = http.StatusConflict
			}
			writeError(w, code, err)
			return
		}
	}
	if e.HandoffTo != "" && e.HandoffTo == s.machineID() {
		if s.sync.busy.TryLock() {
			_ = s.deps.Sync.ClearHandoff(e.Name, e.SessionID) // best effort: a stale banner is harmless
			s.sync.busy.Unlock()
		}
	}
	s.launch(w, e.Project, projPath, launchRequest{Branch: branch, ResumeID: e.SessionID, Mode: req.Mode, Agent: req.Agent, CheckoutOnly: true})
}

// mainBranch is the branch checked out in a project's main checkout.
func (s *Server) mainBranch(projPath string) (string, bool) {
	if s.deps.Worktrees == nil {
		return "", false
	}
	branches, err := s.deps.Worktrees.ListBranches(projPath)
	if err != nil {
		return "", false
	}
	for _, b := range branches {
		if b.IsMain {
			return b.Name, true
		}
	}
	return "", false
}

// handleSyncPullAny is POST /api/sync/pull {name, sessionId}: pull one listed
// session into its checkout here (the project page's Pull). Never a
// session with no checkout here (continue it instead: that makes one),
// never one running here, never over a newer copy (409).
func (s *Server) handleSyncPullAny(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Name      string `json:"name"`
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSmallBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	if !sessionIDPattern.MatchString(req.SessionID) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid session id"))
		return
	}
	if !s.deps.Sync.Configured() {
		writeError(w, http.StatusConflict, fmt.Errorf("sync isn't set up on this machine"))
		return
	}
	metas, _, err := s.syncSessions(false)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	e, ok := s.syncEntry(metas, req.Name, req.SessionID)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Errorf("no synced session %q for %q", req.SessionID, req.Name))
		return
	}
	switch {
	case !e.Here:
		writeError(w, http.StatusConflict, fmt.Errorf("no checkout of %s here: continue it to make one", e.Name))
		return
	case e.WindowID != "":
		writeError(w, http.StatusConflict, fmt.Errorf("this session is running here: stop it before pulling another machine's copy over it"))
		return
	}
	if !s.sync.busy.TryLock() {
		writeError(w, http.StatusConflict, fmt.Errorf("a sync is running; try again in a moment"))
		return
	}
	defer s.sync.busy.Unlock()
	if err := s.deps.Sync.Pull(e.Name, e.SessionID, e.path); err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, moSync.ErrLocalNewer) {
			code = http.StatusConflict
		}
		writeError(w, code, err)
		return
	}
	writeJSON(w, map[string]string{})
}

// syncFillEvery: a project's missing sessions are pulled at most this often.
const syncFillEvery = time.Minute

// handleSyncFill is POST /api/sync/fill {project}: when the project page
// opens, pull the project's synced sessions that have a checkout here but
// no copy at all (the TUI's autoSyncPull). Never over a copy, old or new;
// once a minute per project; nothing while another sync runs.
func (s *Server) handleSyncFill(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Project string `json:"project"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSmallBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	if !s.deps.Sync.Configured() {
		writeJSON(w, map[string]int{"pulled": 0})
		return
	}
	s.sync.mu.Lock()
	if s.sync.filledAt == nil {
		s.sync.filledAt = map[string]time.Time{}
	}
	recent := time.Since(s.sync.filledAt[req.Project]) < syncFillEvery
	if !recent {
		s.sync.filledAt[req.Project] = time.Now()
	}
	s.sync.mu.Unlock()
	if recent || !s.sync.busy.TryLock() {
		writeJSON(w, map[string]int{"pulled": 0})
		return
	}
	defer s.sync.busy.Unlock()
	metas, err := s.deps.Sync.Sessions(false)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	pulled := 0
	for _, e := range s.syncEntries(metas) {
		// sync's pull checks the id as a file name; resuming it (the launch)
		// checks it as a Claude session id.
		if e.Project != req.Project || !e.missing || e.WindowID != "" {
			continue
		}
		if s.deps.Sync.Pull(e.Name, e.SessionID, e.path) == nil {
			pulled++
		}
	}
	writeJSON(w, map[string]int{"pulled": pulled})
}

// handleSyncRemove is POST /api/sync/remove {name, sessionId, confirm}:
// take a listed session out of the sync repo, for every machine; the copy
// here stays. Unconfirmed, it answers 409 with the one choice, like the
// web's other destructive actions.
func (s *Server) handleSyncRemove(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Name      string `json:"name"`
		SessionID string `json:"sessionId"`
		Confirm   bool   `json:"confirm"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSmallBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	if !s.deps.Sync.Configured() {
		writeError(w, http.StatusConflict, fmt.Errorf("sync isn't set up on this machine"))
		return
	}
	metas, _, err := s.syncSessions(false)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	e, ok := s.syncEntry(metas, req.Name, req.SessionID)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Errorf("no synced session %q for %q", req.SessionID, req.Name))
		return
	}
	if !req.Confirm {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":   fmt.Sprintf("Remove %s from the sync repo? Every machine loses it there; the copy on this machine stays.", quotedTitle(e.Title)),
			"choices": []string{"remove"},
		})
		return
	}
	if !s.sync.busy.TryLock() {
		writeError(w, http.StatusConflict, fmt.Errorf("a sync is running; try again in a moment"))
		return
	}
	defer s.sync.busy.Unlock()
	if err := s.deps.Sync.Remove(e.Name, e.SessionID); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{})
}

// quotedTitle: a session's title in quotes, or "this session" when it has none.
func quotedTitle(title string) string {
	if title == "" {
		return "this session"
	}
	return fmt.Sprintf("%q", title)
}

// handleSyncHere is POST /api/sync/here {origin}: the address a page was
// loaded from (location.origin), which is how browsers reach this machine,
// a sign-in proxy's public URL included. This machine's record in the sync
// repo (its id, name and addresses) is written when it changed, so other
// machines can offer "Continue on" this one.
func (s *Server) handleSyncHere(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil || s.deps.Hub == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Origin string `json:"origin"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxSmallBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	origin := strings.ToLower(req.Origin)
	if !originRE.MatchString(origin) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("not an origin: %q", req.Origin))
		return
	}
	if !s.deps.Sync.Configured() {
		writeJSON(w, map[string]string{})
		return
	}
	s.sync.mu.Lock()
	if s.sync.origins == nil {
		s.sync.origins = map[string]bool{}
	}
	s.sync.origins[origin] = true
	addrs := []string{}
	if s.deps.Hub.Addrs != nil {
		addrs = append(addrs, s.deps.Hub.Addrs()...)
	}
	for o := range s.sync.origins {
		addrs = append(addrs, o)
	}
	s.sync.mu.Unlock()
	sort.Strings(addrs)
	addrs = slices.Compact(addrs)
	rec := moSync.MachineRecord{ID: s.deps.Hub.Machine, Name: s.deps.Hub.Name, Addrs: addrs}
	key := rec.Name + "\x00" + strings.Join(addrs, " ")
	s.sync.mu.Lock()
	same := s.sync.written == key
	s.sync.mu.Unlock()
	if same || !s.sync.busy.TryLock() {
		writeJSON(w, map[string]string{})
		return
	}
	defer s.sync.busy.Unlock()
	if err := s.deps.Sync.Register(rec); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	s.sync.mu.Lock()
	s.sync.written = key
	s.sync.mu.Unlock()
	writeJSON(w, map[string]string{})
}

// handleSyncMachines is GET /api/sync/machines: the other machines in the
// sync repo, most recently seen first.
func (s *Server) handleSyncMachines(w http.ResponseWriter, r *http.Request) {
	if s.deps.Sync == nil {
		http.NotFound(w, r)
		return
	}
	type machineView struct {
		ID     string    `json:"id"`
		Name   string    `json:"name"`
		Addrs  []string  `json:"addrs"`
		SeenAt time.Time `json:"seenAt"`
	}
	out := struct {
		Self     string        `json:"self"`
		Machines []machineView `json:"machines"`
	}{Self: s.machineID(), Machines: []machineView{}}
	if !s.deps.Sync.Configured() {
		writeJSON(w, out)
		return
	}
	recs, err := s.deps.Sync.Machines()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	for _, m := range recs {
		if m.ID == out.Self {
			continue
		}
		out.Machines = append(out.Machines, machineView{ID: m.ID, Name: m.Name, Addrs: m.Addrs, SeenAt: m.SeenAt})
	}
	sort.SliceStable(out.Machines, func(i, j int) bool { return out.Machines[i].SeenAt.After(out.Machines[j].SeenAt) })
	writeJSON(w, out)
}
