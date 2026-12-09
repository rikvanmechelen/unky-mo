package config

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/BurntSushi/toml"
	"github.com/rvanmech/unky-mo/internal/project"
)

const defaultTmuxSession = "mo"
const defaultTicketsRefreshSeconds = 300
const defaultTicketsPerBucketLimit = 5

type Config struct {
	WorkspaceDirs []string          `toml:"workspace_dirs"`
	TmuxSession   string            `toml:"tmux_session"`
	SocketPath    string            `toml:"socket_path,omitempty"`
	StateFilePath string            `toml:"state_file_path,omitempty"`
	ScanOnStartup bool              `toml:"scan_on_startup"`
	NotifySound   bool              `toml:"notify_sound"`
	Projects      []project.Project `toml:"project"`
	Tickets       TicketsConfig     `toml:"tickets"`
	Agents        []AgentConfig     `toml:"agent"`
	Web           WebConfig         `toml:"web"`
	Sync          SyncConfig        `toml:"sync"`
	// Triggers are outside events that start sessions (mo web pulls them).
	Triggers []TriggerConfig `toml:"trigger,omitempty"`
}

// SyncConfig bounds what mo sync keeps in the sync repo: every push prunes
// (internal/sync). Unset means the default; 0 turns a limit off.
type SyncConfig struct {
	Keep   *int `toml:"keep_per_checkout"` // sessions per checkout, newest first (default 10)
	MaxAge *int `toml:"max_age_days"`      // drop sessions pushed longer ago (default 90)
}

// KeepPerCheckout is keep_per_checkout, 10 when unset.
func (s SyncConfig) KeepPerCheckout() int {
	if s.Keep == nil {
		return 10
	}
	return *s.Keep
}

// MaxAgeDays is max_age_days, 90 when unset.
func (s SyncConfig) MaxAgeDays() int {
	if s.MaxAge == nil {
		return 90
	}
	return *s.MaxAge
}

const defaultWebAddr = ":7890"

// WebConfig controls the `mo web` dashboard the main TUI starts in the
// background (detached mo-web tmux session). Set Disabled = true to stop the
// TUI from starting it; `mo web` can still be run by hand.
type WebConfig struct {
	Disabled bool   `toml:"disabled"`
	Addr     string `toml:"addr"` // default ":7890" — all interfaces (localhost + LAN)
	// mo web serves HTTPS by default, with a cert signed by a local CA it
	// creates in <config dir>/tls. DisableTLS serves plain HTTP instead.
	DisableTLS bool `toml:"disable_tls"`
	// CertFile/KeyFile use your own cert (e.g. from mkcert or `tailscale
	// cert`) instead of the generated one. Set both or neither.
	CertFile string `toml:"cert_file"`
	KeyFile  string `toml:"key_file"`
	// DisableBashDiffs leaves out the hooks that snapshot the checkout
	// around each Bash call (`mo snapshot`), so the chat view shows no diff
	// for what a command changed.
	DisableBashDiffs bool `toml:"disable_bash_diffs"`
	// DisablePush turns off Web Push notifications (the phone/desktop
	// notifications when a session needs input or is done).
	DisablePush bool `toml:"disable_push"`
	// ExtraHosts are more names (or IPs) this machine is reachable at, e.g.
	// a VPN's DNS name: they go into the generated cert and the addresses
	// the installed app learns.
	ExtraHosts []string `toml:"extra_hosts"`
	// TrustedProxies are reverse proxies in front of mo web (addresses or
	// CIDRs, e.g. a Cloud Run proxy's subnet). A request from one has its
	// failed logins counted against the client X-Forwarded-For names, not
	// against the proxy (which every client would share).
	TrustedProxies []string `toml:"trusted_proxies"`
	// IAPAudience turns on checking Google IAP's signed header on every
	// request (all but loopback ones): "/projects/<number>/locations/
	// <region>/services/<service>" for IAP on Cloud Run. IAPEmails are the
	// accounts allowed in (required with it). IAPLogin lets a request IAP
	// signed stand in for mo's own login.
	IAPAudience string   `toml:"iap_audience"`
	IAPEmails   []string `toml:"iap_emails"`
	IAPLogin    bool     `toml:"iap_login"`
	// Name is what the app and the pages call this machine (default: the
	// hostname). Badge is a short label next to it, e.g. "read-only", in
	// BadgeColor: gray (default), blue, green, yellow, red or purple.
	Name       string `toml:"name"`
	Badge      string `toml:"badge"`
	BadgeColor string `toml:"badge_color"`
}

