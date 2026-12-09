package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rvanmech/unky-mo/internal/claude"
	"github.com/rvanmech/unky-mo/internal/config"
	moexec "github.com/rvanmech/unky-mo/internal/exec"
)

// SessionMeta is the metadata stored alongside each synced session. It is
// encrypted at rest on the remote. ProjectPath from the source machine is
// intentionally omitted: cross-machine paths differ, and we don't want the
// field present in metadata if the key is ever misused.
type SessionMeta struct {
	SessionID   string    `json:"session_id"`
	Title       string    `json:"title"`
	ProjectName string    `json:"project_name"`
	Hostname    string    `json:"hostname"`
	PushedAt    time.Time `json:"pushed_at"`
	// Machine is the pushing machine's id (mo web's machine-id), so the
	// app can name it as its launcher does. Optional: older versions
	// don't write it, and ignore it.
	Machine string `json:"machine,omitempty"`
	// HandoffTo asks that machine (its id) to continue the session; set by
	// "Continue on…", cleared by the next push and by the target once it
	// has pulled it (ClearHandoff).
	HandoffTo string    `json:"handoff_to,omitempty"`
	HandoffAt time.Time `json:"handoff_at,omitzero"`
}

// PushOptions are a push's optional extras: the pushing machine's id, the
// machine asked to continue the session (a hand-off), and the pruning
// limits (nil: the config's, LimitsFromConfig).
type PushOptions struct {
	Machine   string
	HandoffTo string
	Limits    *Limits
}

// PushResult says what a push pruned.
type PushResult struct {
	Pruned []SessionMeta
}

// Limits bound what the sync repo keeps; 0 turns a limit off.
// KeepPerCheckout is how many sessions each checkout (sync name) keeps,
// newest first; MaxAge drops anything pushed longer ago.
type Limits struct {
	KeepPerCheckout int
	MaxAge          time.Duration
}

// DefaultLimits: the newest 10 sessions per checkout, nothing older than
// 90 days.
func DefaultLimits() Limits {
	return Limits{KeepPerCheckout: 10, MaxAge: 90 * 24 * time.Hour}
}

// LimitsFromConfig reads [sync] keep_per_checkout and max_age_days
// (DefaultLimits for what isn't set).
func LimitsFromConfig() Limits {
	cfg, err := config.Load()
	if err != nil {
		return DefaultLimits()
	}
	return Limits{KeepPerCheckout: cfg.Sync.KeepPerCheckout(), MaxAge: time.Duration(cfg.Sync.MaxAgeDays()) * 24 * time.Hour}
}

const (
	metaFilename    = "meta.enc"
	sessionFilename = "session.enc"
)

// DefaultSyncDir returns the default path for the sync repo.
func DefaultSyncDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "unky-mo", "sync")
}

// IsConfigured reports whether the user appears to have set up sync on this
// machine — i.e. both the sync repo and the key file exist. Used by callers
// (like the TUI auto-pull) to decide whether sync errors are worth surfacing
// or whether the feature is simply not enabled and should stay silent.
func IsConfigured(syncDir string) bool {
	if _, err := os.Stat(filepath.Join(syncDir, ".git")); err != nil {
		return false
	}
	if _, err := os.Stat(DefaultKeyPath()); err != nil {
		return false
	}
	return true
}

