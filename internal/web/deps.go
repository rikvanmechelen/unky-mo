// Package web serves a read-only HTTP/JSON dashboard over the data mo
// already tracks (session status, worktrees, PRs, tickets, usage), plus a
// chat-style live transcript of a session (tailed from its JSONL file) with
// a prompt box that injects text into the live session via tmux. It never
// touches the hook socket or status.Manager — those are owned exclusively by
// the running main TUI process (apart from the write-only restart message,
// see Restarter) — so session status (used to gate prompt
// submission on the session being idle) comes from the shared state file.
package web

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"github.com/rvanmech/unky-mo/internal/trigger"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rvanmech/unky-mo/internal/bashsnap"
	"github.com/rvanmech/unky-mo/internal/claude"
	"github.com/rvanmech/unky-mo/internal/config"
	moexec "github.com/rvanmech/unky-mo/internal/exec"
	"github.com/rvanmech/unky-mo/internal/gitfiles"
	"github.com/rvanmech/unky-mo/internal/github"
	"github.com/rvanmech/unky-mo/internal/notify"
	"github.com/rvanmech/unky-mo/internal/ops"
	"github.com/rvanmech/unky-mo/internal/project"
	"github.com/rvanmech/unky-mo/internal/review"
	"github.com/rvanmech/unky-mo/internal/state"
	moSync "github.com/rvanmech/unky-mo/internal/sync"
	"github.com/rvanmech/unky-mo/internal/tickets"
	"github.com/rvanmech/unky-mo/internal/tmux"
	"github.com/rvanmech/unky-mo/internal/usage"
)

//go:generate mockgen -destination=mocks/mock_deps.go -package=mock_web github.com/rvanmech/unky-mo/internal/web StateReader,ProjectLister,WorktreeReader,PRClient,TicketSource,PromptSender,SessionHistory,SessionOps,GitFiles,ChangeAnalyzer,CallGrapher,ScopeChecker,Terminals,Shells,ClaudePane,Subagents,SlashCommands,PromptHistory,BashChanges,Restarter,Syncer,TriggerSource

// StateReader reads the shared state file written by the main TUI.
type StateReader interface {
	Read() (*state.StateFile, error)
}

// ProjectLister returns the configured projects.
type ProjectLister interface {
	LoadProjects() ([]project.Project, error)
}

// WorktreeReader reads git worktree/branch info for a project.
type WorktreeReader interface {
	ListBranches(projectPath string) ([]project.Branch, error)
}

// PRClient reads GitHub pull request info for a project.
type PRClient interface {
	ListPRs(projectPath string) ([]github.PullRequest, error)
	GetPRDetail(projectPath string, number int) (*github.PRDetail, error)
}

// TicketSource reads ticket info across all configured providers.
type TicketSource interface {
	MyTickets(ctx context.Context) ([]tickets.Ticket, []tickets.FetchResult)
	Detail(ctx context.Context, providerName, id string) (*tickets.TicketDetail, error)
}

// PromptSender injects a prompt into a live session's tmux pane: one line
// typed literally, multi-line text as a single bracketed paste, or a prompt
// with image attachments (each image path pasted on its own, then the text).
type PromptSender interface {
	SendLiteralText(target, text string) error
	SendPastedText(target, text string) error
	SendPrompt(target, text string, imagePaths []string) error
}

// SessionHistory reads a checkout's past Claude sessions from its JSONL
// transcripts under ~/.claude/projects.
type SessionHistory interface {
	RecentSessions(path string, n int) []claude.RecentSession
	TranscriptExists(path, sessionID string) bool
	// ContextTokens is the session's current context footprint — the same
	// number the TUI sidebar shows next to its 5h bar (usage.SessionTokens).
	ContextTokens(path, sessionID string) int
}

// SessionOps is the subset of internal/ops the web dashboard drives to
// start, resume, replace and stop sessions — the same operations the TUI
// calls, so the web is a full stand-in for it.
type SessionOps interface {
	LiveSessions() ([]claude.Session, error)
	WindowExists(name string) bool
	// ListWindows lists the session's tmux windows with the ids and the
	// @mo_instance_id mo gave the ones it launched.
	ListWindows() ([]tmux.Window, error)
	SwitchToWindow(target string) error
	Launch(p ops.LaunchParams) (*ops.LaunchResult, error)
	LaunchSibling(p ops.SiblingParams) (*ops.LaunchResult, error)
	ParkAndLaunch(p ops.ParkParams) (*ops.LaunchResult, error)
	CreateWorktreeAndLaunch(p ops.WorktreeParams) (*ops.WorktreeResult, error)
	// WorktreeFromRemote creates a worktree for branch at what origin has
	// (ops.WorktreeFromRemote): "continue here" for a branch with no
	// checkout on this machine. warning: the fetch or reset didn't work.
	WorktreeFromRemote(projectPath, branch string) (path, warning string, err error)
	StopSessions(sessions []claude.Session) int
	CleanupWorktree(p ops.CleanupParams) (*ops.CleanupResult, error)
	LiftSessionToWorktree(p ops.LiftParams) (*ops.LiftResult, error)
	IsDirty(path string) (bool, error)
}

// GitFiles reads a checkout's changes, file list and branch for the chat
// view's Files panel and the session nav. dir is always a live session's
// cwd from the state file, never a browser-supplied path.
type GitFiles interface {
	FileReader
	HistoryReader
	ChangeReader
}

