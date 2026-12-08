package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/rvanmech/unky-mo/internal/ops"
	"github.com/rvanmech/unky-mo/internal/state"
	"github.com/rvanmech/unky-mo/internal/tmux"
)

// terminalView is a drawer tab as the browser sees it. ID is the pane
// number without tmux's "%" (so it travels in URLs unescaped).
type terminalView struct {
	ID      string `json:"id"`
	Name    string `json:"name"` // e.g. "fish unky-mo"
	Cwd     string `json:"cwd"`
	Visible bool   `json:"visible"`
	TUI     bool   `json:"tui,omitempty"` // the main TUI's pane (home screen only)
}

// windowRow returns the state-file row of the tmux window windowID.
func (s *Server) windowRow(windowID string) (state.ProjectState, bool) {
	st, err := s.deps.State.Read()
	if err != nil {
		return state.ProjectState{}, false
	}
	for _, p := range st.Projects {
		if p.WindowID == windowID {
			return p, true
		}
	}
	return state.ProjectState{}, false
}

// ownedTerminal resolves {windowID} and {pane} from the request and checks
// that the pane is one of that window's terminals — the browser can never
// address Claude's pane, the sidebar, or another window's panes. Writes
// the error response and returns ok=false otherwise.
func (s *Server) ownedTerminal(w http.ResponseWriter, r *http.Request) (string, bool) {
	t, ok := s.ownedTerminalInfo(w, r)
	return t.ID, ok
}

func (s *Server) ownedTerminalInfo(w http.ResponseWriter, r *http.Request) (ops.Terminal, bool) {
	sc, ok := s.terminalScope(w, r)
	if !ok {
		return ops.Terminal{}, false
	}
	pane := r.PathValue("pane")
	terms, err := sc.list()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return ops.Terminal{}, false
	}
	for _, t := range terms {
		if t.ID == "%"+pane {
			return t, true
		}
	}
	writeError(w, http.StatusNotFound, fmt.Errorf("no terminal %s in %s", pane, sc.name))
	return ops.Terminal{}, false
}

// termScope is the set of terminals a request addresses: a window's drawer
// terminals (/api/sessions/{windowID}/terminals) or the home screen's,
// which belong to no window (/api/home/terminals).
type termScope struct {
	name string
	list func() ([]ops.Terminal, error)
	new  func() (string, error)
}

// terminalScope resolves the request's scope, writing a 404 for a window
// with no state row.
func (s *Server) terminalScope(w http.ResponseWriter, r *http.Request) (termScope, bool) {
	windowID := r.PathValue("windowID")
	if windowID == "" {
		return termScope{name: "home", list: s.deps.Terminals.ListHome, new: s.deps.Terminals.NewHome}, true
	}
	row, ok := s.windowRow(windowID)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Errorf("no window %s", windowID))
		return termScope{}, false
	}
	return termScope{
		name: "window " + windowID,
		list: func() ([]ops.Terminal, error) { return s.deps.Terminals.List(row) },
		new:  func() (string, error) { return s.deps.Terminals.New(row) },
	}, true
}

func (s *Server) handleTerminals(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.terminalScope(w, r)
	if !ok {
		return
	}
	terms, err := sc.list()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	out := make([]terminalView, 0, len(terms))
	for _, t := range terms {
		name := t.Command
		if base := filepath.Base(t.Cwd); t.TUI {
			name = "mo"
		} else if t.Cwd != "" && base != "/" {
			name += " " + base
		}
		out = append(out, terminalView{ID: strings.TrimPrefix(t.ID, "%"), Name: name, Cwd: t.Cwd, Visible: t.Visible, TUI: t.TUI})
	}
	writeJSON(w, out)
}

// handleNewTerminal opens a terminal for the window, parked in its
// mo-terms session, or a home terminal (see Terminals.New, NewHome).
func (s *Server) handleNewTerminal(w http.ResponseWriter, r *http.Request) {
	sc, ok := s.terminalScope(w, r)
	if !ok {
		return
	}
	s.launchMu.Lock()
	defer s.launchMu.Unlock()
	id, err := sc.new()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{"id": strings.TrimPrefix(id, "%")})
}

func (s *Server) handleTerminalOutput(w http.ResponseWriter, r *http.Request) {
	t, ok := s.ownedTerminalInfo(w, r)
	if !ok {
		return
	}
	pane, win := s.tuiPane(t)
	sc, err := s.deps.Terminals.Capture(pane)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	view := newScreenView(sc)
	view.TUI = win
	writeJSON(w, view)
}

