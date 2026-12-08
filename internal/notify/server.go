package notify

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rvanmech/unky-mo/internal/config"
)

// ErrAlreadyRunning: another server (another mo TUI) answers on the socket.
var ErrAlreadyRunning = errors.New("another mo TUI is already listening on the hook socket")

// Server listens on a Unix domain socket for notifications from Claude Code hooks.
type Server struct {
	socketPath string
	mu         sync.Mutex   // guards listener and bound (Heal swaps them)
	listener   net.Listener // the current one; Heal replaces it
	bound      os.FileInfo  // the socket file this server created, to tell it from another's
	msgChan    chan Notification
	done       chan struct{}
	wg         sync.WaitGroup
	stopOnce   sync.Once
	slots      chan struct{}
}

// NewServer creates a notification server.
func NewServer(socketPath string) *Server {
	return &Server{
		socketPath: socketPath,
		msgChan:    make(chan Notification, 64),
		done:       make(chan struct{}),
		slots:      make(chan struct{}, maxConns),
	}
}

// Start begins listening for notifications. The socket's directory must be
// one only this user can enter (config.PrivateStateDir), the socket itself
// is the owner's only, and on Linux a connection from another user is
// closed unread: hook events steer session status and carry prompts and
// tool input, so nobody else may send them, or take the path first to
// receive them.
func (s *Server) Start() error {
	if err := config.PrivateStateDir(filepath.Dir(s.socketPath)); err != nil {
		return fmt.Errorf("socket directory: %w", err)
	}
	// A socket someone still answers on belongs to a running TUI: taking
	// the path would cut that TUI off from every hook (and `mo restart`).
	if s.answered() {
		return fmt.Errorf("%w (%s)", ErrAlreadyRunning, s.socketPath)
	}
	return s.bind()
}

// answered reports whether a server accepts connections on the socket path.
func (s *Server) answered() bool { return Answering(s.socketPath) }

// Answering reports whether a server (a running mo TUI) accepts connections
// on socketPath, for `mo` to refuse starting a second TUI before it does
// anything else.
func Answering(socketPath string) bool {
	conn, err := net.DialTimeout("unix", socketPath, 500*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// bind listens on the socket path, replacing a stale socket file (nobody
// answers on it; the caller checked) but nothing else: Listen reports any
// other file there. The new listener becomes the current one, and the one
// it replaces (Heal) is closed.
func (s *Server) bind() error {
	if info, err := os.Lstat(s.socketPath); err == nil && info.Mode()&os.ModeSocket != 0 {
		os.Remove(s.socketPath)
	}
	ln, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return err
	}
	// Closing a listener would otherwise unlink the path, whatever is
	// there by then: the socket Heal just bound in its place, or another
	// server's. Stop removes the file itself, only if it's still this one.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	info, err := os.Lstat(s.socketPath)
	if err == nil {
		err = os.Chmod(s.socketPath, 0o600)
	}
	if err != nil {
		ln.Close()
		os.Remove(s.socketPath)
		return err
	}
	s.mu.Lock()
	old := s.listener
	s.listener, s.bound = ln, info
	s.mu.Unlock()
	s.wg.Add(1)
	go s.acceptLoop(ln)
	if old != nil {
		old.Close()
	}
	return nil
}

// Heal re-binds the socket when its file is no longer this server's: gone
// (another mo TUI started and exited, removing it; a cleanup), or a socket
// nobody answers on (one that was killed). The listener this server still
// holds then reaches no one, so hooks and `mo restart` would fail while the
// TUI looks fine. A socket another server answers on is left to it.
// Reports whether it re-bound. Cheap when nothing changed: one Lstat.
func (s *Server) Heal() (bool, error) {
	select {
	case <-s.done:
		return false, nil
	default:
	}
	s.mu.Lock()
	bound := s.bound
	s.mu.Unlock()
	if info, err := os.Lstat(s.socketPath); err == nil {
		if bound != nil && os.SameFile(info, bound) {
			return false, nil
		}
		if info.Mode()&os.ModeSocket == 0 || s.answered() {
			return false, nil
		}
	}
	if err := s.bind(); err != nil {
		return false, err
	}
	return true, nil
}

// maxConns caps the connections handled at once: hooks connect, write a
// line and hang up, so more than this is a flood.
const maxConns = 64

// Stop shuts down the server and cleans up. Safe to call more than once
// (the TUI stops it explicitly before re-exec'ing on restart, and again via
// defer if that exec fails). The socket file is removed only if it is still
// this server's own, never one another server has bound since.
func (s *Server) Stop() {
	s.stopOnce.Do(func() {
		close(s.done)
		s.mu.Lock()
		ln, bound := s.listener, s.bound
		s.mu.Unlock()
		if ln != nil {
			ln.Close()
		}
		s.wg.Wait()
		if info, err := os.Lstat(s.socketPath); err == nil && bound != nil && os.SameFile(info, bound) {
			os.Remove(s.socketPath)
		}
	})
}

// Messages returns the channel to receive notifications from.
func (s *Server) Messages() <-chan Notification {
	return s.msgChan
}

// acceptLoop serves one listener until it is closed: by Stop, or by Heal
// replacing it.
func (s *Server) acceptLoop(ln net.Listener) {
	defer s.wg.Done()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-s.done:
				return
			default:
				continue
			}
		}
		if !samePeer(conn) {
			conn.Close()
			continue
		}
		select {
		case s.slots <- struct{}{}:
		default:
			conn.Close() // flooded: drop it rather than queue goroutines
			continue
		}
		s.wg.Add(1)
		go func() {
			defer func() { <-s.slots }()
			s.handleConn(conn)
		}()
	}
}