// FileReader is a checkout's files: what changed, every file, its branch,
// and one file's working-tree and committed versions, read and saved.
type FileReader interface {
	Changes(dir string) (*gitfiles.Changes, error)
	Tree(dir string) (root string, paths []string, err error)
	Branch(dir string) string
	// ReadFile and ReadHEAD read one file's working-tree and committed
	// versions for the editor tabs. root comes from Tree/Changes and path
	// is one they listed; both re-check that path stays inside root.
	ReadFile(root, path string) (*gitfiles.Content, error)
	ReadHEAD(root, path string) (*gitfiles.Content, error)
	// WriteFile saves an editor tab, only if the file still hashes to
	// baseHash (a *gitfiles.ConflictError otherwise). Same root/path rules.
	WriteFile(root, path, text, baseHash string) (*gitfiles.Content, error)
}

// HistoryReader is the Git log tab's history and the Overview's commit
// selections.
type HistoryReader interface {
	// Log reads the commit graph for the Graph tab (scope is
	// gitfiles.ScopeBranch or ScopeAll).
	Log(dir, scope string) (*gitfiles.Log, error)
	// Commit and CommitFile read one commit and one file it changed, from
	// git's object store. hash must be a full commit id
	// (gitfiles.ErrUnknownCommit otherwise) and path one of the commit's
	// changed files (gitfiles.ErrNotInCommit otherwise).
	Commit(root, hash string) (*gitfiles.CommitDetail, error)
	CommitFile(root, hash, path string) (*gitfiles.CommitFileDiff, error)
	// ResolveSelection checks that hashes (full commit ids) are consecutive
	// commits of the checkout containing dir, and returns the two commits
	// their change lies between (gitfiles.ErrBadSelection,
	// *gitfiles.SelectionError or ErrUnknownCommit otherwise).
	ResolveSelection(dir string, hashes []string) (*gitfiles.Selection, error)
	// OverviewRange reads the change from commit base to commit head: the
	// Overview of selected commits.
	OverviewRange(root, base, head string) (*gitfiles.Overview, error)
	// HeadCommit returns the checkout's root and HEAD's full id
	// (gitfiles.ErrNoCommits in a repo without commits), and
	// OverviewWorktree the change from commit base to the working tree: a
	// selection that includes the uncommitted changes.
	HeadCommit(dir string) (root, head string, err error)
	OverviewWorktree(root, base string) (*gitfiles.Overview, error)
}

// ChangeReader is the Overview's change: from the merge base, at a branch
// or PR that isn't checked out, and one file of it as rows.
type ChangeReader interface {
	// Overview reads the change for the Overview tab (mode is
	// gitfiles.ModeBranch or ModeHead).
	Overview(dir, mode string) (*gitfiles.Overview, error)
	// ReadAt reads one file as committed in rev, a full commit id
	// (gitfiles.ErrUnknownCommit otherwise): the base side of a branch diff.
	ReadAt(root, rev, path string) (*gitfiles.Content, error)
	// ResolveBranch, ResolvePR, OverviewAt and TreeAt serve the reviewer
	// view for a branch that isn't checked out: its head commit (origin's
	// copy, fetched first, when remote), a pull request's head (fetched
	// from origin's refs/pull/<n>/head), its change from the merge base
	// with base (default branch when empty) to that commit, and its files.
	ResolveBranch(root, branch string, remote bool) (string, error)
	ResolvePR(root string, n int, base string) (string, error)
	OverviewAt(root, branch, head, base string) (*gitfiles.Overview, error)
	TreeAt(root, head string) ([]string, error)
	// FetchBase updates origin's copy of an overview's base ("origin/main"):
	// the Overview's "Fetch" when that copy is old.
	FetchBase(root, base string) error
	// Annotate reads one file of o's change as rows of both versions (see
	// gitfiles.Annotate): a file o lists, or an unchanged one read from the
	// new side. path must already be one the caller lists.
	Annotate(o *gitfiles.Overview, path string) (*gitfiles.Annotated, error)
}

// ChangeAnalyzer works out a change's architecture delta (package imports
// that appear or disappear, checked against the repo's layer rules) and
// contract surface, for the Overview tab. o is an overview from GitFiles.
type ChangeAnalyzer interface {
	Analyze(o *gitfiles.Overview) (*review.Analysis, error)
}

// CallGrapher works out a change's function-level view (changed functions,
// the calls they gain and lose, their callers and callees, findings), for
// the Overview tab's Functions view. o is an overview from GitFiles.
type CallGrapher interface {
	Calls(o *gitfiles.Overview) (*review.CallGraph, error)
}

// ScopeChecker asks Claude (headless, no tools) whether each changed file
// fits the ticket and the prompts that changed it — the Overview tab's
// on-demand drift check.
type ScopeChecker interface {
	Check(req review.ScopeRequest) (*review.ScopeResult, error)
}