// tuiPane is the pane a request for terminal t reaches. The mo tab (the
// TUI's own pane) mirrors what a terminal attached to mo's session shows:
// the TUI, or, once the TUI switched to a session's window, that window's
// Claude pane, so the session can be seen as Claude Code draws it when the
// chat view's parsing falls short. win describes mo's window in front; nil
// for any other terminal, or when it can't be read (then the TUI's pane).
func (s *Server) tuiPane(t ops.Terminal) (string, *ops.TUIWindow) {
	if !t.TUI {
		return t.ID, nil
	}
	win, err := s.deps.Terminals.TUIWindow()
	if err != nil {
		return t.ID, nil
	}
	if win.Away && win.Pane != "" {
		return win.Pane, &win
	}
	return t.ID, &win
}

// inputPane is the pane keys, a line or Ctrl-C go to. For the mo tab the
// browser names the window it was showing (?view=, the output's
// tui.active); when another window is in front now (the TUI switched, or
// someone at the attached terminal did), nothing is typed: 409.
func (s *Server) inputPane(w http.ResponseWriter, r *http.Request) (string, bool) {
	t, ok := s.ownedTerminalInfo(w, r)
	if !ok {
		return "", false
	}
	pane, win := s.tuiPane(t)
	if win != nil {
		view := r.URL.Query().Get("view")
		if view != win.Active && !(view == "" && !win.Away) {
			writeError(w, http.StatusConflict, fmt.Errorf("the mo tab shows another window now (%s): look again before typing", win.Name))
			return "", false
		}
	}
	return pane, true
}

// screenView is a terminal's capture as the browser sees it: Text carries
// tmux's SGR colour escapes, which terminal.js turns into styled spans.
type screenView struct {
	Text          string `json:"text"`
	CursorLine    int    `json:"cursorLine"`
	CursorCol     int    `json:"cursorCol"`
	CursorVisible bool   `json:"cursorVisible"`
	Cols          int    `json:"cols"` // the pane's width, for lines that wrapped
	// TUI: for the main TUI's pane, the window in front of mo's session.
	TUI *ops.TUIWindow `json:"tui,omitempty"`
}

func (s *Server) writeScreen(w http.ResponseWriter, pane string) {
	sc, err := s.deps.Terminals.Capture(pane)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, newScreenView(sc))
}

func newScreenView(sc tmux.Screen) screenView {
	return screenView{Text: sc.Text, CursorLine: sc.CursorLine, CursorCol: sc.CursorCol, CursorVisible: sc.CursorVisible, Cols: sc.Cols}
}

// liveKeyNames are the tmux key names a live terminal may send: what a
// shell's line editor uses (completion, history, word and line editing)
// plus enough to get around a full-screen program. Anything else is
// refused, since a name is handed to tmux as a key, not as text.
var liveKeyNames = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range strings.Fields(`Enter Tab BTab BSpace DC IC Escape Space
		Up Down Left Right Home End PPage NPage
		C-Up C-Down C-Left C-Right M-Up M-Down M-Left M-Right S-Up S-Down S-Left S-Right
		F1 F2 F3 F4 F5 F6 F7 F8 F9 F10 F11 F12 C-Space M-BSpace M-Enter`) {
		m[k] = true
	}
	for c := 'a'; c <= 'z'; c++ {
		m["C-"+string(c)] = true
		m["M-"+string(c)] = true
	}
	for _, c := range "0123456789.,<>/?_-" {
		m["M-"+string(c)] = true
	}
	return m
}()

const (
	maxLiveKeys    = 256
	maxLiveText    = 4 << 10
	maxLivePaste   = 64 << 10
	liveKeysSettle = 40 * time.Millisecond
)

