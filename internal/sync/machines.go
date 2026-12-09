package sync

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Machine records: each machine that runs mo web with sync writes who it is
// (its mo web machine id, name, and the addresses browsers reach it at) to
// the sync repo, so "Continue on…" can list every machine that syncs, not
// only the ones a browser's launcher has met. Encrypted like the sessions
// (the file name is an HMAC of the id, the content AES-GCM), in their own
// directory, which session readers (and older mo versions) skip.

const machinesDir = "machines"

// machineRefresh: an unchanged record is rewritten (and pushed) at most
// this often, to keep SeenAt meaningful without a commit per start.
const machineRefresh = 24 * time.Hour

// MachineRecord is one machine in the sync repo.
type MachineRecord struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Addrs  []string  `json:"addrs"`
	SeenAt time.Time `json:"seen_at"`
}

func machineFile(key Key, id string) string {
	return DirHash(key, "machine\x00"+id) + ".enc"
}

func adMachine(file string) []byte { return []byte("machine:" + file) }

func isMachineID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// RegisterMachine writes this machine's record, committed and pushed,
// unless the same name and addresses were written within machineRefresh.
func RegisterMachine(syncDir string, m MachineRecord) error {
	if !isMachineID(m.ID) {
		return fmt.Errorf("not a machine id: %q", m.ID)
	}
	if err := ensureRepo(syncDir); err != nil {
		return err
	}
	key, err := LoadKey()
	if err != nil {
		return err
	}
	file := machineFile(key, m.ID)
	path := filepath.Join(syncDir, machinesDir, file)
	m.Addrs = slices.Compact(slices.Sorted(slices.Values(m.Addrs)))
	if old, err := readMachine(key, path, file); err == nil &&
		old.Name == m.Name && slices.Equal(old.Addrs, m.Addrs) && time.Since(old.SeenAt) < machineRefresh {
		return nil
	}
	m.SeenAt = time.Now()
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	envelope, err := Encrypt(key, b, adMachine(file))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, envelope, 0o644); err != nil {
		return err
	}
	return commitAndPush(syncDir)
}

// ListMachines reads the machine records here (no fetch).
func ListMachines(syncDir string) ([]MachineRecord, error) {
	if err := ensureRepo(syncDir); err != nil {
		return nil, err
	}
	key, err := LoadKey()
	if err != nil {
		return nil, err
	}
	files, err := os.ReadDir(filepath.Join(syncDir, machinesDir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []MachineRecord
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".enc") {
			continue
		}
		m, err := readMachine(key, filepath.Join(syncDir, machinesDir, f.Name()), f.Name())
		if err != nil || !isMachineID(m.ID) {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func readMachine(key Key, path, file string) (MachineRecord, error) {
	var m MachineRecord
	envelope, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	b, err := Decrypt(key, envelope, adMachine(file))
	if err != nil {
		return m, err
	}
	err = json.Unmarshal(b, &m)
	return m, err
}