// Terminals reads and drives a window's drawer terminals for the chat
// view's terminal drawer. Handlers only ever pass pane IDs that List
// returned for the requested window.
type Terminals interface {
	List(w state.ProjectState) ([]ops.Terminal, error)
	Capture(paneID string) (tmux.Screen, error)
	SendLine(paneID, text string) error
	// SendKeys types a live terminal's keystrokes; key Names are already
	// checked against liveKeyNames.
	SendKeys(paneID string, keys []tmux.Key) error
	Paste(paneID, text string) error
	Interrupt(paneID string) error
	// Resize sizes a parked terminal to the browser's view of it (never a
	// terminal shown in the tmux window: that one is the user's layout).
	Resize(paneID string, cols, rows int) error
	New(w state.ProjectState) (string, error)
	// ListHome and NewHome are the home screen's terminals: shells in
	// the home directory, parked in their own session (tmux.HomeTermsSession)
	// and tied to no window.
	// ListHome puts the main TUI's pane first (TUI set) while it runs.
	ListHome() ([]ops.Terminal, error)
	NewHome() (string, error)
	// StartTUI starts the main TUI where `mo` itself would (window 0 of
	// its session), never a second copy; ErrTUIWindowBusy when window 0
	// runs something other than mo or a shell.
	StartTUI() error
	// TUIWindow says which window of mo's session is in front (and the
	// pane the mo tab shows for it), and whether a terminal is attached.
	// FrontTUI selects window 0 (the TUI) again.
	TUIWindow() (ops.TUIWindow, error)
	FrontTUI() error
	Close(paneID string) error
}

// Syncer is session sync (mo sync, internal/sync) for the chat view's
// Sync section: the sessions in the sync repo, pushing one, pulling one.
// Names, paths and session ids always come from the state row or from
// Sessions' own listing, never from the request.
type Syncer interface {
	// Configured: this machine has a sync repo and a key.
	Configured() bool
	// Sessions lists the sync repo's sessions; fetch pulls the repo first
	// (a network call).
	Sessions(fetch bool) ([]moSync.SessionMeta, error)
	// Push and Handoff prune the repo (sync.PushWith) and return what went.
	Push(syncName, checkoutPath, sessionID string) ([]moSync.SessionMeta, error)
	// Handoff pushes the session asking machine `to` (an id) to continue
	// it ("Continue on…"); ClearHandoff drops that request once the target
	// has the session.
	Handoff(syncName, checkoutPath, sessionID, to string) ([]moSync.SessionMeta, error)
	ClearHandoff(syncName, sessionID string) error
	// Remove takes a session out of the sync repo (never a local copy).
	Remove(syncName, sessionID string) error
	// Machines lists the machine records in the sync repo; Register writes
	// this machine's ("Continue on…" lists them).
	Machines() ([]moSync.MachineRecord, error)
	Register(m moSync.MachineRecord) error
	// Pull fetches one listed session into checkoutPath's transcripts;
	// moSync.ErrLocalNewer when the copy here changed after the push.
	Pull(syncName, sessionID, checkoutPath string) error
	// Transcript is the modification time of the local copy of a session
	// of checkoutPath, if there is one.
	Transcript(checkoutPath, sessionID string) (time.Time, bool)
	Hostname() string
}

type realSyncer struct{ dir, machine string }

// NewSyncer is the Syncer over the default sync repo; machine (this
// machine's id) goes into every push, so other machines can name it.
func NewSyncer(machine string) Syncer {
	return realSyncer{dir: moSync.DefaultSyncDir(), machine: machine}
}

func (r realSyncer) Configured() bool { return moSync.IsConfigured(r.dir) }

func (r realSyncer) Sessions(fetch bool) ([]moSync.SessionMeta, error) {
	if fetch {
		return moSync.List(r.dir)
	}
	return moSync.ListLocal(r.dir)
}

func (r realSyncer) Push(syncName, checkoutPath, sessionID string) ([]moSync.SessionMeta, error) {
	res, err := moSync.PushWith(syncName, checkoutPath, r.dir, sessionID, moSync.PushOptions{Machine: r.machine})
	return res.Pruned, err
}

func (r realSyncer) Handoff(syncName, checkoutPath, sessionID, to string) ([]moSync.SessionMeta, error) {
	res, err := moSync.PushWith(syncName, checkoutPath, r.dir, sessionID, moSync.PushOptions{Machine: r.machine, HandoffTo: to})
	return res.Pruned, err
}

func (r realSyncer) Machines() ([]moSync.MachineRecord, error) {
	return moSync.ListMachines(r.dir)
}

func (r realSyncer) Register(m moSync.MachineRecord) error {
	return moSync.RegisterMachine(r.dir, m)
}

func (r realSyncer) Remove(syncName, sessionID string) error {
	return moSync.Remove(r.dir, syncName, sessionID)
}

func (r realSyncer) ClearHandoff(syncName, sessionID string) error {
	return moSync.ClearHandoff(r.dir, syncName, sessionID)
}

func (r realSyncer) Pull(syncName, sessionID, checkoutPath string) error {
	_, err := moSync.PullSession(r.dir, syncName, sessionID, checkoutPath)
	return err
}