// handleTerminalKeys is the live terminal's input: keystrokes go straight
// to the shell — so its own completion, suggestions and history search
// work — and the answer is the screen right after, so typing doesn't wait
// for the next output poll. Body: {"keys": [{"text": "ls"}, {"key": "Tab"}]}
// or {"paste": "…"}. Text may hold no control characters (those are keys);
// a paste may hold newlines and tabs and goes in as a bracketed paste.
func (s *Server) handleTerminalKeys(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Keys []struct {
			Text string `json:"text"`
			Key  string `json:"key"`
		} `json:"keys"`
		Paste string `json:"paste"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLivePaste*2)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	if len(req.Keys) > maxLiveKeys || len(req.Paste) > maxLivePaste {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("too much input at once"))
		return
	}
	keys := make([]tmux.Key, 0, len(req.Keys))
	total := 0
	for _, k := range req.Keys {
		switch {
		case k.Key != "" && k.Text == "":
			if !liveKeyNames[k.Key] {
				writeError(w, http.StatusBadRequest, fmt.Errorf("unsupported key %q", k.Key))
				return
			}
			keys = append(keys, tmux.Key{Name: k.Key})
		case k.Text != "" && k.Key == "":
			if stripControl(k.Text) != k.Text || strings.ContainsAny(k.Text, "\n\t") {
				writeError(w, http.StatusBadRequest, fmt.Errorf("control characters must be sent as keys"))
				return
			}
			total += len(k.Text)
			keys = append(keys, tmux.Key{Text: k.Text})
		default:
			writeError(w, http.StatusBadRequest, fmt.Errorf("each key needs exactly one of text or key"))
			return
		}
	}
	if total > maxLiveText {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Errorf("too much input at once"))
		return
	}
	paste := stripControl(req.Paste)
	pane, ok := s.inputPane(w, r)
	if !ok {
		return
	}
	if len(keys) > 0 {
		if err := s.deps.Terminals.SendKeys(pane, keys); err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
	}
	if paste != "" {
		if err := s.deps.Terminals.Paste(pane, paste); err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
	}
	// Give the shell a moment to redraw (a completion, a suggestion).
	time.Sleep(liveKeysSettle)
	s.writeScreen(w, pane)
}

// handleTerminalInput types one line into the terminal and presses Enter.
// Same trust level as the prompt box: anyone who can reach mo web can
// already drive a live agent (see the non-loopback auth requirement).
func (s *Server) handleTerminalInput(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
		return
	}
	if strings.ContainsAny(req.Text, "\r\n") {
		writeError(w, http.StatusBadRequest, fmt.Errorf("one line at a time"))
		return
	}
	// Control characters are keys, sent through /keys; typed as text, an
	// escape sequence would act on the shell's line editor.
	req.Text = strings.ReplaceAll(stripControl(req.Text), "\t", " ")
	pane, ok := s.inputPane(w, r)
	if !ok {
		return
	}
	if err := s.deps.Terminals.SendLine(pane, req.Text); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{})
}

// Bounds for a terminal's size: below the minimum a shell is unusable, above
// the maximum is a typo or abuse (every capture and scrollback grows with it).
const (
	minTermCols, maxTermCols = 20, 400
	minTermRows, maxTermRows = 5, 200
)

// handleTerminalSize sizes a parked terminal to the browser's view of it,
// so lines wrap at the width the drawer actually has (a phone's, say).
// A terminal shown in the tmux window is the user's layout and isn't
// resized: the answer says so, and the browser scrolls it sideways instead.
func (s *Server) handleTerminalSize(w http.ResponseWriter, r *http.Request) {
	t, ok := s.ownedTerminalInfo(w, r)
	if !ok {
		return
	}
	var req struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad size: %w", err))
		return
	}
	if req.Cols < minTermCols || req.Cols > maxTermCols || req.Rows < minTermRows || req.Rows > maxTermRows {
		writeError(w, http.StatusBadRequest, fmt.Errorf("size must be %d-%d columns by %d-%d rows", minTermCols, maxTermCols, minTermRows, maxTermRows))
		return
	}
	// A terminal shown in tmux keeps its size, and so does a session's
	// Claude pane in the mo tab: it shares its window with the sidebar.
	if _, win := s.tuiPane(t); t.Visible || (win != nil && win.Away) {
		writeJSON(w, map[string]bool{"resized": false})
		return
	}
	if err := s.deps.Terminals.Resize(t.ID, req.Cols, req.Rows); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]bool{"resized": true})
}

func (s *Server) handleTerminalInterrupt(w http.ResponseWriter, r *http.Request) {
	pane, ok := s.inputPane(w, r)
	if !ok {
		return
	}
	if err := s.deps.Terminals.Interrupt(pane); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{})
}

// handleCloseTerminal kills one of the window's terminals. Never the main
// TUI's pane: quit mo with its own keys.
func (s *Server) handleCloseTerminal(w http.ResponseWriter, r *http.Request) {
	t, ok := s.ownedTerminalInfo(w, r)
	if !ok {
		return
	}
	if t.TUI {
		writeError(w, http.StatusBadRequest, fmt.Errorf("the TUI isn't closed from here: quit it with its own keys"))
		return
	}
	pane := t.ID
	s.launchMu.Lock()
	defer s.launchMu.Unlock()
	if err := s.deps.Terminals.Close(pane); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]string{})
}

// handleStartTUI starts the main TUI when it isn't running (Terminals.StartTUI).
func (s *Server) handleStartTUI(w http.ResponseWriter, r *http.Request) {
	s.launchMu.Lock()
	defer s.launchMu.Unlock()
	if err := s.deps.Terminals.StartTUI(); err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, ErrTUIWindowBusy) {
			code = http.StatusConflict
		}
		writeError(w, code, err)
		return
	}
	writeJSON(w, map[string]string{})
}

// handleFrontTUI is the mo tab's "Back to mo": window 0 (the TUI) in front
// of mo's session again, as a key at an attached terminal would.
func (s *Server) handleFrontTUI(w http.ResponseWriter, r *http.Request) {
	s.launchMu.Lock()
	defer s.launchMu.Unlock()
	win, err := s.deps.Terminals.TUIWindow()
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if !win.Away {
		writeJSON(w, map[string]bool{"fronted": false})
		return
	}
	if err := s.deps.Terminals.FrontTUI(); err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, map[string]bool{"fronted": true})
}
