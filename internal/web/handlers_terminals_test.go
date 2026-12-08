package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/rvanmech/unky-mo/internal/ops"
	"github.com/rvanmech/unky-mo/internal/state"
	"github.com/rvanmech/unky-mo/internal/tmux"
	mock_web "github.com/rvanmech/unky-mo/internal/web/mocks"
	"go.uber.org/mock/gomock"
)

var termWindow = state.ProjectState{Name: "foo", WindowID: "@5", InstanceID: "abc123", SessionID: "s5", Path: "/ws/foo", Status: "idle"}

// termFixture serves a state file with window @5 whose terminals are %20
// (shown in the drawer) and %21 (parked). Claude's own pane, %2, is not a
// terminal.
func termFixture(t *testing.T) (*Server, *mock_web.MockTerminals) {
	t.Helper()
	ctrl := gomock.NewController(t)
	st := mock_web.NewMockStateReader(ctrl)
	st.EXPECT().Read().Return(&state.StateFile{Projects: []state.ProjectState{termWindow}}, nil).AnyTimes()
	terms := mock_web.NewMockTerminals(ctrl)
	terms.EXPECT().List(termWindow).Return([]ops.Terminal{
		{ID: "%20", Command: "fish", Cwd: "/ws/foo", Visible: true},
		{ID: "%21", Command: "go", Cwd: "/ws/foo/internal"},
	}, nil).AnyTimes()
	return NewServer(Deps{State: st, Terminals: terms}, 0, "test"), terms
}

func do(t *testing.T, srv *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestTerminalsList(t *testing.T) {
	srv, _ := termFixture(t)
	rec := do(t, srv, http.MethodGet, "/api/sessions/@5/terminals", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status: want 200, got %d: %s", rec.Code, rec.Body)
	}
	var got []terminalView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []terminalView{
		{ID: "20", Name: "fish foo", Cwd: "/ws/foo", Visible: true},
		{ID: "21", Name: "go internal", Cwd: "/ws/foo/internal"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("want %+v, got %+v", want, got)
	}
}

func TestTerminalsUnknownWindow(t *testing.T) {
	srv, _ := termFixture(t)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/sessions/@9/terminals"},
		{http.MethodPost, "/api/sessions/@9/terminals"},
		{http.MethodGet, "/api/sessions/@9/terminals/20/output"},
	} {
		if rec := do(t, srv, c.method, c.path, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: want 404, got %d", c.method, c.path, rec.Code)
		}
	}
}

// A pane that isn't one of the window's terminals — here Claude's own pane
// %2 — can't be read, typed into or interrupted. No Capture/SendLine/
// Interrupt expectations: gomock fails on any call.
func TestTerminalsRejectForeignPane(t *testing.T) {
	srv, _ := termFixture(t)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/sessions/@5/terminals/2/output", ""},
		{http.MethodPost, "/api/sessions/@5/terminals/2/input", `{"text":"rm -rf /"}`},
		{http.MethodPost, "/api/sessions/@5/terminals/2/interrupt", ""},
		{http.MethodPost, "/api/sessions/@5/terminals/2/keys", `{"keys":[{"key":"Enter"}]}`},
		{http.MethodPost, "/api/sessions/@5/terminals/2/keys", `{"paste":"rm -rf /\n"}`},
		{http.MethodPost, "/api/sessions/@5/terminals/2/size", `{"cols":80,"rows":24}`},
	} {
		if rec := do(t, srv, c.method, c.path, c.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: want 404, got %d", c.method, c.path, rec.Code)
		}
	}
}

