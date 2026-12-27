package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLocalSpaceStateAndAccountReuse(t *testing.T) {
	base, homes := t.TempDir(), t.TempDir()
	s := &localSpace{ID: "cs-0123456789abcdef01234567", Slot: 1, Active: true,
		Spec: resources{CPU: 1, Memory: 512, Network: true, Expires: now() + 600000}}
	dir := filepath.Join(base, s.ID)
	restore := func() *standaloneManager {
		t.Helper()
		m := &standaloneManager{spaces: make(map[string]*localSpace)}
		must(t, m.loadSpaces(base, homes))
		return m
	}

	if err := s.saveState(dir, false, true); err == nil || !s.Active || s.Deleting {
		t.Fatal("failed write changed the live state")
	}
	must(t, os.Mkdir(dir, 0700))
	must(t, s.saveState(dir, false, false))
	m := restore()
	stopped := m.spaces[s.ID]
	if stopped == nil || stopped.Active || stopped.Deleting || stopped.Spec != s.Spec ||
		stopped.uid() != s.uid() || m.nextSlot() != 2 {
		t.Fatal("stopped space lost its state or released its account")
	}
	must(t, stopped.saveState(dir, true, false))
	if resumed := restore().spaces[s.ID]; resumed == nil || !resumed.Active || resumed.Spec != s.Spec {
		t.Fatal("resuming changed the deadline or resources")
	}
	must(t, stopped.saveState(dir, false, true))
	m = restore()
	if pending := m.spaces[s.ID]; pending == nil || !pending.Deleting || m.nextSlot() != 2 {
		t.Fatal("account released before cleanup")
	}
	must(t, removeSpaceIdentity(dir))
	must(t, removeSpaceIdentity(dir)) // A retry after an interrupted response.
	if m = restore(); len(m.spaces) != 0 || m.nextSlot() != 1 {
		t.Fatal("deleted space still occupies an account")
	}
}

func TestLocalSpaceInterruptedIdentityRemoval(t *testing.T) {
	base, homes := t.TempDir(), t.TempDir()
	id := "cs-0123456789abcdef01234567"
	live := filepath.Join(base, id)
	retired := filepath.Join(base, retiredSpacePrefix+id)
	must(t, os.Mkdir(live, 0700))
	must(t, os.WriteFile(filepath.Join(live, "host"), []byte("fixture"), 0600))
	m := &standaloneManager{spaces: make(map[string]*localSpace)}
	if err := m.loadSpaces(base, homes); err == nil {
		t.Fatal("unmarked incomplete identity was silently ignored")
	}
	// Simulate a crash after retiring the directory and unlinking state.json.
	must(t, os.Rename(live, retired))
	unrelated := filepath.Join(base, retiredSpacePrefix+"cloud")
	must(t, os.Mkdir(unrelated, 0700))
	must(t, m.loadSpaces(base, homes))
	if _, err := os.Stat(retired); !os.IsNotExist(err) {
		t.Fatalf("incomplete deletion was not finished: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("cleanup removed an unrelated directory: %v", err)
	}
}

func TestLocalSpaceOrphanedHome(t *testing.T) {
	base, homes := t.TempDir(), t.TempDir()
	id := "cs-0123456789abcdef01234567"
	home := filepath.Join(homes, id)
	retired := filepath.Join(base, retiredSpacePrefix+id)
	must(t, os.Mkdir(home, 0700))
	must(t, os.Mkdir(retired, 0700))
	file := filepath.Join(home, "proof")
	must(t, os.WriteFile(file, []byte("preserve"), 0600))
	m := &standaloneManager{spaces: make(map[string]*localSpace)}
	if err := m.loadSpaces(base, homes); err == nil {
		t.Fatal("missing identity made an occupied account available for reuse")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "preserve" {
		t.Fatal("orphaned home was changed")
	}
	if _, err := os.Stat(retired); err != nil {
		t.Fatal("partially restored identity was erased despite inconsistent backup")
	}
}