// Init clones the remote repo into the sync directory.
func Init(repoURL, syncDir string) error {
	if _, err := os.Stat(filepath.Join(syncDir, ".git")); err == nil {
		return fmt.Errorf("sync repo already initialized at %s", syncDir)
	}
	if err := os.MkdirAll(filepath.Dir(syncDir), 0755); err != nil {
		return err
	}
	cmd := exec.Command("git", "clone", repoURL, syncDir)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// Push exports a specific session for a project to the sync repo (encrypted)
// and pushes. sessionID must match a JSONL file in the project's Claude
// sessions directory — callers are responsible for resolving which session
// they mean (live session for the window, an explicit --session flag, etc.).
func Push(projectName, projectPath, syncDir, sessionID string) error {
	_, err := PushWith(projectName, projectPath, syncDir, sessionID, PushOptions{})
	return err
}

// PushWith is Push with the pushing machine's id, an optional hand-off,
// and automatic pruning (Limits): in the same commit, the pushed session's
// checkout is cut to its newest sessions and the repo to the age limit.
// Never pruned: the session pushed, and in the per-checkout count, a
// session with a pending hand-off. The result says what went.
func PushWith(projectName, projectPath, syncDir, sessionID string, o PushOptions) (PushResult, error) {
	var res PushResult
	if sessionID == "" {
		return res, fmt.Errorf("session id required")
	}
	if err := ensureRepo(syncDir); err != nil {
		return res, err
	}
	key, err := LoadKey()
	if err != nil {
		return res, err
	}

	srcJSONL := filepath.Join(claude.ProjectsDirForPath(projectPath), sessionID+".jsonl")
	if _, err := os.Stat(srcJSONL); err != nil {
		return res, fmt.Errorf("session %s not found for %s", sessionID, projectName)
	}
	title := claude.SessionTitle(srcJSONL)

	// Each session has a directory of its own, so a second session in a
	// checkout doesn't replace the first (sessionDir).
	dirHash := sessionDir(key, projectName, sessionID)
	projectDir := filepath.Join(syncDir, dirHash)
	if err := os.MkdirAll(projectDir, 0755); err != nil {
		return res, err
	}

	if err := EncryptFile(key, srcJSONL, filepath.Join(projectDir, sessionFilename), adSession(dirHash)); err != nil {
		return res, fmt.Errorf("encrypt session: %w", err)
	}

	hostname, _ := os.Hostname()
	meta := SessionMeta{
		SessionID:   sessionID,
		Title:       title,
		ProjectName: projectName,
		Hostname:    hostname,
		PushedAt:    time.Now(),
		Machine:     o.Machine,
		HandoffTo:   o.HandoffTo,
	}
	if o.HandoffTo != "" {
		meta.HandoffAt = meta.PushedAt
	}
	if err := writeMeta(key, projectDir, dirHash, meta); err != nil {
		return res, err
	}
	// The same session in the old one-per-checkout directory moves here.
	// That directory holding another session is left alone: it's that
	// session's only copy.
	legacy := DirHash(key, projectName)
	if old, err := readMeta(key, filepath.Join(syncDir, legacy), legacy); err == nil && old.SessionID == sessionID {
		if err := os.RemoveAll(filepath.Join(syncDir, legacy)); err != nil {
			return res, err
		}
	}

	// Remove any stray files (legacy plaintext, old session IDs) inside this
	// project's directory — only the two encrypted files should remain.
	entries, _ := os.ReadDir(projectDir)
	for _, e := range entries {
		if e.Name() == metaFilename || e.Name() == sessionFilename {
			continue
		}
		os.Remove(filepath.Join(projectDir, e.Name()))
	}

	limits := LimitsFromConfig()
	if o.Limits != nil {
		limits = *o.Limits
	}
	if entries, err := readAllEntries(key, syncDir); err == nil {
		for _, e := range pruneSet(entries, limits, time.Now(), projectName, sessionID) {
			if err := os.RemoveAll(filepath.Join(syncDir, e.dir)); err != nil {
				return res, err
			}
			res.Pruned = append(res.Pruned, e.meta)
		}
	}
	return res, commitAndPush(syncDir)
}

// Pull fetches a checkout's newest synced session (by push time) into the
// local Claude projects directory for localProjectPath.
func Pull(projectName, localProjectPath, syncDir string) (*SessionMeta, error) {
	key, entries, err := fetchEntries(syncDir)
	if err != nil {
		return nil, err
	}
	var best *entry
	for i := range entries {
		e := &entries[i]
		if e.meta.ProjectName == projectName && (best == nil || e.meta.PushedAt.After(best.meta.PushedAt)) {
			best = e
		}
	}
	if best == nil {
		return nil, fmt.Errorf("no synced session for %s", projectName)
	}
	return pullEntry(key, syncDir, *best, localProjectPath)
}

// PullSession fetches one synced session of a checkout (its sync name and
// session id, as listed) into the local Claude projects directory for
// localProjectPath.
func PullSession(syncDir, projectName, sessionID, localProjectPath string) (*SessionMeta, error) {
	key, entries, err := fetchEntries(syncDir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.meta.ProjectName == projectName && e.meta.SessionID == sessionID {
			return pullEntry(key, syncDir, e, localProjectPath)
		}
	}
	return nil, fmt.Errorf("no synced session %s for %s", sessionID, projectName)
}

// pruneSet is what the limits drop: each checkout's sessions past its
// newest KeepPerCheckout (only the checkout `only` when it's set), and
// anything pushed longer than MaxAge ago. Never the session `keep`, and
// never a pending hand-off for the per-checkout count (someone asked for
// it; the age limit still applies).
func pruneSet(entries []entry, l Limits, now time.Time, only, keep string) []entry {
	drop := map[string]entry{} // dir -> entry
	if l.KeepPerCheckout > 0 {
		by := map[string][]entry{}
		for _, e := range entries {
			if only == "" || e.meta.ProjectName == only {
				by[e.meta.ProjectName] = append(by[e.meta.ProjectName], e)
			}
		}
		for _, list := range by {
			sort.SliceStable(list, func(i, j int) bool { return list[i].meta.PushedAt.After(list[j].meta.PushedAt) })
			for i, e := range list {
				if i >= l.KeepPerCheckout && e.meta.SessionID != keep && e.meta.HandoffTo == "" {
					drop[e.dir] = e
				}
			}
		}
	}
	if l.MaxAge > 0 {
		for _, e := range entries {
			if e.meta.SessionID != keep && !e.meta.PushedAt.IsZero() && now.Sub(e.meta.PushedAt) > l.MaxAge {
				drop[e.dir] = e
			}
		}
	}
	out := make([]entry, 0, len(drop))
	for _, e := range drop {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].meta.PushedAt.Before(out[j].meta.PushedAt) })
	return out
}

