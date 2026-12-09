package sync

import (
	"os"
	"path/filepath"
	"testing"
)

// Machines record themselves in the sync repo (id, name, the addresses
// they're reached at), so "Continue on…" can list every machine that
// syncs, whatever the browser's launcher knows. Older mo versions ignore
// the records: they only read session directories.

func TestMachineRecords(t *testing.T) {
	_, syncDir, _ := multiFixture(t)
	a := MachineRecord{ID: "11111111111111111111111111111111", Name: "laptop", Addrs: []string{"https://laptop.local:7890"}}
	b := MachineRecord{ID: "22222222222222222222222222222222", Name: "GCP", Addrs: []string{"https://unky-mo.run.app"}}
	for _, m := range []MachineRecord{a, b} {
		if err := RegisterMachine(syncDir, m); err != nil {
			t.Fatal(err)
		}
	}
	// Updating a record replaces it.
	b.Addrs = append(b.Addrs, "https://10.0.0.5:7890")
	if err := RegisterMachine(syncDir, b); err != nil {
		t.Fatal(err)
	}
	got, err := ListMachines(syncDir)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]MachineRecord{}
	for _, m := range got {
		byID[m.ID] = m
	}
	if len(byID) != 2 || byID[a.ID].Name != "laptop" || len(byID[b.ID].Addrs) != 2 || byID[b.ID].SeenAt.IsZero() {
		t.Errorf("records = %+v", got)
	}
	// Sessions don't see them, and they're encrypted: no name in the file.
	if list, _ := ListLocal(syncDir); len(list) != 1 {
		t.Errorf("sessions = %v", list)
	}
	files, _ := filepath.Glob(filepath.Join(syncDir, machinesDir, "*"))
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		if containsBytes(raw, "laptop") || containsBytes(raw, "GCP") {
			t.Errorf("%s holds a name in the clear", f)
		}
	}
	// An unchanged record isn't written (and pushed) again.
	before := gitOut(t, syncDir, "rev-parse", "HEAD")
	if err := RegisterMachine(syncDir, byID[a.ID]); err != nil {
		t.Fatal(err)
	}
	if after := gitOut(t, syncDir, "rev-parse", "HEAD"); after != before {
		t.Error("an unchanged record made a commit")
	}
	if err := RegisterMachine(syncDir, MachineRecord{ID: "nope"}); err == nil {
		t.Error("a bad id: want an error")
	}
}

func containsBytes(b []byte, s string) bool {
	return len(s) > 0 && string(b) != "" && indexOf(string(b), s) >= 0
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