func (r realSyncer) Transcript(checkoutPath, sessionID string) (time.Time, bool) {
	info, err := os.Stat(filepath.Join(claude.ProjectsDirForPath(checkoutPath), sessionID+".jsonl"))
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

func (r realSyncer) Hostname() string {
	h, _ := os.Hostname()
	return h
}

// Shells lists Claude's running Bash-tool shells for a session and reads
// their output files (the sidebar's "Shells" section). Handlers only Tail
// an OutputFile that List returned for the requested session.
type Shells interface {
	List(sessionID string) ([]claude.ActiveShell, error)
	Tail(path string, maxBytes int) (text string, truncated bool, err error)
}

// ClaudePane reads the visible screen of a session's Claude pane, for the
// chat view's copy of Claude Code's spinner line and permission mode, and
// presses shift+tab there to cycle the mode. SendKeys drives an
// AskUserQuestion dialog there (answer.go). target is always built from
// the state file, never from the request.
type ClaudePane interface {
	Capture(target string) (string, error)
	// CaptureStyled is Capture with SGR colours, for the slash-command
	// menus' active tab (see parseMenu) and the message box's faint
	// suggestions (see parseInputBox).
	CaptureStyled(target string) (string, error)
	CycleMode(target string) error
	SendKeys(target string, keys []tmux.Key) error
}

// Subagents lists the agents a session spawned with the Agent tool (see
// claude.SubagentReader). path and sessionID always come from the state
// file's row for the requested window.
type Subagents interface {
	List(path, sessionID string) ([]claude.Subagent, error)
}

// SlashCommands lists what "/" completes to in a session's prompt box (see
// claude.SlashCommands). path and sessionID always come from the state
// file's row for the requested window.
type SlashCommands interface {
	List(path, sessionID string) []claude.SlashCommand
}

type realSlashCommands struct{}

func NewSlashCommands() SlashCommands { return realSlashCommands{} }

func (realSlashCommands) List(path, sessionID string) []claude.SlashCommand {
	return claude.SlashCommands(path, sessionID)
}

// PromptHistory lists the prompts typed in a checkout, newest first, for
// the composer's up arrow (see claude.PromptHistory). path and sessionID
// always come from the state file's row for the requested window.
type PromptHistory interface {
	List(path, sessionID string) []string
}

type realPromptHistory struct{}

func NewPromptHistory() PromptHistory { return realPromptHistory{} }

func (realPromptHistory) List(path, sessionID string) []string {
	return claude.PromptHistory(claude.HistoryFile(), path, sessionID)
}

// BashChanges reads what a session's Bash calls changed in its checkout,
// from the snapshots `mo snapshot` takes around each call (internal/bashsnap).
// sessionID always comes from the state file's row for the requested window.
type BashChanges interface {
	// List returns the calls that changed something, by tool use id.
	List(ctx context.Context, sessionID string) (map[string]bashsnap.Change, error)
	// Diff reads one call's change; bashsnap.ErrNoRecord when it has none.
	Diff(ctx context.Context, sessionID, toolUseID string) (root string, d *bashsnap.Diff, err error)
}

// Deps bundles the data sources a Server reads from.
type Deps struct {
	State     StateReader
	Projects  ProjectLister
	Worktrees WorktreeReader
	PRs       PRClient
	Tickets   TicketSource
	Prompts   PromptSender
	History   SessionHistory
	Sessions  SessionOps
	Git       GitFiles
	Review    ChangeAnalyzer
	Calls     CallGrapher
	Scope     ScopeChecker
	Terminals Terminals
	Shells    Shells
	// ClaudePane reads Claude's own pane (spinner line, permission mode)
	// and cycles its permission mode.
	ClaudePane ClaudePane
	Subagents  Subagents
	// Commands feeds the composer's "/" completion.
	Commands SlashCommands
	// Prompts typed before, for the composer's up arrow.
	PromptHistory PromptHistory
	// BashDiffs shows what each Bash call changed; nil when snapshots are off.
	BashDiffs BashChanges
	Restarter Restarter
	// Sync: the chat view's Sync section (nil: hidden, the routes 404).
	Sync Syncer
	// Attachments holds files uploaded from the composer until the prompt
	// that references them is sent.
	Attachments *AttachmentStore
	// Agents is the configured [[agent]] list. Launches only ever run a
	// command from here — the browser picks an agent by key, never sends a
	// command itself.
	Agents []config.AgentConfig
	// CA is the local CA the server cert is signed by, handed out at
	// /ca.crt so other devices can trust it. nil when TLS is off or the
	// cert comes from [web] cert_file.
	CA *x509.Certificate
	// Push sends Web Push notifications; nil with [web] disable_push.
	Push *PushService
	// Hub identifies this machine to the installed app; nil leaves the
	// hub routes out.
	Hub *HubInfo
	// Login is the `mo web auth set` login and Devices the devices paired
	// with it; both nil without a login (no pairing then).
	Login   *Credentials
	Devices *DeviceStore
	// Triggers are the configured [[trigger]]s, and TriggerStore their
	// seen ids and log; RunTriggers does nothing without a store.
	Triggers     []Trigger
	TriggerStore *trigger.Store
}

// Restarter asks the running TUI to restart itself, every sidebar and this
// web server (what ctrl+alt+r does). It's the one thing the web sends to the
// hook socket: a write-only control message, never a status read.
type Restarter interface {
	Restart() error
}

type socketRestarter struct{ socketPath string }

// NewRestarter sends notify.NotifyRestart to the TUI's socket.
func NewRestarter(socketPath string) Restarter { return socketRestarter{socketPath: socketPath} }

func (r socketRestarter) Restart() error { return notify.SendRestart(r.socketPath) }

// realStateReader wraps state.Read for production use.
type realStateReader struct{ path string }

func NewStateReader(path string) StateReader { return realStateReader{path: path} }

func (r realStateReader) Read() (*state.StateFile, error) { return state.Read(r.path) }

// realProjectLister wraps config.Config.LoadProjects for production use.
type realProjectLister struct {
	load func() ([]project.Project, error)
}

// NewProjectLister wraps the given load func (typically cfg.LoadProjects) as
// a ProjectLister.
func NewProjectLister(load func() ([]project.Project, error)) ProjectLister {
	return realProjectLister{load: load}
}

func (r realProjectLister) LoadProjects() ([]project.Project, error) { return r.load() }

// realWorktreeReader wraps internal/project's package-level functions.
type realWorktreeReader struct{}

func NewWorktreeReader() WorktreeReader { return realWorktreeReader{} }

func (realWorktreeReader) ListBranches(projectPath string) ([]project.Branch, error) {
	return project.ListBranches(projectPath)
}

// realPRClient wraps a github.Client for production use.
type realPRClient struct{ client *github.Client }

func NewPRClient(client *github.Client) PRClient { return realPRClient{client: client} }

func (r realPRClient) ListPRs(projectPath string) ([]github.PullRequest, error) {
	return r.client.ListPRs(projectPath)
}

func (r realPRClient) GetPRDetail(projectPath string, number int) (*github.PRDetail, error) {
	return r.client.GetPRDetail(projectPath, number)
}

// realTicketSource wraps a fixed set of ticket providers.
type realTicketSource struct{ providers []tickets.Provider }

func NewTicketSource(providers []tickets.Provider) TicketSource {
	return realTicketSource{providers: providers}
}

func (r realTicketSource) MyTickets(ctx context.Context) ([]tickets.Ticket, []tickets.FetchResult) {
	return tickets.FetchAll(ctx, r.providers)
}

func (r realTicketSource) Detail(ctx context.Context, providerName, id string) (*tickets.TicketDetail, error) {
	for _, p := range r.providers {
		if p.Name() == providerName {
			return p.Detail(ctx, id)
		}
	}
	return nil, errUnknownProvider(providerName)
}

// realPromptSender wraps a *tmux.Client for production use.
type realPromptSender struct{ client *tmux.Client }

func NewPromptSender(client *tmux.Client) PromptSender { return realPromptSender{client: client} }

func (r realPromptSender) SendLiteralText(target, text string) error {
	return r.client.SendLiteralText(target, text)
}

func (r realPromptSender) SendPastedText(target, text string) error {
	return r.client.SendPastedText(target, text)
}

func (r realPromptSender) SendPrompt(target, text string, imagePaths []string) error {
	return r.client.SendPrompt(target, text, imagePaths)
}

// realSessionHistory wraps internal/claude's transcript readers.
type realSessionHistory struct{}

func NewSessionHistory() SessionHistory { return realSessionHistory{} }

func (realSessionHistory) RecentSessions(path string, n int) []claude.RecentSession {
	return claude.RecentSessions(path, n)
}

func (realSessionHistory) TranscriptExists(path, sessionID string) bool {
	_, err := os.Stat(filepath.Join(claude.ProjectsDirForPath(path), sessionID+".jsonl"))
	return err == nil
}

func (realSessionHistory) ContextTokens(path, sessionID string) int {
	return usage.SessionTokens(filepath.Join(claude.ProjectsDirForPath(path), sessionID+".jsonl"))
}

// realSessionOps adapts an *ops.Context to SessionOps.
type realSessionOps struct{ ctx *ops.Context }

func NewSessionOps(ctx *ops.Context) SessionOps { return realSessionOps{ctx: ctx} }

func (r realSessionOps) LiveSessions() ([]claude.Session, error) { return r.ctx.Claude.LiveSessions() }
func (r realSessionOps) WindowExists(name string) bool           { return r.ctx.Tmux.WindowExists(name) }
func (r realSessionOps) ListWindows() ([]tmux.Window, error)     { return r.ctx.Tmux.ListWindows() }
func (r realSessionOps) SwitchToWindow(target string) error      { return r.ctx.Tmux.SwitchToWindow(target) }

func (r realSessionOps) Launch(p ops.LaunchParams) (*ops.LaunchResult, error) {
	return ops.LaunchSession(r.ctx, p)
}

func (r realSessionOps) LaunchSibling(p ops.SiblingParams) (*ops.LaunchResult, error) {
	return ops.LaunchSibling(r.ctx, p)
}

func (r realSessionOps) ParkAndLaunch(p ops.ParkParams) (*ops.LaunchResult, error) {
	return ops.ParkAndLaunch(r.ctx, p)
}

func (r realSessionOps) CreateWorktreeAndLaunch(p ops.WorktreeParams) (*ops.WorktreeResult, error) {
	return ops.CreateWorktreeAndLaunch(r.ctx, p)
}

func (r realSessionOps) WorktreeFromRemote(projectPath, branch string) (string, string, error) {
	return ops.WorktreeFromRemote(r.ctx, projectPath, branch)
}

func (r realSessionOps) StopSessions(sessions []claude.Session) int {
	return ops.StopSessions(r.ctx, sessions)
}

func (r realSessionOps) CleanupWorktree(p ops.CleanupParams) (*ops.CleanupResult, error) {
	return ops.CleanupWorktree(r.ctx, p)
}

func (r realSessionOps) LiftSessionToWorktree(p ops.LiftParams) (*ops.LiftResult, error) {
	return ops.LiftSessionToWorktree(r.ctx, p)
}

func (realSessionOps) IsDirty(path string) (bool, error) { return project.IsDirty(path) }

type errUnknownProvider string

func (e errUnknownProvider) Error() string { return "unknown ticket provider: " + string(e) }

// realAnalyzer runs review.Analyze against the real git binary.
type realAnalyzer struct{ cmd moexec.Commander }

func NewChangeAnalyzer(cmd moexec.Commander) ChangeAnalyzer { return realAnalyzer{cmd: cmd} }

// analysisTimeout bounds one architecture analysis: it reads every changed
// file and the unchanged files of the units they touch (cached by blob
// after the first time).
const analysisTimeout = 30 * time.Second

func (a realAnalyzer) Analyze(o *gitfiles.Overview) (*review.Analysis, error) {
	ctx, cancel := context.WithTimeout(context.Background(), analysisTimeout)
	defer cancel()
	return review.Analyze(ctx, a.cmd, o)
}

// realCallGrapher runs review.Calls against the real git binary.
type realCallGrapher struct{ cmd moexec.Commander }

func NewCallGrapher(cmd moexec.Commander) CallGrapher { return realCallGrapher{cmd: cmd} }

// callTimeout bounds one call graph: it type-checks (Go) or scans the
// changed code and everything that could call it.
const callTimeout = 20 * time.Second

func (c realCallGrapher) Calls(o *gitfiles.Overview) (*review.CallGraph, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	return review.Calls(ctx, c.cmd, o)
}

// realScopeChecker runs review.CheckScope with the real claude binary.
type realScopeChecker struct{ cmd moexec.Commander }

func NewScopeChecker(cmd moexec.Commander) ScopeChecker { return realScopeChecker{cmd: cmd} }

// scopeTimeout bounds one scope check; claude usually answers in well
// under a minute.
const scopeTimeout = 3 * time.Minute

func (c realScopeChecker) Check(req review.ScopeRequest) (*review.ScopeResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), scopeTimeout)
	defer cancel()
	return review.CheckScope(ctx, c.cmd, req)
}

