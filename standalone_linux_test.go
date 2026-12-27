package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestStandaloneCertificateSelection(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := certificatePaths(dir, "", ""); err == nil {
		t.Fatal("missing certificates accepted")
	}
	for _, file := range []string{"example.pem", "example.key", "unrelated.pem"} {
		must(t, os.WriteFile(filepath.Join(dir, file), nil, 0600))
	}
	c, k, err := certificatePaths(dir, "", "")
	must(t, err)
	if c != filepath.Join(dir, "example.pem") || k != filepath.Join(dir, "example.key") {
		t.Fatal("wrong certificate selected")
	}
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
	delete(m.spaces, id)
	if m.nextSlot() != 1 {
		t.Fatal("missing free account")
	}
	if err := stopAccount(0); err == nil {
		t.Fatal("accepted non-workspace UID")
	}
}
