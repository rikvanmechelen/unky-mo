package trigger

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// How long an event id is remembered, and how many records the log keeps.
const (
	seenFor = 14 * 24 * time.Hour
	keepLog = 100
)

// KeyPath is where a trigger's key lives under the state dir.
func KeyPath(stateDir, name string) string {
	return filepath.Join(stateDir, "triggers", name+".key")
}

// LoadKey reads a trigger's key (64 hex characters → 32 bytes).
func LoadKey(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(string(trimSpace(raw)))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s isn't a trigger key (64 hex characters)", path)
	}
	return key, nil
}

// LoadOrCreateKey reads the key, or makes one (0600, in a 0700 directory).
// It returns the key in hex, as the sender needs it.
func LoadOrCreateKey(path string) (hexKey string, created bool, err error) {
	if key, err := LoadKey(path); err == nil {
		return hex.EncodeToString(key), false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", false, err
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", false, err
	}
	hexKey = hex.EncodeToString(key[:])
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", false, err
	}
	if _, err := f.WriteString(hexKey + "\n"); err != nil {
		f.Close()
		return "", false, err
	}
	return hexKey, true, f.Close()
}

func trimSpace(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

// Record is one handled event, as the log shows it.
type Record struct {
	At         time.Time `json:"at"`
	Trigger    string    `json:"trigger"`
	EventID    string    `json:"event_id,omitempty"`
	Kind       string    `json:"kind,omitempty"`
	IncidentID string    `json:"incident_id,omitempty"`
	Title      string    `json:"title,omitempty"`
	// Action is "launch", "forward", "skip" or "reject".
	Action string `json:"action"`
	// Reason says why for skip and reject, and what went wrong otherwise.
	Reason   string `json:"reason,omitempty"`
	WindowID string `json:"window_id,omitempty"`
	// Prompted is true once the prompt (or follow-up) reached the session.
	Prompted bool `json:"prompted,omitempty"`
}

// Session is a live session a trigger launched, for Decide.
type Session struct {
	IncidentID string
	WindowID   string
}

type storeFile struct {
	Seen map[string]time.Time `json:"seen"` // "<trigger>/<event id>" → first seen
	Log  []Record             `json:"log"`  // oldest first
}

// Store remembers seen event ids and the log, in one JSON file written
// atomically. mo web is its only writer.
type Store struct {
	mu   sync.Mutex
	path string
	data storeFile
	now  func() time.Time
}

// OpenStore reads the store at path (missing is empty).
func OpenStore(path string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	s := &Store{path: path, now: now, data: storeFile{Seen: map[string]time.Time{}}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if s.data.Seen == nil {
		s.data.Seen = map[string]time.Time{}
	}
	return s, nil
}

// Claim marks an event as seen. It returns false when it already was: the
// caller then does nothing. Claimed before acting, so a crash loses an
// event rather than acting on it twice.
func (s *Store) Claim(trigger, eventID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, at := range s.data.Seen {
		if now.Sub(at) > seenFor {
			delete(s.data.Seen, k)
		}
	}
	k := trigger + "/" + eventID
	if _, ok := s.data.Seen[k]; ok {
		return false, nil
	}
	s.data.Seen[k] = now
	return true, s.save()
}

// Add appends a record (stamped now when At is zero) and returns its index.
func (s *Store) Add(r Record) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.At.IsZero() {
		r.At = s.now()
	}
	s.data.Log = append(s.data.Log, r)
	if over := len(s.data.Log) - keepLog; over > 0 {
		s.data.Log = append([]Record(nil), s.data.Log[over:]...)
	}
	return len(s.data.Log) - 1, s.save()
}

// MarkPrompted sets Prompted (or a Reason when it failed) on the newest
// record for windowID and eventID.
func (s *Store) MarkPrompted(windowID, eventID, failure string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.data.Log) - 1; i >= 0; i-- {
		r := &s.data.Log[i]
		if r.WindowID == windowID && r.EventID == eventID {
			if failure == "" {
				r.Prompted = true
			} else {
				r.Reason = failure
			}
			return s.save()
		}
	}
	return nil
}

// Log returns the records, newest first.
func (s *Store) Log() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, len(s.data.Log))
	for i, r := range s.data.Log {
		out[len(out)-1-i] = r
	}
	return out
}

// Launched is every session the trigger launched, by window, newest first:
// the caller keeps those whose window still has a session.
func (s *Store) Launched(trigger string) []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Session
	seen := map[string]bool{}
	for i := len(s.data.Log) - 1; i >= 0; i-- {
		r := s.data.Log[i]
		if r.Trigger != trigger || r.Action != "launch" || r.WindowID == "" || seen[r.WindowID] {
			continue
		}
		seen[r.WindowID] = true
		out = append(out, Session{IncidentID: r.IncidentID, WindowID: r.WindowID})
	}
	return out
}

func (s *Store) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".store-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// Decision is what to do with an event.
type Decision struct {
	Action   string // "launch", "forward" or "skip"
	Reason   string // for skip
	WindowID string // for forward
}

// Decide picks the action for an event that was just claimed, given the
// trigger's live sessions (launched by it, window still has a session).
func Decide(ev *Event, live []Session, maxRunning int) Decision {
	var mine *Session
	for i := range live {
		if live[i].IncidentID == ev.Incident.ID {
			mine = &live[i]
			break
		}
	}
	switch ev.Kind {
	case KindOpened:
		if mine != nil {
			return Decision{Action: "skip", Reason: "already investigating in " + mine.WindowID}
		}
		if len(live) >= maxRunning {
			return Decision{Action: "skip", Reason: fmt.Sprintf("%d investigations already running (max_running)", len(live))}
		}
		return Decision{Action: "launch"}
	default:
		if mine == nil {
			return Decision{Action: "skip", Reason: "no live investigation for this incident"}
		}
		return Decision{Action: "forward", WindowID: mine.WindowID}
	}
}
