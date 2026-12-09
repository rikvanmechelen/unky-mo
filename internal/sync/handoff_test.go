package sync

import (
	"encoding/json"
	"testing"
	"time"
)

// "Continue on another machine": the push says which machine it's from and
// which one should continue it. The hand-off lives in the synced session's
// metadata, so the target finds it even if the browser never got there.

func TestPushWithHandoff(t *testing.T) {
	_, syncDir, checkout := multiFixture(t, "sess-aaaa1111")
	if _, err := PushWith("alpha", checkout, syncDir, "sess-aaaa1111", PushOptions{Machine: "aaaa", HandoffTo: "bbbb"}); err != nil {
		t.Fatal(err)
	}
	m := sessionIDs(t, syncDir, "alpha")["sess-aaaa1111"]
	if m.Machine != "aaaa" || m.HandoffTo != "bbbb" || m.HandoffAt.IsZero() {
		t.Fatalf("meta = %+v", m)
	}
	// The next push (from anywhere) replaces the hand-off.
	if _, err := PushWith("alpha", checkout, syncDir, "sess-aaaa1111", PushOptions{Machine: "aaaa"}); err != nil {
		t.Fatal(err)
	}
	if m := sessionIDs(t, syncDir, "alpha")["sess-aaaa1111"]; m.HandoffTo != "" || !m.HandoffAt.IsZero() {
		t.Errorf("hand-off survived a push: %+v", m)
	}
}

// The target clears its hand-off once it has the session; the rest of the
// metadata (and the push time) stays.
func TestClearHandoff(t *testing.T) {
	_, syncDir, checkout := multiFixture(t, "sess-aaaa1111")
	if _, err := PushWith("alpha", checkout, syncDir, "sess-aaaa1111", PushOptions{Machine: "aaaa", HandoffTo: "bbbb"}); err != nil {
		t.Fatal(err)
	}
	before := sessionIDs(t, syncDir, "alpha")["sess-aaaa1111"]
	if err := ClearHandoff(syncDir, "alpha", "sess-aaaa1111"); err != nil {
		t.Fatal(err)
	}
	after := sessionIDs(t, syncDir, "alpha")["sess-aaaa1111"]
	if after.HandoffTo != "" || !after.HandoffAt.IsZero() || !after.PushedAt.Equal(before.PushedAt) || after.Machine != "aaaa" {
		t.Errorf("after clearing: %+v (before %+v)", after, before)
	}
	if err := ClearHandoff(syncDir, "alpha", "sess-aaaa1111"); err != nil {
		t.Errorf("clearing twice: %v", err)
	}
	if err := ClearHandoff(syncDir, "alpha", "sess-nope0000"); err == nil {
		t.Error("an unknown session: want an error")
	}
}

// Older mo versions read the metadata as JSON into the old struct: the new
// fields must not break that, and old metadata reads with them empty.
func TestHandoffFieldsAreOptional(t *testing.T) {
	type oldMeta struct {
		SessionID   string    `json:"session_id"`
		Title       string    `json:"title"`
		ProjectName string    `json:"project_name"`
		Hostname    string    `json:"hostname"`
		PushedAt    time.Time `json:"pushed_at"`
	}
	b, _ := json.Marshal(SessionMeta{SessionID: "s", ProjectName: "p", Machine: "aaaa", HandoffTo: "bbbb", HandoffAt: time.Now()})
	var old oldMeta
	if err := json.Unmarshal(b, &old); err != nil || old.SessionID != "s" {
		t.Errorf("old reader: %v %+v", err, old)
	}
	b, _ = json.Marshal(oldMeta{SessionID: "s", ProjectName: "p"})
	var m SessionMeta
	if err := json.Unmarshal(b, &m); err != nil || m.HandoffTo != "" || !m.HandoffAt.IsZero() {
		t.Errorf("new reader of old meta: %v %+v", err, m)
	}
	// No hand-off: the fields aren't written at all.
	b, _ = json.Marshal(SessionMeta{SessionID: "s"})
	var raw map[string]any
	json.Unmarshal(b, &raw)
	for _, k := range []string{"handoff_to", "handoff_at", "machine"} {
		if _, ok := raw[k]; ok {
			t.Errorf("%s written without a value: %s", k, b)
		}
	}
}