func TestTerminalOutput(t *testing.T) {
	srv, terms := termFixture(t)
	terms.EXPECT().Capture("%21").Return(tmux.Screen{Text: "\x1b[32m$\x1b[39m go test\nok", CursorLine: 1, CursorCol: 2, CursorVisible: true, Cols: 80}, nil)

	rec := do(t, srv, http.MethodGet, "/api/sessions/@5/terminals/21/output", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	var got screenView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := screenView{Text: "\x1b[32m$\x1b[39m go test\nok", CursorLine: 1, CursorCol: 2, CursorVisible: true, Cols: 80}
	if got != want {
		t.Errorf("want %+v, got %+v", want, got)
	}
}

// Live keystrokes reach SendKeys in order — text literally, key names as
// keys — and the answer is the screen right after.
func TestTerminalKeys(t *testing.T) {
	srv, terms := termFixture(t)
	gomock.InOrder(
		terms.EXPECT().SendKeys("%20", []tmux.Key{{Text: "git che"}, {Name: "Tab"}, {Name: "C-r"}, {Text: "Up"}}).Return(nil),
		terms.EXPECT().Capture("%20").Return(tmux.Screen{Text: "$ git checkout", CursorCol: 15, CursorVisible: true}, nil),
	)
	body := `{"keys":[{"text":"git che"},{"key":"Tab"},{"key":"C-r"},{"text":"Up"}]}`
	rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/20/keys", body)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"text":"$ git checkout"`) {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// A paste goes in as one bracketed paste, newlines kept and other control
// characters (an escape sequence that would end the paste early) dropped.
func TestTerminalKeysPaste(t *testing.T) {
	srv, terms := termFixture(t)
	gomock.InOrder(
		terms.EXPECT().Paste("%21", "ls\n\tpwd[201~").Return(nil),
		terms.EXPECT().Capture("%21").Return(tmux.Screen{}, nil),
	)
	rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/21/keys", `{"paste":"ls\n\tpwd\u001b[201~"}`)
	if rec.Code != http.StatusOK {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// Key names outside the fixed list, control characters in text (they must
// come as keys) and malformed entries are refused before anything is typed.
// No SendKeys/Paste expectations: gomock fails on any call.
func TestTerminalKeysRejects(t *testing.T) {
	srv, _ := termFixture(t)
	for _, c := range []struct {
		body string
		code int
	}{
		{`{"keys":[{"key":"Enter"},{"key":"kill-server"}]}`, http.StatusBadRequest},
		{`{"keys":[{"key":"C-;"}]}`, http.StatusBadRequest},
		{`{"keys":[{"key":"Tab;"}]}`, http.StatusBadRequest},
		{`{"keys":[{"text":"ls\n"}]}`, http.StatusBadRequest},
		{`{"keys":[{"text":"a\u001b[A"}]}`, http.StatusBadRequest},
		{`{"keys":[{"text":"a\tb"}]}`, http.StatusBadRequest},
		{`{"keys":[{"text":"a","key":"Tab"}]}`, http.StatusBadRequest},
		{`{"keys":[{}]}`, http.StatusBadRequest},
		{`not json`, http.StatusBadRequest},
		{`{"keys":[{"text":"` + strings.Repeat("x", maxLiveText+1) + `"}]}`, http.StatusRequestEntityTooLarge},
		{`{"paste":"` + strings.Repeat("x", maxLivePaste+1) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		if rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/20/keys", c.body); rec.Code != c.code {
			b := c.body
			if len(b) > 60 {
				b = b[:60] + "…"
			}
			t.Errorf("%s: want %d, got %d: %s", b, c.code, rec.Code, rec.Body)
		}
	}
}

func TestTerminalInput(t *testing.T) {
	srv, terms := termFixture(t)
	gomock.InOrder(
		terms.EXPECT().SendLine("%20", "echo hello").Return(nil),
		terms.EXPECT().SendLine("%20", "").Return(nil), // bare Enter
	)

	for _, body := range []string{`{"text":"echo hello"}`, `{"text":""}`} {
		if rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/20/input", body); rec.Code != http.StatusOK {
			t.Errorf("%s: want 200, got %d: %s", body, rec.Code, rec.Body)
		}
	}
}

func TestTerminalInputRejectsMultiLine(t *testing.T) {
	srv, _ := termFixture(t) // no SendLine expectation
	for _, body := range []string{`{"text":"ls\nrm x"}`, `{"text":"a\rb"}`, `not json`} {
		if rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/20/input", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", body, rec.Code)
		}
	}
}

func TestTerminalInterrupt(t *testing.T) {
	srv, terms := termFixture(t)
	terms.EXPECT().Interrupt("%21").Return(nil)

	if rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/21/interrupt", ""); rec.Code != http.StatusOK {
		t.Errorf("want 200, got %d: %s", rec.Code, rec.Body)
	}
}

func TestTerminalSize(t *testing.T) {
	srv, terms := termFixture(t)
	terms.EXPECT().Resize("%21", 50, 30).Return(nil)

	rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/21/size", `{"cols":50,"rows":30}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"resized":true}` {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// The terminal shown in the tmux window is the user's layout: asking to
// resize it succeeds without touching tmux (no Resize expectation).
func TestTerminalSizeLeavesVisibleTerminal(t *testing.T) {
	srv, _ := termFixture(t)

	rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/20/size", `{"cols":50,"rows":30}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"resized":false}` {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

func TestTerminalSizeRejects(t *testing.T) {
	srv, _ := termFixture(t)
	for _, body := range []string{
		``, `nope`, `{}`,
		`{"cols":19,"rows":24}`, `{"cols":401,"rows":24}`,
		`{"cols":80,"rows":4}`, `{"cols":80,"rows":201}`,
		`{"cols":-80,"rows":24}`,
	} {
		if rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/21/size", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%q: want 400, got %d", body, rec.Code)
		}
	}
}

func TestTerminalSizeError(t *testing.T) {
	srv, terms := termFixture(t)
	terms.EXPECT().Resize("%21", 80, 24).Return(errors.New("no server"))

	if rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals/21/size", `{"cols":80,"rows":24}`); rec.Code != http.StatusBadGateway {
		t.Errorf("want 502, got %d", rec.Code)
	}
}