// realGitFiles runs gitfiles against the real git binary.
type realGitFiles struct{ cmd moexec.Commander }

func NewGitFiles(cmd moexec.Commander) GitFiles { return realGitFiles{cmd: cmd} }

// gitTimeout bounds one panel refresh so a wedged git (e.g. a lock held by
// another process) can't pile up requests.
const gitTimeout = 10 * time.Second

func (g realGitFiles) Changes(dir string) (*gitfiles.Changes, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.GetChanges(ctx, g.cmd, dir)
}

func (g realGitFiles) Tree(dir string) (string, []string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.Tree(ctx, g.cmd, dir)
}

func (g realGitFiles) ReadFile(root, path string) (*gitfiles.Content, error) {
	return gitfiles.ReadFile(root, path)
}

func (g realGitFiles) WriteFile(root, path, text, baseHash string) (*gitfiles.Content, error) {
	return gitfiles.WriteFile(root, path, text, baseHash)
}

func (g realGitFiles) ReadHEAD(root, path string) (*gitfiles.Content, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.ReadHEAD(ctx, g.cmd, root, path)
}

func (g realGitFiles) Log(dir, scope string) (*gitfiles.Log, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.GetLog(ctx, g.cmd, dir, scope)
}

func (g realGitFiles) Commit(root, hash string) (*gitfiles.CommitDetail, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.GetCommit(ctx, g.cmd, root, hash)
}

