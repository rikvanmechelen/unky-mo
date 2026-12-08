package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/rvanmech/unky-mo/internal/status"
)

// transcriptCursor tracks how much of a session's JSONL file has already
// been read and forwarded. readNew() is stateless except for the offset:
// calling it repeatedly as the file grows returns only the lines appended
// since the previous call. A fresh cursor (offset 0) reads the entire file
// — this is deliberately the same code path used for "give me the full
// backlog" and "give me what's new," so there is exactly one read/parse/
// filter path to reason about.
type transcriptCursor struct {
	path    string
	offset  int64
	partial []byte // bytes of a trailing line with no terminating '\n' yet
}

func newTranscriptCursor(path string) *transcriptCursor {
	return &transcriptCursor{path: path}
}

// forwardedSystemSubtypes are the "system" lines the chat view renders as
// meta rows (turn timing, slash-command output, scheduled wakeups). Every
// other system line — hook summaries and whatever Claude Code adds next —
// stays server-side.
var forwardedSystemSubtypes = map[string]bool{
	"turn_duration":       true,
	"local_command":       true,
	"scheduled_task_fire": true,
}

// linkStub stands in for a JSONL line the chat view doesn't render but whose
// place in the conversation tree it needs.
type linkStub struct {
	Type       string  `json:"type"`
	UUID       string  `json:"uuid"`
	ParentUUID *string `json:"parentUuid"`
	// LogicalParentUUID links a compaction boundary (which starts a new
	// root, parentUuid null) back to the conversation it summarises.
	LogicalParentUUID string `json:"logicalParentUuid,omitempty"`
}

// readNew reads any bytes appended to the file since the last call (or
// since construction, for a fresh cursor), splits them into complete lines,
// and returns the ones forwarded to the browser: user and assistant lines,
// plus system lines whose subtype is in forwardedSystemSubtypes, queue-operation lines
// and queued_command attachments, verbatim;
// any other line with a uuid becomes a linkStub. An
// incomplete trailing line (the
// file was read mid-write) is held and prefixed onto the next call's data
// rather than returned or dropped.
func (c *transcriptCursor) readNew() ([]json.RawMessage, error) {
	return c.read(-1)
}

// readUpTo is readNew reading no further than byte limit of the file.
func (c *transcriptCursor) readUpTo(limit int64) ([]json.RawMessage, error) {
	return c.read(limit)
}

// read is readNew up to byte limit, or to the end when limit < 0.
func (c *transcriptCursor) read(limit int64) ([]json.RawMessage, error) {
	f, err := os.Open(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		// A just-launched session has no transcript until its first turn
		// is written — that's "nothing yet", not an error.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() < c.offset {
		// Unexpected truncation/rotation — JSONL session files are
		// append-only in normal operation, so this should not happen, but
		// restart from scratch rather than erroring the whole subscriber.
		c.offset = 0
		c.partial = nil
	}

	if _, err := f.Seek(c.offset, io.SeekStart); err != nil {
		return nil, err
	}
	var src io.Reader = f
	if limit >= 0 {
		src = io.LimitReader(f, max(limit-c.offset, 0))
	}
	chunk, err := io.ReadAll(src)
	if err != nil {
		return nil, err
	}
	c.offset += int64(len(chunk))

	data := append(c.partial, chunk...)
	lines := bytes.Split(data, []byte("\n"))
	complete := lines[:len(lines)-1]
	if len(data) > 0 && data[len(data)-1] == '\n' {
		c.partial = nil
	} else {
		c.partial = append([]byte(nil), lines[len(lines)-1]...)
	}

	var out []json.RawMessage
	for _, line := range complete {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var envelope struct {
			Type       string          `json:"type"`
			Subtype    string          `json:"subtype"`
			UUID       string          `json:"uuid"`
			ParentUUID *string         `json:"parentUuid"`
			Logical    string          `json:"logicalParentUuid"`
			Attachment json.RawMessage `json:"attachment"`
		}
		if json.Unmarshal(line, &envelope) != nil {
			continue
		}
		switch {
		case envelope.Type == "user" || envelope.Type == "assistant":
			out = append(out, slimLine(line))
			continue
		case envelope.Type == "system" && forwardedSystemSubtypes[envelope.Subtype]:
		case envelope.Type == "queue-operation":
			// Not part of the conversation (no uuid), but it's how the
			// chat view knows what Claude has queued (queue-model.js).
		case envelope.Type == "attachment" && attachmentType(envelope.Attachment) == "queued_command":
			// A message Claude read in the middle of a turn: the user's,
			// another session's, a subagent's. This line is its only record.
		case envelope.UUID != "":
			// Not shown, but part of the conversation tree (attachments,
			// hook summaries…): forward just its link so the browser can
			// walk parentUuid chains through it to find the active branch.
			stub, _ := json.Marshal(linkStub{Type: "link", UUID: envelope.UUID, ParentUUID: envelope.ParentUUID, LogicalParentUUID: envelope.Logical})
			out = append(out, json.RawMessage(stub))
			continue
		default:
			continue
		}
		out = append(out, json.RawMessage(append([]byte(nil), line...)))
	}
	return out, nil
}

