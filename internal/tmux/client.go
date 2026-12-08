package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// MoTermsSession is the dedicated tmux session that holds the sidebar
// terminal tabs when they are not displayed in a project window's drawer.
// A tmux popup can attach to it to show the shells floating, and backtick
// inside that popup is bound (in the popup-keys key table, see
// NewDetachedSession callers) to detach-client — so closing the popup
// preserves the shells.
const MoTermsSession = "mo-terms"

// HomeTermsSession holds the terminals opened from mo web's home screen,
// which belong to no window. Not "mo-terms-…", so it can't collide with a
// window's session (ops.TermSessionName) or be pruned as an orphan.
const HomeTermsSession = "mo-home"

// DetachedCols and DetachedRows are the size parked terminals start at.
// Nothing is attached to a mo-terms session, so tmux would otherwise fall
// back to 80x24; mo web resizes a pane to its browser once it's looked at.
const (
	DetachedCols = 200
	DetachedRows = 50
)

// MoWebSession is the detached tmux session the main TUI runs `mo web` in,
// so the dashboard survives TUI restarts and its output stays inspectable
// (`tmux attach -t mo-web`).
const MoWebSession = "mo-web"

// Client wraps tmux commands for session/window management.
type Client struct {
	SessionName string
	// SocketName — when non-empty, every tmux command runs with `-L <name>`.
	// Leave empty in production to use the default socket; tests set a
	// unique socket name so they can spin up an isolated tmux server.
	SocketName string
}

func NewClient(sessionName string) *Client {
	return &Client{SessionName: sessionName}
}

// tmuxCmd builds an *exec.Cmd for tmux, prepending -L <socket> when the
// Client has a SocketName configured. All methods route through this helper
// so isolated-socket tests stay isolated.
func (c *Client) tmuxCmd(args ...string) *exec.Cmd {
	if c.SocketName != "" {
		full := make([]string, 0, len(args)+2)
		full = append(full, "-L", c.SocketName)
		full = append(full, args...)
		return exec.Command("tmux", full...)
	}
	return exec.Command("tmux", args...)
}

// runTmux executes a tmux command and returns a descriptive error on failure.
func (c *Client) runTmux(args ...string) error {
	cmd := c.tmuxCmd(args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return err
	}
	return nil
}

// SessionExists checks if the tmux session exists.
func (c *Client) SessionExists() bool {
	return c.tmuxCmd("has-session", "-t", SessionTarget(c.SessionName)).Run() == nil
}

// SessionExistsNamed checks whether an arbitrary tmux session exists on the
// same socket as this client. SessionExists hardcodes c.SessionName (always
// "mo"); this variant is used for auxiliary sessions like mo-terms.
func (c *Client) SessionExistsNamed(name string) bool {
	return c.tmuxCmd("has-session", "-t", SessionTarget(name)).Run() == nil
}