// ListenAddr returns Addr, or the default when unset. A method rather than a
// Load() default so it also applies when no config file exists.
func (w WebConfig) ListenAddr() string {
	if w.Addr == "" {
		return defaultWebAddr
	}
	return w.Addr
}

// AgentConfig describes a coding agent that can be launched in a tmux pane.
type AgentConfig struct {
	Name      string `toml:"name"`
	Key       string `toml:"key"`        // single mnemonic char for the picker menu
	Cmd       string `toml:"cmd"`        // shell command to exec (e.g. "claude", "gemini")
	ResumeCmd string `toml:"resume_cmd"` // optional resume command prefix (e.g. "claude --resume")
	Default   bool   `toml:"default"`    // at most one; used by bare enter
}

// DefaultAgents returns the built-in agent list used when no [[agent]] blocks
// are configured. Currently just Claude.
func DefaultAgents() []AgentConfig {
	return []AgentConfig{
		{Name: "Claude", Key: "c", Cmd: "claude", ResumeCmd: "claude --resume", Default: true},
	}
}

// DefaultAgent returns the agent marked Default, or the first agent if none
// is marked. Returns nil only when Agents is empty.
func (c *Config) DefaultAgent() *AgentConfig {
	for i := range c.Agents {
		if c.Agents[i].Default {
			return &c.Agents[i]
		}
	}
	if len(c.Agents) > 0 {
		return &c.Agents[0]
	}
	return nil
}

// AgentByKey looks up a configured agent by its mnemonic key. Returns nil if
// no agent has the given key.
func (c *Config) AgentByKey(key string) *AgentConfig {
	for i := range c.Agents {
		if c.Agents[i].Key == key {
			return &c.Agents[i]
		}
	}
	return nil
}

// AddAgent appends a new agent to the config. Returns an error if the key or
// name is already in use, or if required fields are empty.
func (c *Config) AddAgent(a AgentConfig) error {
	if a.Name == "" {
		return fmt.Errorf("agent name is required")
	}
	if a.Key == "" {
		return fmt.Errorf("agent key is required")
	}
	if a.Cmd == "" {
		return fmt.Errorf("agent cmd is required")
	}
	for _, existing := range c.Agents {
		if existing.Key == a.Key {
			return fmt.Errorf("agent key %q already in use by %q", a.Key, existing.Name)
		}
		if existing.Name == a.Name {
			return fmt.Errorf("agent name %q already exists", a.Name)
		}
	}
	c.Agents = append(c.Agents, a)
	return nil
}

// RemoveAgent removes the agent with the given key. Refuses to remove the
// last remaining agent.
func (c *Config) RemoveAgent(key string) error {
	if len(c.Agents) <= 1 {
		return fmt.Errorf("cannot remove the last agent")
	}
	for i, a := range c.Agents {
		if a.Key == key {
			c.Agents = append(c.Agents[:i], c.Agents[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("no agent with key %q", key)
}

// SetDefaultAgent marks the agent with the given key as default and clears
// the flag on all others.
func (c *Config) SetDefaultAgent(key string) error {
	found := false
	for i := range c.Agents {
		if c.Agents[i].Key == key {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("no agent with key %q", key)
	}
	for i := range c.Agents {
		c.Agents[i].Default = c.Agents[i].Key == key
	}
	return nil
}

// TicketsConfig controls the dashboard tickets panel. Nested providers are
// arrays so multiple Jira (or future Linear / GitHub) instances can coexist.
// The panel is shown automatically whenever a token or instance is present;
// set Disabled = true to hide it even when credentials exist.
type TicketsConfig struct {
	Disabled       bool         `toml:"disabled"`
	RefreshSeconds int          `toml:"refresh_seconds"`
	PerBucketLimit int          `toml:"per_bucket_limit"`
	Jira           []JiraConfig `toml:"jira"`
}

// JiraConfig is one Atlassian Cloud instance.
type JiraConfig struct {
	Name          string        `toml:"name"`
	BaseURL       string        `toml:"base_url"`
	Email         string        `toml:"email"`
	SprintFieldID string        `toml:"sprint_field_id"`
	StatusMap     JiraStatusMap `toml:"status_map"`
	// ProjectMap maps Jira project keys (e.g. "OP") to Mo project names
	// (e.g. "moma-apps-rails"). Used by the ticket-detail "start working"
	// flow. Picker-saved entries live in a companion file; this map is
	// hand-authored and takes precedence on conflict.
	ProjectMap map[string]string `toml:"project_map"`
}

// JiraStatusMap maps raw Jira statuses to Mo's four buckets. Empty slices
// fall back to tickets.DefaultStatusMap at load time.
type JiraStatusMap struct {
	InProgress []string `toml:"in_progress"`
	Blocked    []string `toml:"blocked"`
	Review     []string `toml:"review"`
	Todo       []string `toml:"todo"`
}

func DefaultConfigDir() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "unky-mo")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "unky-mo")
}

// DefaultStateDir holds state that belongs to this machine and must not be
// shared through a synced config dir (the web's machine id).
func DefaultStateDir() string {
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, "unky-mo")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "unky-mo")
}