func (g realGitFiles) CommitFile(root, hash, path string) (*gitfiles.CommitFileDiff, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.GetCommitFile(ctx, g.cmd, root, hash, path)
}

func (g realGitFiles) Overview(dir, mode string) (*gitfiles.Overview, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.GetOverview(ctx, g.cmd, dir, mode)
}

func (g realGitFiles) ReadAt(root, rev, path string) (*gitfiles.Content, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.ReadAt(ctx, g.cmd, root, rev, path)
}

// fetchTimeout bounds the git fetch of a PR branch.
const fetchTimeout = time.Minute

func (g realGitFiles) ResolveBranch(root, branch string, remote bool) (string, error) {
	timeout := gitTimeout
	if remote {
		timeout = fetchTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return gitfiles.ResolveBranch(ctx, g.cmd, root, branch, remote)
}

func (g realGitFiles) ResolvePR(root string, n int, base string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	return gitfiles.ResolvePR(ctx, g.cmd, root, n, base)
}

func (g realGitFiles) OverviewAt(root, branch, head, base string) (*gitfiles.Overview, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.GetOverviewAt(ctx, g.cmd, root, branch, head, base)
}

func (g realGitFiles) ResolveSelection(dir string, hashes []string) (*gitfiles.Selection, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.ResolveSelection(ctx, g.cmd, dir, hashes)
}

func (g realGitFiles) OverviewRange(root, base, head string) (*gitfiles.Overview, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.GetOverviewRange(ctx, g.cmd, root, base, head)
}

func (g realGitFiles) HeadCommit(dir string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.HeadCommit(ctx, g.cmd, dir)
}

func (g realGitFiles) OverviewWorktree(root, base string) (*gitfiles.Overview, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.GetOverviewWorktree(ctx, g.cmd, root, base)
}

func (g realGitFiles) Annotate(o *gitfiles.Overview, path string) (*gitfiles.Annotated, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.Annotate(ctx, g.cmd, o, path)
}

func (g realGitFiles) FetchBase(root, base string) error {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	return gitfiles.FetchBase(ctx, g.cmd, root, base)
}

func (g realGitFiles) TreeAt(root, head string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.TreeAt(ctx, g.cmd, root, head)
}

func (g realGitFiles) Branch(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	return gitfiles.CurrentBranch(ctx, g.cmd, dir)
}

// realTerminals finds and drives drawer terminals through tmux. socketPath
// is the main TUI's hook socket: it answering is what says the TUI runs.
type realTerminals struct {
	client     *tmux.Client
	socketPath string
}

func NewTerminals(client *tmux.Client, socketPath string) Terminals {
	return realTerminals{client: client, socketPath: socketPath}
}

// isTUIPane: window 0 (running command) is the main TUI's pane. It runs
// mo itself, or a shell while the TUI's hook socket answers: started
// through a shell that doesn't exec (`fish -c mo`), tmux reports the shell.
func isTUIPane(command string, answering bool) bool {
	return command == "mo" || (answering && tuiShells[strings.TrimPrefix(command, "-")])
}

// terminalScrollback is how many lines of history the output view shows.
const terminalScrollback = 200

// List returns the window's terminals: the one shown in its drawer (named
// by the sidebar's @mo_drawer_pane option, if it's really in the window)
// first, then every pane parked in its mo-terms session.
func (r realTerminals) List(w state.ProjectState) ([]ops.Terminal, error) {
	var out []ops.Terminal
	seen := map[string]bool{}
	if id := r.client.WindowOption(w.WindowID, tmux.DrawerPaneOption); id != "" {
		if panes, err := r.client.ListWindowPanes(w.WindowID); err == nil {
			for i, p := range panes {
				// Pane .0 is Claude's: never a terminal, whatever the option
				// says (it's only a window option, and anything can set one).
				if p.ID != id || i == 0 {
					continue
				}
				if d, err := r.client.PaneDetails(id); err == nil {
					out = append(out, ops.Terminal{ID: d.ID, Command: d.Command, Cwd: d.Cwd, Visible: true})
					seen[id] = true
				}
			}
		}
	}
	session := ops.TermSessionName(w.InstanceID, w.WindowID, w.WindowName)
	if r.client.SessionExistsNamed(session) {
		panes, err := r.client.ListSessionPanes(session)
		if err != nil {
			return nil, err
		}
		for _, p := range panes {
			if !seen[p.ID] {
				out = append(out, ops.Terminal{ID: p.ID, Command: p.Command, Cwd: p.Cwd})
				seen[p.ID] = true
			}
		}
	}
	return out, nil
}

func (r realTerminals) Capture(paneID string) (tmux.Screen, error) {
	return r.client.CaptureScreen(paneID, terminalScrollback)
}

func (r realTerminals) SendKeys(paneID string, keys []tmux.Key) error {
	return r.client.SendKeySequence(paneID, keys)
}

func (r realTerminals) Paste(paneID, text string) error {
	return r.client.PasteText(paneID, text)
}

// SendLine types text literally (no tmux key-name interpretation) and
// presses Enter; an empty line just presses Enter.
func (r realTerminals) SendLine(paneID, text string) error {
	if text == "" {
		return r.client.SendRawKeys(paneID, "Enter")
	}
	return r.client.SendLiteralText(paneID, text)
}

// Close kills the terminal's pane (the sidebar's `x`). The sidebar drops
// it on its next refresh.
func (r realTerminals) Close(paneID string) error {
	return r.client.KillPane(paneID)
}

func (r realTerminals) Resize(paneID string, cols, rows int) error {
	return r.client.ResizeParkedPane(paneID, cols, rows)
}

func (r realTerminals) Interrupt(paneID string) error {
	return r.client.SendRawKeys(paneID, "C-c")
}

// New opens a terminal parked in the window's mo-terms session — never in
// the visible window, so the user's tmux layout doesn't change. The
// sidebar adopts it on its next refresh. Creating the session yields its
// first shell, which is the new terminal.
func (r realTerminals) New(w state.ProjectState) (string, error) {
	session := ops.TermSessionName(w.InstanceID, w.WindowID, w.WindowName)
	ghost, err := ops.EnsureTermSession(r.client, session, w.Path)
	if err != nil {
		return "", err
	}
	if ghost != "" {
		return ghost, nil
	}
	return r.client.NewWindowInSession(session, w.Path)
}

// ListHome returns the main TUI's pane while it runs, then every pane in
// the home terminals' session.
func (r realTerminals) ListHome() ([]ops.Terminal, error) {
	var out []ops.Terminal
	if p, attached, err := r.client.TUIPane(r.client.SessionName); err == nil && isTUIPane(p.Command, notify.Answering(r.socketPath)) {
		out = append(out, ops.Terminal{ID: p.ID, Command: p.Command, Cwd: p.Cwd, Visible: attached, TUI: true})
	}
	if !r.client.SessionExistsNamed(tmux.HomeTermsSession) {
		return out, nil
	}
	panes, err := r.client.ListSessionPanes(tmux.HomeTermsSession)
	if err != nil {
		return nil, err
	}
	for _, p := range panes {
		out = append(out, ops.Terminal{ID: p.ID, Command: p.Command, Cwd: p.Cwd})
	}
	return out, nil
}

// TUIWindow reads mo's session's window in front.
func (r realTerminals) TUIWindow() (ops.TUIWindow, error) {
	a, err := r.client.ActiveWindow(r.client.SessionName)
	if err != nil {
		return ops.TUIWindow{}, err
	}
	return ops.TUIWindow{Active: a.ID, Name: a.Name, Pane: a.Pane, Away: a.Index != 0, Attached: a.Attached}, nil
}

// FrontTUI selects window 0 of mo's session.
func (r realTerminals) FrontTUI() error {
	return r.client.SelectWindowIndex(r.client.SessionName, 0)
}

// NewHome opens a shell in the home directory, in the home terminals'
// session (created with the same settings as a window's mo-terms session,
// so the first shell is the new terminal).
func (r realTerminals) NewHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	ghost, err := ops.EnsureTermSession(r.client, tmux.HomeTermsSession, home)
	if err != nil {
		return "", err
	}
	if ghost != "" {
		return ghost, nil
	}
	return r.client.NewWindowInSession(tmux.HomeTermsSession, home)
}