// Remove takes one session out of the sync repo (and the same session's
// old-layout directory, if any), for every machine. Local transcripts are
// never touched.
func Remove(syncDir, projectName, sessionID string) error {
	key, entries, err := fetchEntries(syncDir)
	if err != nil {
		return err
	}
	found := false
	for _, e := range entries {
		if e.meta.ProjectName == projectName && e.meta.SessionID == sessionID {
			found = true
			if err := os.RemoveAll(filepath.Join(syncDir, e.dir)); err != nil {
				return err
			}
		}
	}
	if !found {
		return fmt.Errorf("no synced session %s for %s", sessionID, projectName)
	}
	legacy := DirHash(key, projectName)
	if old, err := readMeta(key, filepath.Join(syncDir, legacy), legacy); err == nil && old.SessionID == sessionID {
		if err := os.RemoveAll(filepath.Join(syncDir, legacy)); err != nil {
			return err
		}
	}
	return commitAndPush(syncDir)
}

// PruneOptions: the limits to apply to the whole repo, and DryRun to only
// say what would go.
type PruneOptions struct {
	Limits Limits
	DryRun bool
}

// Prune applies the limits to every checkout in the sync repo (mo sync
// prune) and returns what it removed, or would remove.
func Prune(syncDir string, o PruneOptions) ([]SessionMeta, error) {
	_, entries, err := fetchEntries(syncDir)
	if err != nil {
		return nil, err
	}
	var out []SessionMeta
	for _, e := range pruneSet(entries, o.Limits, time.Now(), "", "") {
		out = append(out, e.meta)
		if !o.DryRun {
			if err := os.RemoveAll(filepath.Join(syncDir, e.dir)); err != nil {
				return out, err
			}
		}
	}
	if o.DryRun || len(out) == 0 {
		return out, nil
	}
	return out, commitAndPush(syncDir)
}

// ClearHandoff drops a session's hand-off once its target has it: the
// metadata is rewritten without it (the push time and the rest stay),
// committed and pushed. Nothing to clear is fine.
func ClearHandoff(syncDir, projectName, sessionID string) error {
	key, entries, err := fetchEntries(syncDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.meta.ProjectName != projectName || e.meta.SessionID != sessionID {
			continue
		}
		if e.meta.HandoffTo == "" {
			return nil
		}
		meta := e.meta
		meta.HandoffTo, meta.HandoffAt = "", time.Time{}
		if err := writeMeta(key, filepath.Join(syncDir, e.dir), e.dir, meta); err != nil {
			return err
		}
		return commitAndPush(syncDir)
	}
	return fmt.Errorf("no synced session %s for %s", sessionID, projectName)
}

