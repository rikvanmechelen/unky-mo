package web

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// handleTranscript streams a session's conversation as Server-Sent Events:
// the full existing backlog first, then a "transcript" event per new
// JSONL message as the session continues, until the client disconnects.
// Every event payload is the original JSONL line verbatim (see
// transcript.go) — the browser switches on its own "type" field.
func (s *Server) handleTranscript(w http.ResponseWriter, r *http.Request) {
	windowID := r.PathValue("windowID")
	jsonlPath, sessionID, _, ok := s.resolveSession(windowID)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Errorf("no live session for window %s", windowID))
		return
	}

	s.streamTranscript(w, r, sessionID, jsonlPath)
}

// streamTranscript subscribes to the JSONL file at path (under hub key
// key) and streams it as "transcript" events until the client goes away.
func (s *Server) streamTranscript(w http.ResponseWriter, r *http.Request, key, path string) {
	backlog, ch, unsubscribe, err := s.transcripts.subscribe(key, path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Vary", "Accept-Encoding")
	rc := http.NewResponseController(w)

	// The backlog is the whole session, megabytes of JSON that compress
	// 3-4x, and on a phone it's what a session switch waits for. Level 1:
	// the stream is made per request, and higher levels save little more.
	// The compressor is flushed with every write the browser should see.
	var out io.Writer = w
	flush := func() { _ = rc.Flush() }
	if acceptsGzip(r) {
		w.Header().Set("Content-Encoding", "gzip")
		zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		defer zw.Close()
		out = zw
		flush = func() {
			_ = zw.Flush()
			_ = rc.Flush()
		}
	}

	// Every line carries an id (its number in the stream and a hash of
	// it). A reconnecting EventSource sends the last one back as
	// Last-Event-ID (the chat view's own reconnect as ?after=), and the
	// stream resumes after that line instead of replaying the session: a
	// proxy closing long streams (Cloud Run's request timeout) costs
	// nothing. A line that no longer matches (the file was rewritten)
	// gets "resync": the browser starts over.
	start, ok := resumePoint(r, backlog)
	if !ok {
		fmt.Fprint(out, "event: resync\ndata: {}\n\n")
		flush()
		return
	}
	n := start
	send := func(msg json.RawMessage) {
		n++
		fmt.Fprintf(out, "id: %s\nevent: transcript\ndata: %s\n\n", streamID(n, msg), msg)
	}
	for _, msg := range backlog[start:] {
		send(msg)
	}
	// Tells the browser the stored history is complete, so it can render it
	// in one go instead of line by line.
	fmt.Fprint(out, "event: caught-up\ndata: {}\n\n")
	flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg, ok := <-ch:
			if !ok {
				// Disconnected for falling behind (see fanOut): start over.
				fmt.Fprint(out, "event: resync\ndata: {}\n\n")
				flush()
				return
			}
			send(msg)
			flush()
		}
	}
}

// streamID is line n's event id: "n-<hash of the line>".
func streamID(n int, msg json.RawMessage) string {
	h := fnv.New64a()
	h.Write(msg)
	return fmt.Sprintf("%d-%016x", n, h.Sum64())
}

// resumePoint is how many backlog lines the client already has: 0 for a
// fresh stream, n when its last id names line n as the backlog has it.
// false when the id doesn't match the backlog (resync).
func resumePoint(r *http.Request, backlog []json.RawMessage) (int, bool) {
	// The header wins: once the chat view reopened a stream with ?after=,
	// the browser's own later reconnects keep that URL but send the newer
	// Last-Event-ID.
	last := r.Header.Get("Last-Event-ID")
	if last == "" {
		last = r.URL.Query().Get("after")
	}
	if last == "" {
		return 0, true
	}
	num, _, found := strings.Cut(last, "-")
	n, err := strconv.Atoi(num)
	if !found || err != nil || n < 1 || n > len(backlog) || streamID(n, backlog[n-1]) != last {
		return 0, false
	}
	return n, true
}