func TestNewTerminal(t *testing.T) {
	srv, terms := termFixture(t)
	terms.EXPECT().New(termWindow).Return("%22", nil)

	rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"id":"22"}` {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

func TestNewTerminalError(t *testing.T) {
	srv, terms := termFixture(t)
	terms.EXPECT().New(termWindow).Return("", errors.New("no server"))

	if rec := do(t, srv, http.MethodPost, "/api/sessions/@5/terminals", ""); rec.Code != http.StatusBadGateway {
		t.Errorf("want 502, got %d", rec.Code)
	}
}

func TestCloseTerminal(t *testing.T) {
	srv, terms := termFixture(t)
	terms.EXPECT().Close("%21").Return(nil)

	if rec := do(t, srv, http.MethodDelete, "/api/sessions/@5/terminals/21", ""); rec.Code != http.StatusOK {
		t.Errorf("want 200, got %d: %s", rec.Code, rec.Body)
	}
	// Claude's pane %2 isn't a terminal: no Close call (gomock would fail).
	if rec := do(t, srv, http.MethodDelete, "/api/sessions/@5/terminals/2", ""); rec.Code != http.StatusNotFound {
		t.Errorf("foreign pane: want 404, got %d", rec.Code)
	}
}

// homeFixture serves the home screen's terminals: %30 in the home session.
// Window @5's terminals (%20, %21) are not home terminals.
func homeFixture(t *testing.T) (*Server, *mock_web.MockTerminals) {
	t.Helper()
	srv, terms := termFixture(t)
	terms.EXPECT().ListHome().Return([]ops.Terminal{{ID: "%30", Command: "zsh", Cwd: "/Users/me"}}, nil).AnyTimes()
	return srv, terms
}

func TestHomeTerminalsList(t *testing.T) {
	srv, _ := homeFixture(t)
	rec := do(t, srv, http.MethodGet, "/api/home/terminals", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status: want 200, got %d: %s", rec.Code, rec.Body)
	}
	var got []terminalView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if want := (terminalView{ID: "30", Name: "zsh me", Cwd: "/Users/me"}); len(got) != 1 || got[0] != want {
		t.Errorf("want [%+v], got %+v", want, got)
	}
}

// Home terminals are driven by the same handlers, checked against the
// home list only.
func TestHomeTerminalDrive(t *testing.T) {
	srv, terms := homeFixture(t)
	gomock.InOrder(
		terms.EXPECT().NewHome().Return("%31", nil),
		terms.EXPECT().Capture("%30").Return(tmux.Screen{Text: "$"}, nil),
		terms.EXPECT().SendKeys("%30", []tmux.Key{{Text: "ls"}, {Name: "Enter"}}).Return(nil),
		terms.EXPECT().Capture("%30").Return(tmux.Screen{Text: "$ ls"}, nil),
		terms.EXPECT().Resize("%30", 120, 40).Return(nil),
		terms.EXPECT().Interrupt("%30").Return(nil),
		terms.EXPECT().Close("%30").Return(nil),
	)
	for _, c := range []struct{ method, path, body, want string }{
		{http.MethodPost, "/api/home/terminals", "", `{"id":"31"}`},
		{http.MethodGet, "/api/home/terminals/30/output", "", ""},
		{http.MethodPost, "/api/home/terminals/30/keys", `{"keys":[{"text":"ls"},{"key":"Enter"}]}`, ""},
		{http.MethodPost, "/api/home/terminals/30/size", `{"cols":120,"rows":40}`, `{"resized":true}`},
		{http.MethodPost, "/api/home/terminals/30/interrupt", "", ""},
		{http.MethodDelete, "/api/home/terminals/30", "", ""},
	} {
		rec := do(t, srv, c.method, c.path, c.body)
		if rec.Code != http.StatusOK || (c.want != "" && strings.TrimSpace(rec.Body.String()) != c.want) {
			t.Errorf("%s %s: got %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
}

// A window's terminal (or Claude's pane) can't be reached through the home
// routes, nor a home terminal through a window's. No drive expectations:
// gomock fails on any call.
func TestHomeTerminalsRejectForeignPane(t *testing.T) {
	srv, _ := homeFixture(t)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/home/terminals/21/output", ""},
		{http.MethodGet, "/api/home/terminals/2/output", ""},
		{http.MethodPost, "/api/home/terminals/20/keys", `{"keys":[{"key":"Enter"}]}`},
		{http.MethodPost, "/api/home/terminals/21/input", `{"text":"ls"}`},
		{http.MethodPost, "/api/home/terminals/21/size", `{"cols":80,"rows":24}`},
		{http.MethodPost, "/api/home/terminals/21/interrupt", ""},
		{http.MethodDelete, "/api/home/terminals/21", ""},
		{http.MethodGet, "/api/sessions/@5/terminals/30/output", ""},
		{http.MethodDelete, "/api/sessions/@5/terminals/30", ""},
	} {
		if rec := do(t, srv, c.method, c.path, c.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: want 404, got %d", c.method, c.path, rec.Code)
		}
	}
}

func TestNewHomeTerminalError(t *testing.T) {
	srv, terms := homeFixture(t)
	terms.EXPECT().NewHome().Return("", errors.New("no server"))
	if rec := do(t, srv, http.MethodPost, "/api/home/terminals", ""); rec.Code != http.StatusBadGateway {
		t.Errorf("want 502, got %d", rec.Code)
	}
}

// tuiFixture's home list starts with the main TUI's pane %1, attached or not.
func tuiFixture(t *testing.T, attached bool) (*Server, *mock_web.MockTerminals) {
	t.Helper()
	srv, terms := termFixture(t)
	terms.EXPECT().ListHome().Return([]ops.Terminal{
		{ID: "%1", Command: "mo", Cwd: "/Users/me", Visible: attached, TUI: true},
		{ID: "%30", Command: "zsh", Cwd: "/Users/me"},
	}, nil).AnyTimes()
	return srv, terms
}

func TestHomeTerminalsListTUI(t *testing.T) {
	srv, _ := tuiFixture(t, true)
	rec := do(t, srv, http.MethodGet, "/api/home/terminals", "")
	var got []terminalView
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []terminalView{
		{ID: "1", Name: "mo", Cwd: "/Users/me", Visible: true, TUI: true},
		{ID: "30", Name: "zsh me", Cwd: "/Users/me"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("want %+v, got %+v", want, got)
	}
}

// The TUI is driven like any terminal: keys reach its pane.
func TestTUIKeys(t *testing.T) {
	srv, terms := tuiFixture(t, true)
	terms.EXPECT().TUIWindow().Return(tuiInFront, nil)
	gomock.InOrder(
		terms.EXPECT().SendKeys("%1", []tmux.Key{{Text: "q"}}).Return(nil),
		terms.EXPECT().Capture("%1").Return(tmux.Screen{Text: "bye"}, nil),
	)
	if rec := do(t, srv, http.MethodPost, "/api/home/terminals/1/keys", `{"keys":[{"text":"q"}]}`); rec.Code != http.StatusOK {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// While a terminal is attached to mo's session the TUI keeps its size (no
// Resize expectation); detached, it's sized to the browser.
func TestTUISize(t *testing.T) {
	srv, terms := tuiFixture(t, true)
	terms.EXPECT().TUIWindow().Return(tuiInFront, nil).AnyTimes()
	rec := do(t, srv, http.MethodPost, "/api/home/terminals/1/size", `{"cols":50,"rows":30}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"resized":false}` {
		t.Errorf("attached: got %d %s", rec.Code, rec.Body)
	}

	srv, terms = tuiFixture(t, false)
	terms.EXPECT().TUIWindow().Return(tuiInFront, nil)
	terms.EXPECT().Resize("%1", 50, 30).Return(nil)
	rec = do(t, srv, http.MethodPost, "/api/home/terminals/1/size", `{"cols":50,"rows":30}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"resized":true}` {
		t.Errorf("detached: got %d %s", rec.Code, rec.Body)
	}
}

// The TUI's pane is never killed from the web (no Close expectation).
func TestCloseTUIRefused(t *testing.T) {
	srv, _ := tuiFixture(t, false)
	if rec := do(t, srv, http.MethodDelete, "/api/home/terminals/1", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("want 400, got %d %s", rec.Code, rec.Body)
	}
}

func TestStartTUI(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		code int
	}{
		{"started", nil, http.StatusOK},
		{"busy", fmt.Errorf("%w: it runs vim", ErrTUIWindowBusy), http.StatusConflict},
		{"tmux", errors.New("no server"), http.StatusBadGateway},
	} {
		srv, terms := termFixture(t)
		terms.EXPECT().StartTUI().Return(c.err)
		if rec := do(t, srv, http.MethodPost, "/api/home/tui", ""); rec.Code != c.code {
			t.Errorf("%s: want %d, got %d %s", c.name, c.code, rec.Code, rec.Body)
		}
	}
	// Only POST starts it (no StartTUI expectation: gomock fails on a call).
	srv, _ := termFixture(t)
	if rec := do(t, srv, http.MethodGet, "/api/home/tui", ""); rec.Code == http.StatusOK {
		t.Errorf("GET: want a refusal, got %d", rec.Code)
	}
}

// The mo tab mirrors what a terminal attached to mo's session shows: the
// TUI in window 0, or, after the TUI switched to a session's window, that
// window's Claude pane (TUIWindow.Pane). See docs/reference.md "The mo TUI
// from the browser".
var (
	tuiInFront = ops.TUIWindow{Active: "@0", Name: "mo"}
	tuiAway    = ops.TUIWindow{Active: "@5", Name: "proj", Pane: "%7", Away: true}
)

type tuiOutput struct {
	Text string         `json:"text"`
	TUI  map[string]any `json:"tui"`
}

func readTUIOutput(t *testing.T, rec *httptest.ResponseRecorder) tuiOutput {
	t.Helper()
	var got tuiOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return got
}

func TestTUIOutputShowsTheWindowInFront(t *testing.T) {
	srv, terms := tuiFixture(t, false)
	terms.EXPECT().TUIWindow().Return(tuiAway, nil)
	terms.EXPECT().Capture("%7").Return(tmux.Screen{Text: "claude"}, nil)
	got := readTUIOutput(t, do(t, srv, http.MethodGet, "/api/home/terminals/1/output", ""))
	want := map[string]any{"active": "@5", "name": "proj", "away": true, "attached": false}
	if got.Text != "claude" || !reflect.DeepEqual(got.TUI, want) {
		t.Errorf("got %+v, want text claude and tui %v", got, want)
	}
}

func TestTUIOutputInFront(t *testing.T) {
	srv, terms := tuiFixture(t, false)
	terms.EXPECT().TUIWindow().Return(tuiInFront, nil)
	terms.EXPECT().Capture("%1").Return(tmux.Screen{Text: "mo"}, nil)
	got := readTUIOutput(t, do(t, srv, http.MethodGet, "/api/home/terminals/1/output", ""))
	if got.Text != "mo" || got.TUI["away"] != false {
		t.Errorf("got %+v", got)
	}
}

// A shell's output says nothing about mo's windows (no TUIWindow call).
func TestShellOutputHasNoTUIWindow(t *testing.T) {
	srv, terms := tuiFixture(t, false)
	terms.EXPECT().Capture("%30").Return(tmux.Screen{Text: "$"}, nil)
	rec := do(t, srv, http.MethodGet, "/api/home/terminals/30/output", "")
	if strings.Contains(rec.Body.String(), `"tui"`) {
		t.Errorf("shell output names a TUI window: %s", rec.Body)
	}
}

// mo's window can't be read: the TUI's own pane, as before.
func TestTUIOutputWithoutWindow(t *testing.T) {
	srv, terms := tuiFixture(t, false)
	terms.EXPECT().TUIWindow().Return(ops.TUIWindow{}, errors.New("no session"))
	terms.EXPECT().Capture("%1").Return(tmux.Screen{Text: "mo"}, nil)
	rec := do(t, srv, http.MethodGet, "/api/home/terminals/1/output", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"tui"`) {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// Keys, a line and Ctrl-C go to the window the browser was showing
// (?view=), and only while it's still the one in front.
func TestTUIInputGoesToTheWindowInFront(t *testing.T) {
	srv, terms := tuiFixture(t, false)
	terms.EXPECT().TUIWindow().Return(tuiAway, nil).Times(3)
	gomock.InOrder(
		terms.EXPECT().SendKeys("%7", []tmux.Key{{Name: "Enter"}}).Return(nil),
		terms.EXPECT().Capture("%7").Return(tmux.Screen{Text: "claude"}, nil),
	)
	terms.EXPECT().SendLine("%7", "yes").Return(nil)
	terms.EXPECT().Interrupt("%7").Return(nil)
	for _, c := range []struct{ path, body string }{
		{"/api/home/terminals/1/keys?view=@5", `{"keys":[{"key":"Enter"}]}`},
		{"/api/home/terminals/1/input?view=@5", `{"text":"yes"}`},
		{"/api/home/terminals/1/interrupt?view=@5", ""},
	} {
		if rec := do(t, srv, http.MethodPost, c.path, c.body); rec.Code != http.StatusOK {
			t.Errorf("%s: got %d %s", c.path, rec.Code, rec.Body)
		}
	}
}

// The window in front changed since the browser looked (someone at the
// attached terminal switched, or the TUI did): nothing is typed.
func TestTUIInputRefusedWhenTheWindowChanged(t *testing.T) {
	for _, c := range []struct {
		name, view string
		win        ops.TUIWindow
	}{
		{"showing mo, now a session", "@0", tuiAway},
		{"showing a session, now mo", "@5", tuiInFront},
		{"another session", "@9", tuiAway},
		{"no view while a session shows", "", tuiAway},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, terms := tuiFixture(t, false)
			terms.EXPECT().TUIWindow().Return(c.win, nil).Times(3)
			q := ""
			if c.view != "" {
				q = "?view=" + c.view
			}
			for _, p := range []struct{ path, body string }{
				{"/api/home/terminals/1/keys" + q, `{"keys":[{"key":"Enter"}]}`},
				{"/api/home/terminals/1/input" + q, `{"text":"yes"}`},
				{"/api/home/terminals/1/interrupt" + q, ""},
			} {
				if rec := do(t, srv, http.MethodPost, p.path, p.body); rec.Code != http.StatusConflict {
					t.Errorf("%s: want 409, got %d %s", p.path, rec.Code, rec.Body)
				}
			}
		})
	}
}