// commitAndPush commits the sync repo's changes (a generic message: the
// log names no projects) and pushes them. When another machine pushed in
// the meantime, the commit is rebased on the remote and pushed again. Each
// session has a directory of its own, so the only conflicts are on the
// same session (pushed here and there, or its hand-off cleared there), and
// this push, the newest, wins.
func commitAndPush(syncDir string) error {
	if err := gitRun(syncDir, "add", "-A"); err != nil {
		return fmt.Errorf("git add: %w", err)
	}
	if err := gitRun(syncDir, "commit", "-m", "sync update"); err != nil {
		if strings.Contains(err.Error(), "nothing to commit") {
			return nil
		}
		return fmt.Errorf("git commit: %w", err)
	}
	err := gitRun(syncDir, "push")
	if err == nil {
		return nil
	}
	if !behindRemote(err) {
		return fmt.Errorf("git push: %w", err)
	}
	// -X theirs: in a rebase "theirs" is the commits being replayed, this
	// machine's. The push being made now is the newest intent for its
	// session (continued here after another machine had it), so it wins
	// over the remote's copy of the same files.
	if err := gitRun(syncDir, "pull", "--rebase", "-X", "theirs"); err != nil {
		_ = gitRun(syncDir, "rebase", "--abort")
		return fmt.Errorf("couldn't catch up with the sync repo: %w", err)
	}
	if err := gitRun(syncDir, "push"); err != nil {
		return fmt.Errorf("git push: %w", err)
	}
	return nil
}

// behindRemote: a push was refused because the remote has commits this
// clone doesn't.
func behindRemote(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "fetch first") || strings.Contains(msg, "non-fast-forward") || strings.Contains(msg, "[rejected]")
}

// fetchEntries pulls the sync repo and reads every entry.
func fetchEntries(syncDir string) (Key, []entry, error) {
	if err := ensureRepo(syncDir); err != nil {
		return Key{}, nil, err
	}
	key, err := LoadKey()
	if err != nil {
		return Key{}, nil, err
	}
	if err := gitRun(syncDir, "pull"); err != nil {
		return Key{}, nil, fmt.Errorf("git pull: %w", err)
	}
	entries, err := readAllEntries(key, syncDir)
	return key, entries, err
}

// pullEntry decrypts one entry's transcript into the Claude projects
// directory for localProjectPath, unless the copy there changed after the
// push (localNewer).
func pullEntry(key Key, syncDir string, e entry, localProjectPath string) (*SessionMeta, error) {
	meta := e.meta
	if !sessionIDRe.MatchString(meta.SessionID) {
		return nil, fmt.Errorf("bad session id %q in the sync repo", meta.SessionID)
	}
	dstDir := claude.ProjectsDirForPath(localProjectPath)
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		return nil, err
	}
	dstJSONL := filepath.Join(dstDir, meta.SessionID+".jsonl")
	if localNewer(dstJSONL, meta.PushedAt) {
		return nil, fmt.Errorf("%s: %w", meta.SessionID, ErrLocalNewer)
	}
	if err := DecryptFile(key, filepath.Join(syncDir, e.dir, sessionFilename), dstJSONL, adSession(e.dir)); err != nil {
		return nil, fmt.Errorf("decrypt session: %w", err)
	}
	stampPulled(dstJSONL, meta.PushedAt)
	return &meta, nil
}

// List returns all available sessions in the sync repo.
func List(syncDir string) ([]SessionMeta, error) {
	if err := ensureRepo(syncDir); err != nil {
		return nil, err
	}
	key, err := LoadKey()
	if err != nil {
		return nil, err
	}
	gitRun(syncDir, "pull")
	return readAllMeta(key, syncDir)
}