// NewDetachedSession creates a new detached tmux session with the given
// name and starting cwd, and returns the pane ID (%N) of its initial
// window. Callers that don't care about that initial pane can ignore the
// returned id. Unlike CreateSession it does not enable mouse or any other
// mo-session-specific options — the caller configures whatever the session
// needs.
func (c *Client) NewDetachedSession(name, cwd string) (string, error) {
	args := []string{"new-session", "-d", "-s", name, "-x", strconv.Itoa(DetachedCols), "-y", strconv.Itoa(DetachedRows)}
	if cwd != "" {
		args = append(args, "-c", cwd)
	}
	args = append(args, "-P", "-F", "#{pane_id}")
	cmd := c.tmuxCmd(args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("new-session: %s", msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// StartPersistentSession creates a detached session whose initial pane runs
// command (handed to tmux's shell, so the caller quotes it) with
// remain-on-exit on, so the pane — and its output — outlive the command and
// RespawnPane can restart it. Both happen in one tmux invocation so a command
// that exits immediately can't take the session down before the option lands.
// cwd may be empty.
func (c *Client) StartPersistentSession(name, cwd, command string) error {
	args := []string{"new-session", "-d", "-s", name}
	if cwd != "" {
		args = append(args, "-c", cwd)
	}
	args = append(args, command, ";", "set-window-option", "-t", SessionTarget(name), "remain-on-exit", "on")
	return c.runTmux(args...)
}

// RespawnPane kills whatever target is running (if anything — a dead
// remain-on-exit pane works too) and restarts it with command.
func (c *Client) RespawnPane(target, command string) error {
	return c.runTmux("respawn-pane", "-k", "-t", target, command)
}

// SetSessionOption sets a tmux session option (set-option -t <session>).
func (c *Client) SetSessionOption(session, option, value string) error {
	return c.runTmux("set-option", "-t", SessionTarget(session), option, value)
}

// BindKey binds a key in the given key table to a tmux command. key is
// passed raw so callers can use tmux notation like "Tab", "BTab", or a
// literal backtick. Extra args go through unchanged.
func (c *Client) BindKey(table, key, command string, args ...string) error {
	full := []string{"bind-key", "-T", table, key, command}
	full = append(full, args...)
	return c.runTmux(full...)
}

// UnbindKey removes a key binding from the given key table. Idempotent —
// unbinding a key that was never bound is a no-op. Used to clean up
// legacy bindings left over by older sidebar versions.
func (c *Client) UnbindKey(table, key string) error {
	return c.runTmux("unbind-key", "-T", table, key)
}

// BreakPaneToSession moves a pane into a new window in the named session,
// without switching focus. Used by the sidebar to park terminal tabs in
// mo-terms when the drawer closes.
func (c *Client) BreakPaneToSession(paneID, sessionName string) error {
	return c.runTmux("break-pane", "-d", "-s", paneID, "-t", SessionTarget(sessionName))
}

// SelectWindowByPane selects the window containing the given pane. tmux
// resolves pane targets (%N) to the containing window automatically.
func (c *Client) SelectWindowByPane(paneID string) error {
	return c.runTmux("select-window", "-t", paneID)
}

// DisplayPopupAttach opens a floating popup that attaches a nested tmux
// client to the named session. Used by the sidebar's backtick popup so the
// popup renders the persistent mo-terms shells instead of spawning a fresh
// one. The inner tmux invocation inherits this client's SocketName so
// isolated-socket tests stay isolated.
func (c *Client) DisplayPopupAttach(session, cwd, title string) error {
	args := []string{"display-popup", "-E", "-w", "80%", "-h", "80%"}
	if cwd != "" {
		args = append(args, "-d", cwd)
	}
	if title != "" {
		args = append(args, "-T", EscapeFormat(title))
	}
	args = append(args, "tmux")
	if c.SocketName != "" {
		args = append(args, "-L", c.SocketName)
	}
	args = append(args, "attach-session", "-t", SessionTarget(session))
	return c.runTmux(args...)
}

// CreateSession creates a new tmux session (detached) with mouse support enabled.
func (c *Client) CreateSession() error {
	if err := c.runTmux("new-session", "-d", "-s", c.SessionName); err != nil {
		return err
	}
	c.EnableMouse()
	return nil
}

// EnableMouse turns on mouse support for the session (scroll, click panes/windows,
// drag borders). Idempotent — safe to call on every launch. Silently no-ops if the
// session does not exist.
func (c *Client) EnableMouse() {
	c.runTmux("set-option", "-t", SessionTarget(c.SessionName), "mouse", "on")
}

// CreateWindow creates a new window in the session. The returned target uses
// the window's stable ID (@N) so that dotted window names (e.g.
// "moma.org.cubed") are never misinterpreted by tmux as pane separators.
func (c *Client) CreateWindow(name, cwd string) (string, error) {
	// Use -a to append after the current window, avoiding index conflicts.
	// -d keeps the attached client where it is: focus only ever moves via an
	// explicit SwitchToWindow, so callers that launch in the background (the
	// web dashboard, restore-after-suspend) don't yank the user's view.
	// -P -F captures the new window's stable ID so the target is unambiguous.
	args := []string{
		"new-window", "-d", "-a", "-t", SessionTarget(c.SessionName), "-n", name, "-c", cwd,
		"-P", "-F", "#{window_id}",
	}
	cmd := c.tmuxCmd(args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("creating window %q: %s", name, msg)
		}
		return "", fmt.Errorf("creating window %q: %w", name, err)
	}
	windowID := strings.TrimSpace(string(out))
	return c.SessionName + ":" + windowID, nil
}

// SendKeys sends keystrokes to a tmux target (window or pane), followed by Enter.
func (c *Client) SendKeys(target, keys string) error {
	return c.runTmux("send-keys", "-t", target, keys, "Enter")
}

// SendRawKeys sends keystrokes to a tmux target without appending Enter.
func (c *Client) SendRawKeys(target, keys string) error {
	return c.runTmux("send-keys", "-t", target, keys)
}

// SendLiteralText types text into target exactly as written, with no tmux
// key-name interpretation (unlike SendKeys/SendRawKeys) — safe for arbitrary
// user input, including text that would otherwise collide with a tmux key
// name such as "Up" or "Escape". Submits with a trailing Enter. text must
// not contain embedded newlines (each would submit early in Claude Code);
// multi-line text goes through SendPastedText instead.
func (c *Client) SendLiteralText(target, text string) error {
	if err := c.sendLiteral(target, text); err != nil {
		return err
	}
	return c.runTmux("send-keys", "-t", target, "Enter")
}

// sendLiteral types text into target with no key-name interpretation and
// no Enter. tmux reads an argument's trailing ";" as a command separator
// (and drops it), even after "--", so trailing semicolons go as hex bytes.
func (c *Client) sendLiteral(target, text string) error {
	body := strings.TrimRight(text, ";")
	if body != "" {
		if err := c.runTmux("send-keys", "-l", "-t", target, "--", body); err != nil {
			return err
		}
	}
	if n := len(text) - len(body); n > 0 {
		args := []string{"send-keys", "-t", target, "-H"}
		for range n {
			args = append(args, "3b")
		}
		return c.runTmux(args...)
	}
	return nil
}

// pasteSettle is how long SendPastedText waits between the paste and the
// Enter that submits it, so the app has finished taking in the paste.
const pasteSettle = 150 * time.Millisecond

// SendPastedText delivers multi-line text to target as one bracketed paste
// (tmux paste-buffer -p), then submits it with Enter. Claude Code treats a
// bracketed paste as a single block ("[Pasted text #1 +N lines]") instead
// of submitting at the first newline, which typing the text would do. The
// text goes through a uniquely named buffer that the paste deletes.
func (c *Client) SendPastedText(target, text string) error {
	if err := c.paste(target, text); err != nil {
		return err
	}
	time.Sleep(pasteSettle)
	return c.runTmux("send-keys", "-t", target, "Enter")
}

// SendPrompt submits a prompt with image attachments: each image path goes
// in as its own bracketed paste, which Claude Code turns into an
// "[Image #N]" attachment (the same as a file dropped on the terminal),
// then the text is pasted after them and the whole prompt is submitted with
// one Enter. Claude Code adds no space after an image tag, so the text is
// pasted with a leading one.
func (c *Client) SendPrompt(target, text string, imagePaths []string) error {
	for _, p := range imagePaths {
		if err := c.paste(target, p); err != nil {
			return err
		}
		time.Sleep(pasteSettle)
	}
	if text != "" {
		if len(imagePaths) > 0 {
			text = " " + text
		}
		if err := c.paste(target, text); err != nil {
			return err
		}
		time.Sleep(pasteSettle)
	}
	return c.runTmux("send-keys", "-t", target, "Enter")
}

// paste delivers text to target as one bracketed paste (paste-buffer -p),
// through a uniquely named buffer that the paste deletes.
func (c *Client) paste(target, text string) error {
	buf := fmt.Sprintf("mo-paste-%d", time.Now().UnixNano())
	// Through stdin rather than set-buffer's argument: tmux reads an
	// argument's trailing ";" as a command separator and drops it.
	load := c.tmuxCmd("load-buffer", "-b", buf, "-")
	load.Stdin = strings.NewReader(text)
	if out, err := load.CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("load-buffer: %s", msg)
		}
		return err
	}
	if err := c.runTmux("paste-buffer", "-p", "-d", "-b", buf, "-t", target); err != nil {
		_ = c.runTmux("delete-buffer", "-b", buf)
		return err
	}
	return nil
}