// hookInput is the JSON structure sent by the notify-hook.sh script.
type hookInput struct {
	HookInput   json.RawMessage `json:"hook_input"`
	SessionID   string          `json:"session_id"`
	ProjectPath string          `json:"project_path"`
	TmuxPane    string          `json:"tmux_pane"`
	Timestamp   string          `json:"timestamp"`
	Type        string          `json:"type"` // direct type field for stop hook
	// HookEventName marks a V2 message from status-hook.sh.
	HookEventName string `json:"hook_event_name"`
}

// claudeHookPayload is the JSON Claude provides to notification hooks on stdin.
type claudeHookPayload struct {
	Message          string `json:"message"`
	NotificationType string `json:"notificationType"`
}

func (s *Server) handleConn(conn net.Conn) {
	defer s.wg.Done()
	defer conn.Close()

	conn.SetDeadline(time.Now().Add(5 * time.Second))

	scanner := bufio.NewScanner(conn)
	// A PreToolUse payload carries the tool's whole input (e.g. a Write's
	// file content), so lines can be far beyond bufio's 64KB default.
	scanner.Buffer(make([]byte, 0, 64*1024), maxMessageSize)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var input hookInput
		if err := json.Unmarshal(line, &input); err != nil {
			continue
		}

		// V2 hook messages are interpreted by status.ParseHookPayload, not
		// here — pass them through whole.
		if input.HookEventName != "" {
			s.deliver(Notification{
				Type:        NotifyHookEvent,
				SessionID:   input.SessionID,
				ProjectPath: input.ProjectPath,
				TmuxPane:    input.TmuxPane,
				Timestamp:   time.Now(),
				Raw:         append([]byte(nil), line...),
			})
			continue
		}

		notif := Notification{
			SessionID:   input.SessionID,
			ProjectPath: input.ProjectPath,
			TmuxPane:    input.TmuxPane,
			Timestamp:   time.Now(),
		}

		// Parse timestamp if provided
		if input.Timestamp != "" {
			if t, err := time.Parse(time.RFC3339, input.Timestamp); err == nil {
				notif.Timestamp = t
			}
		}

		// Determine notification type
		if input.Type != "" {
			// Direct type (from stop hook)
			notif.Type = NotificationType(input.Type)
		} else if len(input.HookInput) > 0 {
			// Parse Claude's hook payload
			var payload claudeHookPayload
			if err := json.Unmarshal(input.HookInput, &payload); err == nil {
				notif.Type = NotificationType(payload.NotificationType)
				notif.Message = payload.Message
			}
		}

		if notif.Type == "" {
			continue
		}
		s.deliver(notif)
	}
}

func (s *Server) deliver(n Notification) {
	select {
	case s.msgChan <- n:
	default:
		// Drop if channel is full
	}
}