// ErrTUIWindowBusy: window 0 of mo's session runs something that is
// neither mo nor a shell, so there's nowhere safe to start the TUI.
var ErrTUIWindowBusy = errors.New("window 0 is busy")

// tuiShells are the shells StartTUI types the mo binary into, as `mo`
// does when it finds the TUI's window showing a shell.
var tuiShells = map[string]bool{"sh": true, "bash": true, "zsh": true, "fish": true, "dash": true, "ksh": true, "tcsh": true, "csh": true}

// tuiStart is what StartTUI does about window 0 of mo's session.
type tuiStart int

const (
	tuiStartWindow    tuiStart = iota // no window 0 (or session): create it running mo
	tuiStartRunning                   // the TUI is already running: nothing to do
	tuiStartType                      // a shell: type the mo binary into it
	tuiStartBusy                      // something else: refuse
	tuiStartElsewhere                 // the TUI runs, but not in window 0: refuse
)

// planTUIStart decides from window 0's current command (found=false: no
// window 0) and whether the TUI runs (its hook socket answers). Never a
// second TUI, and never typing into a running one: under `fish -c mo`
// window 0 reports "fish", and typing there would hand the TUI the
// binary's path as keystrokes.
func planTUIStart(command string, found, running bool) tuiStart {
	switch {
	case found && isTUIPane(command, running):
		return tuiStartRunning
	case running:
		return tuiStartElsewhere
	case !found:
		return tuiStartWindow
	case tuiShells[strings.TrimPrefix(command, "-")]:
		return tuiStartType
	default:
		return tuiStartBusy
	}
}