// ListLocal reads synced sessions from the local sync repo without pulling.
func ListLocal(syncDir string) ([]SessionMeta, error) {
	if err := ensureRepo(syncDir); err != nil {
		return nil, err
	}
	key, err := LoadKey()
	if err != nil {
		return nil, err
	}
	return readAllMeta(key, syncDir)
}

// PullAll fetches every session in the sync repo and attempts to copy each
// JSONL into the local Claude projects directory. The returned slice always
// contains one entry per remote session — including ones that couldn't be
// pulled locally (no matching project/worktree, decrypt failure, etc.) — so
// callers can display the full inventory.
type ProjectPathResolver func(projectName string) string

// PullResult is one remote session returned by PullAll. Pulled is true when
// the JSONL was successfully written into the local Claude projects dir.
// Skipped holds a short reason when Pulled is false ("" when Pulled).
type PullResult struct {
	Meta    SessionMeta
	Pulled  bool
	Skipped string
}

func PullAll(syncDir string, resolve ProjectPathResolver) ([]PullResult, error) {
	if err := ensureRepo(syncDir); err != nil {
		return nil, err
	}
	key, err := LoadKey()
	if err != nil {
		return nil, err
	}
	if err := gitRun(syncDir, "pull"); err != nil {
		return nil, fmt.Errorf("git pull: %w", err)
	}

	entries, err := readAllEntries(key, syncDir)
	if err != nil {
		return nil, err
	}

	var results []PullResult
	for _, e := range entries {
		res := PullResult{Meta: e.meta}
		dstPath := resolve(e.meta.ProjectName)
		if dstPath == "" {
			res.Skipped = "no local repo"
			results = append(results, res)
			continue
		}
		if _, err := pullEntry(key, syncDir, e, dstPath); err != nil {
			res.Skipped = err.Error()
			results = append(results, res)
			continue
		}
		res.Pulled = true
		results = append(results, res)
	}
	return results, nil
}

// Migrate re-encrypts any legacy plaintext project directories in the sync
// repo into the hashed/encrypted layout, commits, and pushes.
func Migrate(syncDir string) (int, error) {
	if err := ensureRepo(syncDir); err != nil {
		return 0, err
	}
	key, err := LoadKey()
	if err != nil {
		return 0, err
	}
	if err := gitRun(syncDir, "pull"); err != nil {
		return 0, fmt.Errorf("git pull: %w", err)
	}

	entries, err := os.ReadDir(syncDir)
	if err != nil {
		return 0, err
	}

	migrated := 0
	for _, e := range entries {
		if !e.IsDir() || e.Name() == ".git" || IsDirHash(e.Name()) {
			continue
		}
		oldDir := filepath.Join(syncDir, e.Name())
		metaPath := filepath.Join(oldDir, "session.json")
		metaData, err := os.ReadFile(metaPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "skipping %s: no session.json (%v)\n", e.Name(), err)
			continue
		}
		// Legacy meta included ProjectPath; unmarshal into a superset struct
		// to avoid losing it silently, then write the modern shape.
		var legacy struct {
			SessionID   string    `json:"session_id"`
			Title       string    `json:"title"`
			ProjectName string    `json:"project_name"`
			ProjectPath string    `json:"project_path"`
			Hostname    string    `json:"hostname"`
			PushedAt    time.Time `json:"pushed_at"`
		}
		if err := json.Unmarshal(metaData, &legacy); err != nil {
			fmt.Fprintf(os.Stderr, "skipping %s: bad session.json: %v\n", e.Name(), err)
			continue
		}
		if legacy.ProjectName == "" || legacy.SessionID == "" {
			fmt.Fprintf(os.Stderr, "skipping %s: incomplete session.json\n", e.Name())
			continue
		}
		srcJSONL := filepath.Join(oldDir, legacy.SessionID+".jsonl")
		if _, err := os.Stat(srcJSONL); err != nil {
			fmt.Fprintf(os.Stderr, "skipping %s: missing %s.jsonl\n", e.Name(), legacy.SessionID)
			continue
		}

		dirHash := DirHash(key, legacy.ProjectName)
		newDir := filepath.Join(syncDir, dirHash)
		if err := os.MkdirAll(newDir, 0755); err != nil {
			return migrated, err
		}
		if err := EncryptFile(key, srcJSONL, filepath.Join(newDir, sessionFilename), adSession(dirHash)); err != nil {
			return migrated, fmt.Errorf("encrypt %s: %w", legacy.ProjectName, err)
		}
		newMeta := SessionMeta{
			SessionID:   legacy.SessionID,
			Title:       legacy.Title,
			ProjectName: legacy.ProjectName,
			Hostname:    legacy.Hostname,
			PushedAt:    legacy.PushedAt,
		}
		metaBytes, err := json.Marshal(newMeta)
		if err != nil {
			return migrated, err
		}
		envelope, err := Encrypt(key, metaBytes, adMeta(dirHash))
		if err != nil {
			return migrated, fmt.Errorf("encrypt meta %s: %w", legacy.ProjectName, err)
		}
		if err := os.WriteFile(filepath.Join(newDir, metaFilename), envelope, 0644); err != nil {
			return migrated, err
		}

		// Remove the plaintext directory from working tree + index.
		if err := gitRun(syncDir, "rm", "-r", "--", e.Name()); err != nil {
			// Fall back to local removal if the dir wasn't tracked (unlikely).
			_ = os.RemoveAll(oldDir)
		}
		migrated++
	}

	if migrated == 0 {
		return 0, nil
	}

	if err := gitRun(syncDir, "add", "-A"); err != nil {
		return migrated, fmt.Errorf("git add: %w", err)
	}
	if err := gitRun(syncDir, "commit", "-m", "sync: migrate to encrypted layout"); err != nil {
		if !strings.Contains(err.Error(), "nothing to commit") {
			return migrated, fmt.Errorf("git commit: %w", err)
		}
	}
	if err := gitRun(syncDir, "push"); err != nil {
		return migrated, fmt.Errorf("git push: %w", err)
	}
	return migrated, nil
}

