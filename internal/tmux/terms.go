package tmux

import (
	"fmt"
	"strconv"
	"strings"
)

// DrawerPaneOption is the window option the sidebar sets to the pane ID of
// the terminal currently shown in its drawer ("" when the drawer is
// closed). Together with the panes parked in the window's mo-terms session
// it lets other processes (mo web, a restarted sidebar) find every
// terminal of a window. A window option rather than a pane option, because
// pane options need tmux 3.1 and mo supports 3.0.
const DrawerPaneOption = "@mo_drawer_pane"

// TermPane describes a terminal pane for display: what it's running and
// where.
type TermPane struct {
	ID      string // "%N"
	Command string // pane_current_command, e.g. "fish"
	Cwd     string // pane_current_path
}

const termPaneFormat = "#{pane_id}\t#{pane_current_command}\t#{pane_current_path}"

// parseTermPanes parses lines of termPaneFormat. Malformed lines are dropped.
func parseTermPanes(out string) []TermPane {
	var panes []TermPane
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 || !strings.HasPrefix(f[0], "%") {
			continue
		}
		panes = append(panes, TermPane{ID: f[0], Command: f[1], Cwd: f[2]})
	}
	return panes
}

// ListSessionPanes lists every pane in every window of the named session
// (e.g. a mo-terms parking session). A missing session is an error.
func (c *Client) ListSessionPanes(session string) ([]TermPane, error) {
	out, err := c.tmuxCmd("list-panes", "-s", "-t", SessionTarget(session), "-F", termPaneFormat).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("list-panes: %s", strings.TrimSpace(string(out)))
	}
	return parseTermPanes(string(out)), nil
}

// PaneDetails describes a single pane.
func (c *Client) PaneDetails(paneID string) (TermPane, error) {
	out, err := c.tmuxCmd("display-message", "-p", "-t", paneID, termPaneFormat).CombinedOutput()
	if err != nil {
		return TermPane{}, fmt.Errorf("display-message: %s", strings.TrimSpace(string(out)))
	}
	panes := parseTermPanes(string(out))
	if len(panes) != 1 {
		return TermPane{}, fmt.Errorf("pane %s not found", paneID)
	}
	return panes[0], nil
}