// SwitchToWindow switches the client to the specified window.
func (c *Client) SwitchToWindow(target string) error {
	return c.runTmux("select-window", "-t", target)
}

// DetachClient detaches every client currently attached to the tmux session.
// All processes running inside the session keep running; users can resume
// by running `mo` (or `tmux attach`) again.
func (c *Client) DetachClient() error {
	return c.runTmux("detach-client", "-s", c.SessionName)
}

// ListWindows returns the names of windows in the session.
func (c *Client) ListWindows() ([]Window, error) {
	cmd := c.tmuxCmd("list-windows", "-t", SessionTarget(c.SessionName), "-F", windowListFormat)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return parseWindowList(out), nil
}

// KillWindow kills a specific window.
func (c *Client) KillWindow(target string) error {
	return c.runTmux("kill-window", "-t", target)
}

// ListSessions returns the names of all tmux sessions on this client's
// socket. Used by the main TUI to sweep orphaned mo-terms-* sessions
// whose paired project window no longer exists.
func (c *Client) ListSessions() ([]string, error) {
	cmd := c.tmuxCmd("list-sessions", "-F", "#{session_name}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "no server running on "+c.SocketName || strings.Contains(msg, "no server running") {
			return nil, nil
		}
		return nil, fmt.Errorf("%s", msg)
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}

