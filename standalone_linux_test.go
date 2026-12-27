package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStandaloneMountInfo(t *testing.T) {
	const config = "48 30 8:1 /app /config rw,nosuid shared:11 - ext4 /dev/sda1 rw\n"
	const ssl = "49 30 8:1 /keys /ssl ro,relatime - ext4 /dev/sda1 rw\n"
	must(t, checkMountInfo(config+ssl))
	for _, mounts := range []string{
		config,
		ssl,
		strings.Replace(config, "rw,", "ro,", 1) + ssl,
		config + strings.Replace(ssl, "ro,", "rw,", 1),
		strings.Replace(config, "ext4", "tmpfs", 1) + ssl,
		strings.Replace(config, "ext4", "ramfs", 1) + ssl,
	} {
		if checkMountInfo(mounts) == nil {
			t.Errorf("invalid mount configuration accepted: %s", mounts)
		}
	}
}

func TestStandaloneCertificateSelection(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := certificatePaths(dir, "", ""); err == nil {
		t.Fatal("missing certificates accepted")
	}
	for _, file := range []string{"example.pem", "example.key", "unrelated.pem"} {
		must(t, os.WriteFile(filepath.Join(dir, file), nil, 0600))
	}
	must(t, os.Symlink("example.pem", filepath.Join(dir, "linked.pem")))
	must(t, os.WriteFile(filepath.Join(dir, "linked.key"), nil, 0600))
	must(t, os.Symlink("example.key", filepath.Join(dir, "unrelated.key")))
	c, k, err := certificatePaths(dir, "", "")
	must(t, err)
	if c != filepath.Join(dir, "example.pem") || k != filepath.Join(dir, "example.key") {
		t.Fatal("wrong certificate selected")
	}
	must(t, os.Remove(filepath.Join(dir, "unrelated.key")))
	must(t, os.WriteFile(filepath.Join(dir, "unrelated.key"), nil, 0600))
	if _, _, err = certificatePaths(dir, "", ""); err == nil {
		t.Fatal("ambiguous certificates accepted")
	}
	if _, _, err = certificatePaths(dir, c, k); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "/etc/passwd", dir + "/../key", dir + "/sub/key"} {
		if _, _, err = certificatePaths(dir, c, bad); err == nil {
			t.Fatalf("unexpected key path %q accepted", bad)
		}
	}
}

func TestStandaloneMissingDatabaseAndKey(t *testing.T) {
	base := t.TempDir()
	for _, dir := range []string{"private/cloud", "workspaces/cloud", "logs", "data"} {
		must(t, os.MkdirAll(filepath.Join(base, dir), 0700))
	}
	for _, file := range []string{"private/cloud/state.json", "private/manager.log", "data/service.lock", "logs/aissh.log"} {
		must(t, os.WriteFile(filepath.Join(base, file), []byte("sample"), 0600))
	}
	must(t, checkStorage(base)) // Web stopped after taking its lock, before creating the database.
	for _, name := range []string{
		"data/setup-code", "data/aissh.db-wal", "data/aissh.db-shm", "data/aissh.db-journal",
		"logs/audit-2026-01-01.jsonl", "private/cs-000000000000000000000001", "workspaces/cs-000000000000000000000001",
	} {
		path := filepath.Join(base, name)
		if strings.HasPrefix(filepath.Base(name), "cs-") {
			must(t, os.Mkdir(path, 0700))
		} else {
			must(t, os.WriteFile(path, nil, 0600))
		}
		if checkStorage(base) == nil {
			t.Errorf("accepted new database with leftover %s", name)
		}
		must(t, os.Remove(path))
	}
}

func TestStandaloneIncompleteRestore(t *testing.T) {
	base := t.TempDir()
	must(t, checkStorage(base))
	must(t, os.MkdirAll(filepath.Join(base, "private/cloud"), 0700))
	write := func(name string) {
		must(t, os.WriteFile(filepath.Join(base, name), []byte("sample"), 0600))
	}
	write("private/cloud/state.json")
	if checkStorage(base) == nil {
		t.Fatal("a missing data directory could reset the account")
	}
	must(t, os.Mkdir(filepath.Join(base, "data"), 0700))
	must(t, checkStorage(base)) // the first boot stopped before starting Web
	write("data/aissh.db")
	if checkStorage(base) == nil {
		t.Fatal("missing key accepted")
	}
	write("data/master.key")
	must(t, checkStorage(base))
	must(t, os.Truncate(filepath.Join(base, "private/cloud/state.json"), 0))
	if checkStorage(base) == nil {
		t.Fatal("empty workspace identity accepted")
	}
	write("private/cloud/state.json")
	must(t, os.Truncate(filepath.Join(base, "data/aissh.db"), 0))
	if checkStorage(base) == nil {
		t.Fatal("empty database accepted")
	}
	must(t, os.Remove(filepath.Join(base, "data/aissh.db")))
	if checkStorage(base) == nil {
		t.Fatal("missing database accepted")
	}
}

func TestStandaloneSupervisorContract(t *testing.T) {
	m := &standaloneManager{spaces: map[string]*localSpace{}}
	spec := resources{CPU: 1, Memory: 512}
	def := &localSpace{ID: "cloud", Spec: spec, Active: true}
	if !def.valid("cloud") {
		t.Fatal("default invalid")
	}
	m.spaces["cloud"] = def
	id := fmt.Sprintf("cs-%024x", 1)
	for _, req := range []managerRequest{
		{Action: "delete", ID: "cloud"},
		{Action: "create", ID: "../other", Spec: &spec},
		{Action: "create", ID: id, Spec: &resources{CPU: 0.5, Memory: 512}},
		{Action: "restart", ID: id},
		{Action: "create", ID: id, Spec: &resources{CPU: 2, Memory: 4096, Expires: now() - 1}},
	} {
		if _, err := m.operate(context.Background(), req); err == nil {
			t.Errorf("invalid request accepted: %s %s", req.Action, req.ID)
		}
	}
	for i := 1; i <= maxWorkspaces; i++ {
		slot := m.nextSlot()
		s := &localSpace{ID: fmt.Sprintf("cs-%024x", i), Slot: slot, Spec: spec}
		if slot != i || !s.valid(s.ID) || s.valid("cloud") || s.uid() != 20000+i {
			t.Fatal("invalid UID assignment")
		}
		m.spaces[s.ID] = s
	}
	if m.nextSlot() != 0 {
		t.Fatal("allocated more accounts than allowed")
	}
	// A saved start intent alone does not mean there is a runtime to restart.
	for _, active := range []bool{false, true} {
		s := m.spaces[id]
		s.Active = active
		_, err := m.operate(t.Context(), managerRequest{Action: "restart", ID: id})
		if err != errRestartNotRunning || s.Active != active || s.runtime != nil {
			t.Fatalf("restart without runtime: active=%t, err=%v", s.Active, err)
		}
	}
	delete(m.spaces, id)
	if m.nextSlot() != 1 {
		t.Fatal("missing free account")
	}
	if err := stopAccount(0); err == nil {
		t.Fatal("accepted non-workspace UID")
	}
}
