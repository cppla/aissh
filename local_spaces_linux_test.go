package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLocalSpaceInterruptedCreation(t *testing.T) {
	for _, committed := range []bool{false, true} {
		base, homes := t.TempDir(), t.TempDir()
		s := &localSpace{ID: "cloud", Active: true, Spec: resources{CPU: 1, Memory: 768}}
		stage := ".creating-" + s.ID
		private, home := filepath.Join(base, stage), filepath.Join(homes, stage)
		must(t, os.Mkdir(private, 0700))
		must(t, os.Mkdir(home, 0700))
		must(t, os.WriteFile(filepath.Join(home, ".bashrc"), []byte("initial"), 0600))
		if committed {
			must(t, s.saveState(private, true, false))
			must(t, os.Rename(private, filepath.Join(base, s.ID)))
		}
		// Retry startup twice to ensure the recovery itself is idempotent.
		for range 2 {
			m := &standaloneManager{spaces: make(map[string]*localSpace)}
			must(t, m.loadSpaces(base, homes))
			for _, path := range []string{private, home} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("staging path still present after recovery: %s", path)
				}
			}
			if (m.spaces[s.ID] != nil) != committed {
				t.Fatalf("unexpected identity after recovery, committed=%v", committed)
			}
			if committed {
				data, err := os.ReadFile(filepath.Join(homes, s.ID, ".bashrc"))
				must(t, err)
				if string(data) != "initial" {
					t.Fatal("lost initial home")
				}
			}
		}
	}
}

func TestLocalSpaceCreationConflictPreservesHomes(t *testing.T) {
	base, homes := t.TempDir(), t.TempDir()
	s := &localSpace{ID: "cs-0123456789abcdef01234567", Slot: 1, Active: true, Spec: resources{CPU: 1, Memory: 512}}
	private := filepath.Join(base, s.ID)
	must(t, os.Mkdir(private, 0700))
	must(t, s.saveState(private, true, false))
	for _, dir := range []string{s.ID, ".creating-" + s.ID} {
		must(t, os.Mkdir(filepath.Join(homes, dir), 0700))
		must(t, os.WriteFile(filepath.Join(homes, dir, "proof"), []byte(dir), 0600))
	}
	m := &standaloneManager{spaces: make(map[string]*localSpace)}
	if err := m.loadSpaces(base, homes); err == nil {
		t.Fatal("accepted ambiguous working directories")
	}
	for _, dir := range []string{s.ID, ".creating-" + s.ID} {
		data, err := os.ReadFile(filepath.Join(homes, dir, "proof"))
		must(t, err)
		if string(data) != dir {
			t.Fatal("a conflicting home was overwritten")
		}
	}
}

func TestLocalSpaceCreationPreservesUnexpectedData(t *testing.T) {
	base, homes := t.TempDir(), t.TempDir()
	private := filepath.Join(base, ".creating-cloud")
	home := filepath.Join(homes, ".creating-cloud")
	must(t, os.Mkdir(private, 0700))
	must(t, os.Mkdir(home, 0700))
	for _, path := range []string{private, home} {
		proof := filepath.Join(path, "unrelated")
		must(t, os.WriteFile(proof, []byte("keep"), 0600))
		m := &standaloneManager{spaces: make(map[string]*localSpace)}
		if err := m.loadSpaces(base, homes); err == nil {
			t.Fatal("unexpected files in staging were silently adopted or removed")
		}
		data, err := os.ReadFile(proof)
		must(t, err)
		if string(data) != "keep" {
			t.Fatal("modified unrelated file")
		}
		must(t, os.Remove(proof))
	}
}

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