// slimLine returns a copy of a user or assistant line without the bulk the
// chat view never shows, which on a phone is most of what a session switch
// waits for (plan: docs/plans/transcript-load.md):
//   - A tool result's images. A Read of an image keeps it twice, base64 in
//     the tool_result's content and again in toolUseResult.file, ~600 KB
//     each: 53 of 59 MB of one session's replay. The tool_result's image
//     block keeps its media type, with source.type "omitted"; the browser
//     fetches the image itself from /tool-image when its card opens. Images
//     pasted into a prompt (top-level content blocks) stay.
//   - A thinking block's signature and a redacted thinking block's data:
//     opaque base64 that doesn't compress, 1.5 MB of another session's 10 MB.
//     The chat skips thinking blocks.
//
// A line with nothing to drop comes back byte for byte.
func slimLine(line []byte) json.RawMessage {
	keep := json.RawMessage(append([]byte(nil), line...))
	if !bytes.Contains(line, []byte(`"base64"`)) && !bytes.Contains(line, []byte(`"signature"`)) &&
		!bytes.Contains(line, []byte(`"redacted_thinking"`)) {
		return keep
	}
	var msg map[string]json.RawMessage
	if json.Unmarshal(line, &msg) != nil {
		return keep
	}
	changed := dropFileCopy(msg)
	if slimContent(msg) {
		changed = true
	}
	if !changed {
		return keep
	}
	out, err := json.Marshal(msg)
	if err != nil {
		return keep
	}
	return out
}

// dropFileCopy removes toolUseResult.file.base64 from a parsed line.
func dropFileCopy(msg map[string]json.RawMessage) bool {
	var result map[string]json.RawMessage
	if json.Unmarshal(msg["toolUseResult"], &result) != nil {
		return false
	}
	var file map[string]json.RawMessage
	if json.Unmarshal(result["file"], &file) != nil || file["base64"] == nil {
		return false
	}
	delete(file, "base64")
	result["file"], _ = json.Marshal(file)
	msg["toolUseResult"], _ = json.Marshal(result)
	return true
}

// slimContent drops tool results' image data and thinking signatures from a
// parsed line's message.content.
func slimContent(msg map[string]json.RawMessage) bool {
	var message map[string]json.RawMessage
	var content []map[string]json.RawMessage
	if json.Unmarshal(msg["message"], &message) != nil || json.Unmarshal(message["content"], &content) != nil {
		return false
	}
	changed := false
	for _, block := range content {
		switch string(block["type"]) {
		case `"thinking"`:
			if block["signature"] != nil {
				delete(block, "signature")
				changed = true
			}
		case `"redacted_thinking"`:
			if block["data"] != nil {
				delete(block, "data")
				changed = true
			}
		case `"tool_result"`:
			if omitImages(block) {
				changed = true
			}
		}
	}
	if !changed {
		return false
	}
	message["content"], _ = json.Marshal(content)
	msg["message"], _ = json.Marshal(message)
	return true
}

// omitImages replaces the data of a tool_result block's base64 images with
// {type: "omitted", media_type}.
func omitImages(block map[string]json.RawMessage) bool {
	var inner []map[string]json.RawMessage
	if json.Unmarshal(block["content"], &inner) != nil {
		return false
	}
	changed := false
	for _, b := range inner {
		var src struct {
			Type      string          `json:"type"`
			MediaType json.RawMessage `json:"media_type"`
		}
		if string(b["type"]) != `"image"` || json.Unmarshal(b["source"], &src) != nil || src.Type != "base64" {
			continue
		}
		omitted := map[string]json.RawMessage{"type": json.RawMessage(`"omitted"`)}
		if src.MediaType != nil {
			omitted["media_type"] = src.MediaType
		}
		b["source"], _ = json.Marshal(omitted)
		changed = true
	}
	if changed {
		block["content"], _ = json.Marshal(inner)
	}
	return changed
}

// attachmentType is an attachment line's attachment.type, or "" when the
// field isn't an object with one.
func attachmentType(raw json.RawMessage) string {
	var a struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return ""
	}
	return a.Type
}

// transcriptHub fans out live-tailed JSONL messages to any number of SSE
// subscribers per Claude session. Unlike the terminal mirror this replaced,
// "give me full history" is just "read the file from the start" — cheap and
// safe to do independently per subscriber — so only the live-tail half
// (advancing past what's already been read) needs to be shared.
type transcriptHub struct {
	watcher *status.Watcher
	// manual leaves the watcher off: changes come only through
	// onFileChange (tests that feed them by hand).
	manual bool

	mu       sync.Mutex
	sessions map[string]*transcriptSession // keyed by Claude session ID
}