// DefaultSocketPath is where the TUI listens for hook events: in the state
// dir, which only this user can enter (see PrivateStateDir). It used to be
// /tmp/unky-mo.sock, world-writable: any local user could send the TUI
// forged events, or take the path first and receive every hook's prompt
// and tool input.
func DefaultSocketPath() string {
	p := filepath.Join(DefaultStateDir(), "hook.sock")
	if len(p) < maxSocketPath {
		return p
	}
	// A unix socket path is limited to ~104-108 bytes; a long home dir
	// would pass that.
	return filepath.Join(os.TempDir(), fmt.Sprintf("unky-mo-%d", os.Getuid()), "hook.sock")
}

// maxSocketPath stays under every platform's sun_path size.
const maxSocketPath = 100

// DefaultStateFilePath is the shared state file the TUI writes for the
// sidebars and mo web: in the state dir, since it carries pending tool
// input (a Write prompt's whole file) and paths.
func DefaultStateFilePath() string {
	return filepath.Join(DefaultStateDir(), "state.json")
}

// PrivateStateDir creates dir (the directory of the socket or state file)
// if needed and makes sure only this user can enter it: refused if
// someone else owns it.
func PrivateStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

func DefaultConfigPath() string {
	return filepath.Join(DefaultConfigDir(), "config.toml")
}

func Load() (*Config, error) {
	cfg := &Config{
		TmuxSession:   defaultTmuxSession,
		ScanOnStartup: true,
		NotifySound:   true,
	}

	path := DefaultConfigPath()
	if _, err := os.Stat(path); err == nil {
		if _, err := toml.DecodeFile(path, cfg); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	if cfg.TmuxSession == "" {
		cfg.TmuxSession = defaultTmuxSession
	}
	// Before the socket and state file moved into the state dir, these
	// /tmp paths were the defaults, and Save wrote them into the file like
	// any other setting. Kept as if chosen, they broke mo: the TUI refuses
	// a socket outside a private directory, so no hook arrived and `mo
	// restart` reported the TUI as not running.
	if cfg.SocketPath == "" || cfg.SocketPath == legacySocketPath {
		cfg.SocketPath = DefaultSocketPath()
	}
	if cfg.StateFilePath == "" || cfg.StateFilePath == legacyStateFilePath {
		cfg.StateFilePath = DefaultStateFilePath()
	}
	if cfg.Tickets.RefreshSeconds <= 0 {
		cfg.Tickets.RefreshSeconds = defaultTicketsRefreshSeconds
	}
	if cfg.Tickets.PerBucketLimit <= 0 {
		cfg.Tickets.PerBucketLimit = defaultTicketsPerBucketLimit
	}
	if len(cfg.Agents) == 0 {
		cfg.Agents = DefaultAgents()
	}

	return cfg, nil
}

func (c *Config) Save() error {
	dir := DefaultConfigDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.Create(DefaultConfigPath())
	if err != nil {
		return err
	}
	defer f.Close()
	// Paths that are only the defaults Load filled in stay out of the
	// file, so a later change of default reaches this config too.
	out := *c
	if out.SocketPath == DefaultSocketPath() {
		out.SocketPath = ""
	}
	if out.StateFilePath == DefaultStateFilePath() {
		out.StateFilePath = ""
	}
	return toml.NewEncoder(f).Encode(out)
}

// The defaults before the move into the state dir (see Load).
const (
	legacySocketPath    = "/tmp/unky-mo.sock"
	legacyStateFilePath = "/tmp/unky-mo-state.json"
)

// LoadProjects returns the merged list of auto-discovered and manually configured projects.
func (c *Config) LoadProjects() ([]project.Project, error) {
	if !c.ScanOnStartup || len(c.WorkspaceDirs) == 0 {
		return c.Projects, nil
	}
	discovered, err := project.ScanWorkspace(c.WorkspaceDirs)
	if err != nil {
		return c.Projects, err
	}
	return project.MergeWithManual(discovered, c.Projects), nil
}