// Claude's pane is never resized from the browser: it shares its window
// with the sidebar, whose layout is mo's.
func TestTUISizeWhileAway(t *testing.T) {
	srv, terms := tuiFixture(t, false)
	terms.EXPECT().TUIWindow().Return(tuiAway, nil)
	rec := do(t, srv, http.MethodPost, "/api/home/terminals/1/size", `{"cols":50,"rows":30}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"resized":false}` {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// "Back to mo": window 0 in front again, attached or not (it's what a key
// at that terminal would do).
func TestFrontTUI(t *testing.T) {
	for _, c := range []struct {
		name  string
		win   ops.TUIWindow
		front bool
		want  string
	}{
		{"away", tuiAway, true, `{"fronted":true}`},
		{"away, attached", ops.TUIWindow{Active: "@5", Pane: "%7", Away: true, Attached: true}, true, `{"fronted":true}`},
		{"in front", tuiInFront, false, `{"fronted":false}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, terms := termFixture(t)
			terms.EXPECT().TUIWindow().Return(c.win, nil)
			if c.front {
				terms.EXPECT().FrontTUI().Return(nil)
			}
			rec := do(t, srv, http.MethodPost, "/api/home/tui/front", "")
			if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != c.want {
				t.Errorf("got %d %s, want %s", rec.Code, rec.Body, c.want)
			}
		})
	}
	srv, terms := termFixture(t)
	terms.EXPECT().TUIWindow().Return(ops.TUIWindow{}, errors.New("no session"))
	if rec := do(t, srv, http.MethodPost, "/api/home/tui/front", ""); rec.Code != http.StatusBadGateway {
		t.Errorf("no session: got %d", rec.Code)
	}
}