type transcriptSession struct {
	cursor      *transcriptCursor
	subscribers map[chan json.RawMessage]struct{}
}

func newTranscriptHub() *transcriptHub {
	return &transcriptHub{sessions: make(map[string]*transcriptSession)}
}

// ensureWatcher starts the file watcher on the first subscription rather
// than when the hub is made: each watcher is an inotify instance, and a
// process (or a test binary making a server per test) that never streams a
// transcript shouldn't hold one. Linux caps them per user (128 by default),
// so the test suite ran out in CI and live tailing silently stopped. A
// failure is retried on the next subscription. Called with h.mu held.
func (h *transcriptHub) ensureWatcher() {
	if h.watcher != nil || h.manual {
		return
	}
	w, err := status.NewWatcher(h.onFileChange)
	if err != nil {
		// Must not crash `mo web`: the backlog still streams, live tailing
		// doesn't until a later subscription gets a watcher.
		log.Printf("transcript hub: fsnotify unavailable, live updates disabled: %v", err)
		return
	}
	h.watcher = w
}

// subscribe returns the full current backlog for sessionID/path plus a
// channel that receives newly-appended messages, and an unsubscribe func
// that must be called exactly once when the caller (an SSE handler) is done.
//
// The backlog is read under the hub's lock, after the shared cursor has
// caught up with the file: every line is then either in the backlog or
// still ahead of the cursor (a line can be in both, which the browser
// already drops by uuid, but never in neither).
func (h *transcriptHub) subscribe(sessionID, path string) (backlog []json.RawMessage, ch chan json.RawMessage, unsubscribe func(), err error) {
	h.mu.Lock()
	ts, ok := h.sessions[sessionID]
	if ok {
		// Hand the existing subscribers what the cursor hasn't read yet,
		// so it sits at (or before) the end of the backlog read below.
		h.fanOut(ts)
	} else {
		ts = &transcriptSession{
			cursor:      newTranscriptCursor(path),
			subscribers: make(map[chan json.RawMessage]struct{}),
		}
		_, _ = ts.cursor.readNew()
	}
	// The backlog ends exactly where the hub's cursor is (its complete
	// lines; a partial one comes live once finished): every later line
	// reaches ch, none twice, so a stream's lines are numbered the same on
	// every connection (streamTranscript's ids).
	backlog, err = newTranscriptCursor(path).readUpTo(ts.cursor.offset - int64(len(ts.cursor.partial)))
	if err != nil {
		h.mu.Unlock()
		return nil, nil, nil, err
	}
	if !ok {
		h.sessions[sessionID] = ts
		// The watcher watches the transcript's directory, which won't exist
		// yet for a session just launched in a checkout Claude has never run
		// in (e.g. a fresh worktree) — fsnotify can't watch a missing dir,
		// and live updates would silently never arrive. Create it, exactly
		// as Claude itself would on its first write.
		ensureTranscriptDir(path)
		h.ensureWatcher()
		if h.watcher != nil {
			h.watcher.WatchSession(sessionID, path)
		}
	}
	ch = make(chan json.RawMessage, 256) // generous: a turn is a handful of JSONL lines, not a byte stream
	ts.subscribers[ch] = struct{}{}
	h.mu.Unlock()

	unsubscribe = func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		ts, ok := h.sessions[sessionID]
		if !ok {
			return
		}
		if _, ok := ts.subscribers[ch]; ok {
			delete(ts.subscribers, ch)
			close(ch)
		}
		if len(ts.subscribers) == 0 {
			delete(h.sessions, sessionID)
			if h.watcher != nil {
				h.watcher.UnwatchSession(sessionID)
			}
		}
	}
	return backlog, ch, unsubscribe, nil
}

// ensureTranscriptDir creates path's parent directory when it's missing,
// but only under an existing ~/.claude/projects-style root — never builds a
// whole tree from nothing.
func ensureTranscriptDir(path string) {
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); err == nil {
		return
	}
	if _, err := os.Stat(filepath.Dir(dir)); err != nil {
		return
	}
	_ = os.Mkdir(dir, 0o755)
}

func (h *transcriptHub) onFileChange(sessionID, _ string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ts, ok := h.sessions[sessionID]; ok {
		h.fanOut(ts)
	}
}

// fanOut sends the lines appended since the cursor last read to every
// subscriber. One whose buffer is full (a phone in the background, a
// stalled connection) is disconnected rather than sent a stream with holes
// in it: its channel is closed, and the handler tells the browser to
// reconnect, which replays the file. Must be called with h.mu held.
func (h *transcriptHub) fanOut(ts *transcriptSession) {
	msgs, err := ts.cursor.readNew()
	if err != nil || len(msgs) == 0 {
		return
	}
	for ch := range ts.subscribers {
		for _, msg := range msgs {
			select {
			case ch <- msg:
				continue
			default:
			}
			delete(ts.subscribers, ch)
			close(ch)
			break
		}
	}
}