// KillSession kills a tmux session by name. Returns nil if the session
// doesn't exist (tmux prints to stderr but the caller shouldn't care).
func (c *Client) KillSession(name string) error {
	return c.runTmux("kill-session", "-t", SessionTarget(name))
}

// RenameWindow renames an existing tmux window. Target can be any tmux
// target (window id @N, session:name, etc.).
func (c *Client) RenameWindow(target, newName string) error {
	return c.runTmux("rename-window", "-t", target, newName)
}

// PanePIDs returns the set of shell PIDs running in this tmux session's panes.
// Used to distinguish Claude processes spawned under mo (descendants of one of
// these PIDs) from orphans running elsewhere on the host.
func (c *Client) PanePIDs() (map[int]bool, error) {
	cmd := c.tmuxCmd("list-panes", "-s", "-t", SessionTarget(c.SessionName), "-F", "#{pane_pid}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return parsePIDSet(out), nil
}

// WindowPanePIDs returns the set of shell PIDs in the panes of a specific
// window. Target can be any tmux window target (window id @N, name, etc.).
// Used to attribute a Claude process (via PPID chain) to its tmux window.
func (c *Client) WindowPanePIDs(target string) (map[int]bool, error) {
	cmd := c.tmuxCmd("list-panes", "-t", target, "-F", "#{pane_pid}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return parsePIDSet(out), nil
}

// ListWindowPanes returns pane metadata (ID + PID) for all panes in the given
// window. Used to discover teammate panes in agent-team windows.
func (c *Client) ListWindowPanes(target string) ([]PaneInfo, error) {
	cmd := c.tmuxCmd("list-panes", "-t", target, "-F", "#{pane_id}:#{pane_pid}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return parsePaneInfoList(out), nil
}

// WindowExists checks if a window with the given name exists.
func (c *Client) WindowExists(name string) bool {
	windows, err := c.ListWindows()
	if err != nil {
		return false
	}
	for _, w := range windows {
		if w.Name == name {
			return true
		}
	}
	return false
}

// EnsureSession creates the session if it doesn't exist.
func (c *Client) EnsureSession() error {
	if c.SessionExists() {
		return nil
	}
	return c.CreateSession()
}

// SplitWindow creates a vertical split pane in the target window with the
// given cwd. The new pane is created on the right with the specified width
// in columns. If command is non-empty, it is run in the new pane.
func (c *Client) SplitWindow(target string, cols int, cwd, command string) (string, error) {
	args := []string{
		"split-window", "-h",
		"-t", target,
		"-l", fmt.Sprintf("%d", cols),
		"-c", cwd,
		"-P", "-F", "#{pane_id}",
	}
	if command != "" {
		args = append(args, command)
	}
	cmd := c.tmuxCmd(args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("split-window: %s", msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// SplitWindowHorizontal creates a horizontal split (panes stacked vertically)
// below the target pane, with the given working directory.
func (c *Client) SplitWindowHorizontal(target, cwd string) (string, error) {
	args := []string{"split-window", "-v", "-t", target, "-c", cwd, "-P", "-F", "#{pane_id}"}
	cmd := c.tmuxCmd(args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("split-window: %s", msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// BreakPane moves a pane into its own hidden window without switching focus.
func (c *Client) BreakPane(paneID string) error {
	return c.runTmux("break-pane", "-d", "-s", paneID)
}

// GetPaneWindowID returns the tmux window ID (e.g. "@3") that contains the given pane.
func (c *Client) GetPaneWindowID(paneID string) (string, error) {
	cmd := c.tmuxCmd("display-message", "-t", paneID, "-p", "#{window_id}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("get window for pane %s: %s", paneID, msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// PaneID returns the tmux pane ID (e.g. "%7") of the given target.
func (c *Client) PaneID(target string) (string, error) {
	cmd := c.tmuxCmd("display-message", "-t", target, "-p", "#{pane_id}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return "", fmt.Errorf("get pane id for %s: %s", target, msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// SetWindowOption sets a user option on a tmux window. The target can be a
// window ID (@N), window name, or pane ID (%N) — tmux resolves pane targets
// to the containing window.
func (c *Client) SetWindowOption(target, option, value string) error {
	return c.runTmux("set-window-option", "-t", target, option, value)
}

// ConfigureStatusFormat sets the global window-status-format to hide windows
// marked with the @mo_hidden user option (used for terminal drawer tab storage).
// Uses -g because session-level window options are not inherited by windows
// created later (e.g. by break-pane).
func (c *Client) ConfigureStatusFormat() {
	c.runTmux("set-option", "-g",
		"window-status-format", "#{?#{@mo_hidden},,#I:#W#{window_flags} }")
	c.runTmux("set-option", "-g",
		"window-status-current-format", "#{?#{@mo_hidden},,#I:#W#{window_flags}*}")
}

// JoinPaneVertical moves srcPaneID into dstTarget's window, splitting dstTarget
// vertically (new pane below) at 30% height.
func (c *Client) JoinPaneVertical(srcPaneID, dstTarget string) error {
	return c.runTmux("join-pane", "-v", "-l", "30%", "-s", srcPaneID, "-t", dstTarget)
}

// JoinPaneConsolidate moves srcPaneID into dstPaneID's window for hidden storage.
// Uses -d to prevent tmux from switching focus to the hidden window.
func (c *Client) JoinPaneConsolidate(srcPaneID, dstPaneID string) error {
	return c.runTmux("join-pane", "-d", "-s", srcPaneID, "-t", dstPaneID)
}

// KillPane kills a specific pane by its ID.
func (c *Client) KillPane(paneID string) error {
	return c.runTmux("kill-pane", "-t", paneID)
}

// IsPaneAlive checks if a pane exists and its process is still running.
// Returns false for panes that don't exist or whose process has exited
// (e.g. remain-on-exit keeps the pane around but the shell is dead).
func (c *Client) IsPaneAlive(paneID string) bool {
	cmd := c.tmuxCmd("display-message", "-t", paneID, "-p", "#{pane_dead}")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "0"
}

// Popup opens a floating popup terminal in the given directory.
func (c *Client) Popup(cwd, title string) error {
	return c.runTmux("display-popup", "-E", "-d", cwd, "-w", "80%", "-h", "80%", "-T", EscapeFormat(title))
}

// SelectPane focuses a specific pane.
// SetWindowHook sets a window-level tmux hook. For example,
// SetWindowHook("mo:rails", "pane-exited", "kill-window") will kill the
// window when any pane in it exits. Uses -w so the hook is scoped to the
// target window and doesn't collide with hooks on other windows.
func (c *Client) SetWindowHook(target, hookName, command string) {
	c.runTmux("set-hook", "-w", "-t", target, hookName, command)
}

func (c *Client) SelectPane(target string) error {
	return c.runTmux("select-pane", "-t", target)
}

// PaneCommand returns the current command running in a pane.
func (c *Client) PaneCommand(target string) string {
	cmd := c.tmuxCmd("display-message", "-t", target, "-p", "#{pane_current_command}")
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

// SetWindowRemainOnExit configures whether the pane stays visible after
// its process exits. Required for respawn-pane to work.
func (c *Client) SetWindowRemainOnExit(target string, on bool) {
	val := "off"
	if on {
		val = "on"
	}
	c.runTmux("set-window-option", "-t", target, "remain-on-exit", val)
}

// SetSessionHook installs a session-level tmux hook. Unlike SetWindowHook,
// this survives individual window destruction.
func (c *Client) SetSessionHook(hookName, command string) {
	c.runTmux("set-hook", "-t", SessionTarget(c.SessionName), hookName, command)
}

// UnsetSessionHook removes a session-level tmux hook.
func (c *Client) UnsetSessionHook(hookName string) {
	c.runTmux("set-hook", "-u", "-t", SessionTarget(c.SessionName), hookName)
}

// KillServer terminates the tmux server associated with this Client's socket.
// Useful for test cleanup so an isolated -L socket doesn't linger. In
// production the default socket is never killed; mo leaves that to tmux.
func (c *Client) KillServer() error {
	return c.runTmux("kill-server")
}

// CurrentWindowName returns the name of the current tmux window, if any.
// Runs against the default tmux socket — intended for use from an
// mo-in-tmux startup path, not from tests.
func CurrentWindowName() string {
	cmd := exec.Command("tmux", "display-message", "-p", "#{window_name}")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// IsInsideTmux checks if we're running inside a tmux session.
func IsInsideTmux() bool {
	return os.Getenv("TMUX") != ""
}

// CurrentSessionName returns the name of the current tmux session, if any.
func CurrentSessionName() string {
	cmd := exec.Command("tmux", "display-message", "-p", "#{session_name}")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Window represents a tmux window.
type Window struct {
	ID         string // stable tmux window id, e.g. "@3"
	Index      string
	Name       string
	InstanceID string // mo-generated instance ID (from @mo_instance_id window option); empty for pre-refactor windows
	AgentKey   string // coding agent mnemonic key (from @mo_agent window option); empty = Claude (default)
	CWD        string
}