// WindowOption reads a window user option ("" when unset or on error).
func (c *Client) WindowOption(target, option string) string {
	out, err := c.tmuxCmd("show-options", "-wqv", "-t", target, option).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// NewWindowInSession opens a detached window (a shell in cwd) in the named
// session and returns its pane ID. Used to create terminals directly in a
// mo-terms parking session, without touching any visible layout.
func (c *Client) NewWindowInSession(session, cwd string) (string, error) {
	args := []string{"new-window", "-d", "-t", SessionTarget(session), "-P", "-F", "#{pane_id}"}
	if cwd != "" {
		args = append(args, "-c", cwd)
	}
	out, err := c.tmuxCmd(args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("new-window: %s", strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// CapturePane returns the last `lines` lines of a pane's scrollback and
// screen as plain text (wrapped lines joined, trailing blank lines kept
// out). It reads the pane's buffer only — no client attaches and nothing
// is resized.
func (c *Client) CapturePane(paneID string, lines int) (string, error) {
	out, err := c.tmuxCmd("capture-pane", "-p", "-J", "-t", paneID, "-S", fmt.Sprintf("-%d", lines)).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("capture-pane: %s", strings.TrimSpace(string(out)))
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// CapturePaneStyled is CapturePane with the pane's colours as SGR escapes
// (capture-pane -e): the only way to see which tab a menu has active.
func (c *Client) CapturePaneStyled(paneID string, lines int) (string, error) {
	out, err := c.tmuxCmd("capture-pane", "-p", "-e", "-J", "-t", paneID, "-S", fmt.Sprintf("-%d", lines)).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("capture-pane: %s", strings.TrimSpace(string(out)))
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// ResizeParkedPane sizes the window of a pane parked in a mo-terms session
// to cols x rows, for mo web's terminal view to match its browser. Only for
// parked panes: nothing is attached to them, so no one's layout moves. The
// resize pins the window to a manual size; handing it back to "latest"
// right away lets the popup resize it again when it attaches. The size
// stays until something resizes it.
func (c *Client) ResizeParkedPane(paneID string, cols, rows int) error {
	out, err := c.tmuxCmd(
		"resize-window", "-t", paneID, "-x", strconv.Itoa(cols), "-y", strconv.Itoa(rows), ";",
		"set-option", "-w", "-t", paneID, "window-size", "latest",
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf("resize-window: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// Screen is a pane's scrollback and screen with its colours, plus where
// the cursor is, for a live terminal view.
type Screen struct {
	// Text holds the lines with tmux's SGR escapes (capture-pane -e),
	// wrapped lines not joined, so they line up with the cursor.
	Text string
	// CursorLine is the cursor's 0-based line in Text, CursorCol its
	// column in cells.
	CursorLine, CursorCol int
	CursorVisible         bool
	// Cols is the pane's width: a line that fills it wrapped onto the next.
	Cols int
}

// screenMarker starts the display-message line that follows the capture.
const screenMarker = "mo-screen "

// CaptureScreen returns the last `lines` lines of history plus the visible
// screen, with colours and the cursor position. The capture and the cursor
// are read in one tmux command, so they match. Like CapturePane, nothing
// attaches or resizes.
func (c *Client) CaptureScreen(paneID string, lines int) (Screen, error) {
	out, err := c.tmuxCmd(
		"capture-pane", "-p", "-e", "-t", paneID, "-S", fmt.Sprintf("-%d", lines), ";",
		"display-message", "-p", "-t", paneID, screenMarker+"#{cursor_x} #{cursor_y} #{pane_height} #{cursor_flag} #{pane_width}",
	).CombinedOutput()
	if err != nil {
		return Screen{}, fmt.Errorf("capture-pane: %s", strings.TrimSpace(string(out)))
	}
	return parseScreen(string(out))
}

// parseScreen splits CaptureScreen's output into the capture and the
// cursor line that ends it.
func parseScreen(out string) (Screen, error) {
	out = strings.TrimSuffix(out, "\n")
	i := strings.LastIndex(out, "\n"+screenMarker)
	if i < 0 {
		return Screen{}, fmt.Errorf("capture-pane: no cursor in output")
	}
	var x, y, height, flag, cols int
	if _, err := fmt.Sscanf(out[i+1+len(screenMarker):], "%d %d %d %d %d", &x, &y, &height, &flag, &cols); err != nil {
		return Screen{}, fmt.Errorf("capture-pane: bad cursor line: %w", err)
	}
	text := out[:i]
	n := strings.Count(text, "\n") + 1
	return Screen{Text: text, CursorLine: max(n-height+y, 0), CursorCol: x, CursorVisible: flag == 1, Cols: cols}, nil
}

// Key is one step of what a live terminal typed: literal Text, or a tmux
// key Name such as "Tab" or "C-r". Exactly one is set.
type Key struct {
	Text string
	Name string
}

// SendKeySequence types keys into target in order: Text literally (no
// key-name interpretation), runs of Names in one send-keys. Callers must
// only pass Names they've checked against a fixed list — a Name is handed
// to tmux as a key name.
func (c *Client) SendKeySequence(target string, keys []Key) error {
	var names []string
	flush := func() error {
		if len(names) == 0 {
			return nil
		}
		err := c.runTmux(append([]string{"send-keys", "-t", target}, names...)...)
		names = names[:0]
		return err
	}
	for _, k := range keys {
		if k.Name != "" {
			names = append(names, k.Name)
			continue
		}
		if err := flush(); err != nil {
			return err
		}
		if err := c.sendLiteral(target, k.Text); err != nil {
			return err
		}
	}
	return flush()
}

// PasteText pastes text into target as a bracketed paste (if the app asked
// for bracketed paste), without pressing Enter — a shell then shows a
// multi-line paste for editing instead of running each line.
func (c *Client) PasteText(target, text string) error {
	return c.paste(target, text)
}

// TUIPane describes the main TUI's pane: window 0 of mo's tmux session
// (its only pane) (whatever it is running right now, which is "mo" while the TUI
// is up), and whether a client is attached to that session. An error means
// the session or its window 0 doesn't exist.
//
// display-message falls back to the current pane when its target doesn't
// resolve, so the answer names its session and window, and anything but
// window 0 of <session> is refused: with no window 0 it would otherwise
// describe, say, a sidebar, which runs "mo" too.
func (c *Client) TUIPane(session string) (TermPane, bool, error) {
	const format = "#{session_name}\t#{window_index}\t#{session_attached}\t" + termPaneFormat
	out, err := c.tmuxCmd("display-message", "-p", "-t", "="+session+":0", format).CombinedOutput()
	if err != nil {
		return TermPane{}, false, fmt.Errorf("display-message: %s", strings.TrimSpace(string(out)))
	}
	f := strings.SplitN(strings.TrimRight(string(out), "\n"), "\t", 4)
	if len(f) != 4 || f[0] != session || f[1] != "0" {
		return TermPane{}, false, fmt.Errorf("no window 0 in session %s", session)
	}
	panes := parseTermPanes(f[3])
	if len(panes) != 1 {
		return TermPane{}, false, fmt.Errorf("no window 0 in session %s", session)
	}
	n, _ := strconv.Atoi(f[2])
	return panes[0], n > 0, nil
}

// StartTUIWindow runs argv (the mo binary) as window 0 of mo's tmux
// session, detached, creating the session if it's gone. For when window 0
// doesn't exist; a window 0 showing a shell is typed into instead.
func (c *Client) StartTUIWindow(session, argv string) error {
	if !c.SessionExistsNamed(session) {
		if out, err := c.tmuxCmd("new-session", "-d", "-s", session, argv).CombinedOutput(); err != nil {
			return fmt.Errorf("new-session: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}
	if out, err := c.tmuxCmd("new-window", "-d", "-t", "="+session+":0", argv).CombinedOutput(); err != nil {
		return fmt.Errorf("new-window: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// ActiveWindowInfo is the window in front of a session: its id, index,
// name and first pane (for a Claude window, Claude's own: the sidebar is
// .1), and whether a client is attached to the session.
type ActiveWindowInfo struct {
	ID       string
	Index    int
	Name     string
	Pane     string
	Attached bool
}

// ActiveWindow describes the window in front of session. The answer must
// name the session: like display-message, the target is checked rather
// than trusted (see TUIPane).
func (c *Client) ActiveWindow(session string) (ActiveWindowInfo, error) {
	const format = "#{session_name}\t#{window_id}\t#{window_index}\t#{session_attached}\t#{pane_index}\t#{pane_id}\t#{window_name}"
	out, err := c.tmuxCmd("list-panes", "-t", SessionTarget(session), "-F", format).CombinedOutput()
	if err != nil {
		return ActiveWindowInfo{}, fmt.Errorf("list-panes: %s", strings.TrimSpace(string(out)))
	}
	var info ActiveWindowInfo
	first := -1
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		f := strings.SplitN(line, "\t", 7)
		if len(f) != 7 || f[0] != session || !strings.HasPrefix(f[1], "@") || !strings.HasPrefix(f[5], "%") {
			return ActiveWindowInfo{}, fmt.Errorf("no session %s", session)
		}
		index, err1 := strconv.Atoi(f[2])
		pane, err2 := strconv.Atoi(f[4])
		if err1 != nil || err2 != nil {
			return ActiveWindowInfo{}, fmt.Errorf("unexpected list-panes line %q", line)
		}
		if first < 0 || pane < first {
			n, _ := strconv.Atoi(f[3])
			first = pane
			info = ActiveWindowInfo{ID: f[1], Index: index, Name: f[6], Pane: f[5], Attached: n > 0}
		}
	}
	if first < 0 {
		return ActiveWindowInfo{}, fmt.Errorf("no session %s", session)
	}
	return info, nil
}

// SelectWindowIndex brings window index of session to the front.
func (c *Client) SelectWindowIndex(session string, index int) error {
	if out, err := c.tmuxCmd("select-window", "-t", "="+session+":"+strconv.Itoa(index)).CombinedOutput(); err != nil {
		return fmt.Errorf("select-window: %s", strings.TrimSpace(string(out)))
	}
	return nil
}