// RepairNames scans the sync repo for sessions whose ProjectName contains a
// bracket suffix (e.g. "foo [bar]") left from a bug where the sidebar pushed
// the tmux window name instead of the bare project name. For each one it
// re-encrypts the metadata with the stripped name, moves the directory to the
// correct DirHash, and removes the old directory. Returns the number of
// repaired sessions.
func RepairNames(syncDir string) (int, error) {
	if err := ensureRepo(syncDir); err != nil {
		return 0, err
	}
	key, err := LoadKey()
	if err != nil {
		return 0, err
	}
	if err := gitRun(syncDir, "pull"); err != nil {
		return 0, fmt.Errorf("git pull: %w", err)
	}

	entries, err := os.ReadDir(syncDir)
	if err != nil {
		return 0, err
	}

	repaired := 0
	for _, e := range entries {
		if !e.IsDir() || !IsDirHash(e.Name()) {
			continue
		}
		oldHash := e.Name()
		projectDir := filepath.Join(syncDir, oldHash)
		migrateUUIDPrefixed(projectDir)

		meta, err := readMeta(key, projectDir, oldHash)
		if err != nil {
			continue
		}

		// Check if the project name contains a bracket suffix.
		bracketIdx := strings.LastIndex(meta.ProjectName, " [")
		if bracketIdx < 0 || !strings.HasSuffix(meta.ProjectName, "]") {
			continue
		}
		cleanName := meta.ProjectName[:bracketIdx]
		newHash := DirHash(key, cleanName)
		if newHash == oldHash {
			continue // already correct
		}

		// Decrypt the session file so we can re-encrypt with new AD.
		sessionSrc := filepath.Join(projectDir, sessionFilename)
		// Decrypted outside the sync repo: a crash before the remove below
		// would otherwise leave the plaintext where the next push's
		// `git add -A` publishes it.
		tmpFile, err := os.CreateTemp("", "mo-sync-repair-*.jsonl")
		if err != nil {
			return repaired, err
		}
		tmpJSONL := tmpFile.Name()
		tmpFile.Close()
		if err := DecryptFile(key, sessionSrc, tmpJSONL, adSession(oldHash)); err != nil {
			os.Remove(tmpJSONL)
			fmt.Fprintf(os.Stderr, "skipping %s (%s): decrypt session: %v\n", oldHash, meta.ProjectName, err)
			continue
		}

		// Create new directory and re-encrypt with correct DirHash.
		newDir := filepath.Join(syncDir, newHash)
		if err := os.MkdirAll(newDir, 0755); err != nil {
			os.Remove(tmpJSONL)
			return repaired, err
		}
		if err := EncryptFile(key, tmpJSONL, filepath.Join(newDir, sessionFilename), adSession(newHash)); err != nil {
			os.Remove(tmpJSONL)
			return repaired, fmt.Errorf("encrypt session %s: %w", cleanName, err)
		}
		os.Remove(tmpJSONL)

		// Write corrected metadata.
		meta.ProjectName = cleanName
		metaBytes, err := json.Marshal(meta)
		if err != nil {
			return repaired, err
		}
		envelope, err := Encrypt(key, metaBytes, adMeta(newHash))
		if err != nil {
			return repaired, fmt.Errorf("encrypt meta %s: %w", cleanName, err)
		}
		if err := os.WriteFile(filepath.Join(newDir, metaFilename), envelope, 0644); err != nil {
			return repaired, err
		}

		// Remove old directory.
		if err := os.RemoveAll(projectDir); err != nil {
			return repaired, err
		}

		fmt.Printf("  %q → %q\n", meta.ProjectName+" [...]", cleanName)
		repaired++
	}

	if repaired == 0 {
		return 0, nil
	}
	if err := gitRun(syncDir, "add", "-A"); err != nil {
		return repaired, fmt.Errorf("git add: %w", err)
	}
	if err := gitRun(syncDir, "commit", "-m", "sync: repair bracket-suffixed project names"); err != nil {
		if !strings.Contains(err.Error(), "nothing to commit") {
			return repaired, fmt.Errorf("git commit: %w", err)
		}
	}
	if err := gitRun(syncDir, "push"); err != nil {
		return repaired, fmt.Errorf("git push: %w", err)
	}
	return repaired, nil
}