// StartTUI starts the main TUI like `mo` run from a terminal would
// (launchInTmux): a window 0 showing a shell gets the binary typed into
// it, a missing window 0 (or session) is created running it. A running
// TUI is left alone: a second one would take over the hook socket.
func (r realTerminals) StartTUI() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	session := r.client.SessionName
	p, _, findErr := r.client.TUIPane(session)
	switch planTUIStart(p.Command, findErr == nil, notify.Answering(r.socketPath)) {
	case tuiStartRunning:
		return nil
	case tuiStartBusy:
		return fmt.Errorf("%w: it runs %s; start mo there yourself", ErrTUIWindowBusy, p.Command)
	case tuiStartElsewhere:
		return fmt.Errorf("%w: mo is running, but not in window 0 of tmux session %q", ErrTUIWindowBusy, session)
	case tuiStartType:
		err = r.client.SendLiteralText(p.ID, ops.ShellQuote(self))
	default:
		err = r.client.StartTUIWindow(session, ops.ShellQuote(self))
	}
	if err != nil {
		return err
	}
	r.client.EnableMouse()
	r.client.ConfigureStatusFormat()
	return nil
}

// realClaudePane captures Claude's pane through tmux.
type realClaudePane struct{ client *tmux.Client }

func NewClaudePane(client *tmux.Client) ClaudePane { return realClaudePane{client: client} }

// Capture returns just the visible screen (no scrollback): the spinner is
// always drawn there, right above the prompt box.
func (r realClaudePane) Capture(target string) (string, error) {
	return r.client.CapturePane(target, 0)
}

// CaptureStyled returns the visible screen with its colours.
func (r realClaudePane) CaptureStyled(target string) (string, error) {
	return r.client.CapturePaneStyled(target, 0)
}

// CycleMode presses shift+tab, Claude Code's permission-mode cycle key.
func (r realClaudePane) CycleMode(target string) error {
	return r.client.SendRawKeys(target, "BTab")
}

// SendKeys types keys into Claude's pane: Text literally, Names as tmux
// key names (answer.go only uses a fixed few).
func (r realClaudePane) SendKeys(target string, keys []tmux.Key) error {
	return r.client.SendKeySequence(target, keys)
}

// realShells finds shells via ps/lsof (claude.ActiveShells) for the live
// Claude process running sessionID.
type realShells struct{}

func NewShells() Shells { return realShells{} }

func (realShells) List(sessionID string) ([]claude.ActiveShell, error) {
	sessions, err := claude.LiveSessions()
	if err != nil {
		return nil, err
	}
	for _, s := range sessions {
		if s.SessionID == sessionID {
			return claude.ActiveShells(s.PID), nil
		}
	}
	return nil, nil
}

// Tail returns up to maxBytes from the end of path, starting at a line
// boundary when it had to cut.
func (realShells) Tail(path string, maxBytes int) (string, bool, error) {
	return tailFile(path, maxBytes)
}

func tailFile(path string, maxBytes int) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	size := info.Size()
	if size <= int64(maxBytes) {
		data, err := io.ReadAll(f)
		return string(data), false, err
	}
	buf := make([]byte, maxBytes)
	if _, err := f.ReadAt(buf, size-int64(maxBytes)); err != nil && !errors.Is(err, io.EOF) {
		return "", false, err
	}
	if i := bytes.IndexByte(buf, '\n'); i >= 0 {
		buf = buf[i+1:]
	}
	return string(buf), true, nil
}