func readMeta(key Key, projectDir, dirHash string) (*SessionMeta, error) {
	envelope, err := os.ReadFile(filepath.Join(projectDir, metaFilename))
	if err != nil {
		return nil, fmt.Errorf("read meta: %w", err)
	}
	pt, err := Decrypt(key, envelope, adMeta(dirHash))
	if err != nil {
		return nil, fmt.Errorf("decrypt meta: %w", err)
	}
	var meta SessionMeta
	if err := json.Unmarshal(pt, &meta); err != nil {
		return nil, fmt.Errorf("parse meta: %w", err)
	}
	return &meta, nil
}

// migrateUUIDPrefixed renames UUID-prefixed files (e.g.
// "f2b5f5f8-…-4922e.meta.enc") left over from the reverted multi-session
// branch back to the bare "meta.enc"/"session.enc" names the current code
// expects. Returns true if a migration was performed.
func migrateUUIDPrefixed(projectDir string) bool {
	// Fast path: bare files already exist — nothing to do.
	if _, err := os.Stat(filepath.Join(projectDir, metaFilename)); err == nil {
		return false
	}

	entries, err := os.ReadDir(projectDir)
	if err != nil {
		return false
	}

	var oldMeta, oldSession string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".meta.enc") && name != metaFilename {
			oldMeta = name
		} else if strings.HasSuffix(name, ".session.enc") && name != sessionFilename {
			oldSession = name
		}
	}

	if oldMeta == "" {
		return false
	}

	if err := os.Rename(filepath.Join(projectDir, oldMeta), filepath.Join(projectDir, metaFilename)); err != nil {
		return false
	}
	if oldSession != "" {
		if err := os.Rename(filepath.Join(projectDir, oldSession), filepath.Join(projectDir, sessionFilename)); err != nil {
			// meta was already renamed; best-effort for session
			return true
		}
	}
	return true
}

// entry is one synced session and the directory it's in.
type entry struct {
	meta SessionMeta
	dir  string
}

// sessionDir names a session's directory in the sync repo: one per session,
// so a checkout can have several. The old layout had one per checkout
// (DirHash of the sync name); those directories are still read, and a
// session in one moves to its own when it's pushed again (Push). Older mo
// versions read the new directories too: same two files, same associated
// data (the directory's name).
func sessionDir(key Key, projectName, sessionID string) string {
	return DirHash(key, projectName+"\x00"+sessionID)
}

func writeMeta(key Key, dir, dirHash string, meta SessionMeta) error {
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	envelope, err := Encrypt(key, metaBytes, adMeta(dirHash))
	if err != nil {
		return fmt.Errorf("encrypt meta: %w", err)
	}
	return os.WriteFile(filepath.Join(dir, metaFilename), envelope, 0644)
}

func readAllMeta(key Key, syncDir string) ([]SessionMeta, error) {
	entries, err := readAllEntries(key, syncDir)
	if err != nil {
		return nil, err
	}
	out := make([]SessionMeta, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.meta)
	}
	return out, nil
}

// readAllEntries reads every session in the sync repo. A session found in
// both layouts (an older mo pushed it again into its checkout's directory)
// is listed once: the newest push.
func readAllEntries(key Key, syncDir string) ([]entry, error) {
	dirs, err := os.ReadDir(syncDir)
	if err != nil {
		return nil, err
	}
	anyMigrated := false
	var out []entry
	index := map[string]int{} // sync name + session id -> position in out
	for _, d := range dirs {
		if !d.IsDir() || !IsDirHash(d.Name()) {
			continue
		}
		projectDir := filepath.Join(syncDir, d.Name())
		if migrateUUIDPrefixed(projectDir) {
			anyMigrated = true
		}
		meta, err := readMeta(key, projectDir, d.Name())
		if err != nil {
			fmt.Fprintf(os.Stderr, "skipping %s: %v\n", d.Name(), err)
			continue
		}
		k := meta.ProjectName + "\x00" + meta.SessionID
		if i, ok := index[k]; ok {
			if meta.PushedAt.After(out[i].meta.PushedAt) {
				out[i] = entry{meta: *meta, dir: d.Name()}
			}
			continue
		}
		index[k] = len(out)
		out = append(out, entry{meta: *meta, dir: d.Name()})
	}
	if anyMigrated {
		// Stage + commit the renames so subsequent git-pull doesn't fail
		// on a dirty working tree.
		_ = gitRun(syncDir, "add", "-A")
		_ = gitRun(syncDir, "commit", "-m", "sync: migrate UUID-prefixed filenames")
	}
	return out, nil
}

func ensureRepo(syncDir string) error {
	if _, err := os.Stat(filepath.Join(syncDir, ".git")); err != nil {
		return fmt.Errorf("sync repo not initialized. Run 'mo sync init <repo-url>' first")
	}
	return nil
}

// commander runs sync's git commands (the repo's shell-out seam).
var commander moexec.Commander = moexec.DefaultCommander

// gitTimeout bounds every git call: a pull or push over a dead network,
// or a credential prompt nobody sees, would otherwise block its caller for
// good (mo web holds its one-sync-at-a-time lock meanwhile).
var gitTimeout = 60 * time.Second

func gitRun(dir string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	out, err := commander.CombinedOutput(ctx, "", "git", append([]string{"-C", dir}, args...)...)
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("git %s timed out after %s", args[0], gitTimeout)
	}
	if err != nil {
		return fmt.Errorf("%s: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ErrLocalNewer: the local copy of a session changed after it was pushed,
// so a pull would throw that work away. Never overwritten.
var ErrLocalNewer = errors.New("the local copy changed after it was pushed; not overwriting it")

// sessionIDRe is a Claude session id: it names a file, so nothing else.
var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{7,63}$`)

// localNewer reports whether the local transcript at path was written after
// pushedAt: pulling would replace newer work with the older pushed copy.
func localNewer(path string, pushedAt time.Time) bool {
	info, err := os.Stat(path)
	return err == nil && !pushedAt.IsZero() && info.ModTime().After(pushedAt.Add(time.Second))
}

// stampPulled dates a pulled transcript to its push, so pulling the same
// push again isn't mistaken for overwriting local work (localNewer).
func stampPulled(path string, pushedAt time.Time) {
	if !pushedAt.IsZero() {
		_ = os.Chtimes(path, pushedAt, pushedAt)
	}
}
