package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerAdminAuthentication(t *testing.T) {
	dir := t.TempDir()
	password := randomID(18)
	t.Setenv("USER", "root")
	t.Setenv("PASSWORD", password)
	preset := dockerAdmin()
	if preset == nil || bytes.Contains(jsonBytes(preset), []byte(password)) || !validPassword(preset.Hash, password) {
		t.Fatal("expected a salted verifier without the origin password")
	}
	s := testAdminServer(t, dir, preset)
	if _, err := os.Stat(filepath.Join(dir, "setup-code")); !os.IsNotExist(err) {
		t.Fatal("setup code persisted alongside named administrator")
	}
	var session struct {
		Setup, LoggedIn, UsernameRequired bool
		Username                          string
	}
	must(t, json.Unmarshal(s.call("GET", "session", nil, "", 200), &session))
	if session.Setup || session.LoggedIn || !session.UsernameRequired || session.Username != "" {
		t.Fatal("invalid unauthenticated session response")
	}
	wrongName := s.call("POST", "login", object{"username": "admin", "password": password}, "", 401)
	wrongPassword := s.call("POST", "login", object{"username": "root", "password": randomID(18)}, "", 401)
	if !bytes.Equal(wrongName, wrongPassword) {
		t.Fatal("failure reveals the wrong credential")
	}
	s.call("POST", "login", object{"password": password}, "", 401)
	s.call("POST", "login", object{"username": "ROOT", "password": password}, "", 401)
	s.call("GET", "events", nil, "", 401)
	s.call("POST", "login", object{"username": "root", "password": password}, "", 200)
	must(t, json.Unmarshal(s.call("GET", "session", nil, "", 200), &session))
	if !session.LoggedIn || session.Username != "root" {
		t.Fatal("authenticated account missing")
	}
	history := s.call("GET", "events?kind=login", nil, "", 200)
	if !bytes.Contains(history, []byte(`"actor":"root"`)) || bytes.Contains(history, []byte(password)) {
		t.Fatal("unexpected audit actor or credential")
	}
	var saved []byte
	must(t, s.db.QueryRow("SELECT v FROM settings WHERE k='password'").Scan(&saved))
	if !bytes.Equal(saved, preset.Hash) {
		t.Fatal("unexpected persisted verifier")
	}
	changed := randomID(20)
	s.call("POST", "password", object{"current": password, "password": changed}, "", 200)
	s.call("GET", "events", nil, "", 401)
	must(t, s.db.Close())
	for _, next := range []*initialAdmin{preset, nil, {Username: "other", Hash: newPassword(randomID(18))}, {}} {
		s = testAdminServer(t, dir, next)
		if s.adminName != "root" {
			t.Fatal("bootstrap changed the persisted administrator")
		}
		var count int
		must(t, s.db.QueryRow("SELECT COUNT(*) FROM events WHERE source='Docker' AND kind='login'").Scan(&count))
		if count != 1 {
			t.Fatal("expected one bootstrap event")
		}
		if next == preset {
			s.call("POST", "login", object{"username": "root", "password": password}, "", 401)
			s.call("POST", "login", object{"username": "root", "password": changed}, "", 200)
		}
		pw, err := s.password(t.Context())
		must(t, err)
		if !validPassword(pw, changed) {
			t.Fatal("replaced saved password")
		}
		must(t, s.db.Close())
	}
}

func TestDockerAdminFirstRunValidation(t *testing.T) {
	for _, pair := range [][2]string{
		{"root", "short"}, {"root", strings.Repeat("a", 257)}, {"root", strings.Repeat(" ", 14)},
		{"root", randomID(18) + "\n"}, {"root", "\r" + randomID(18)},
		{"", randomID(18)}, {"my account", randomID(18)}, {"root\n", randomID(18)}, {"root", ""},
	} {
		t.Setenv("USER", pair[0])
		t.Setenv("PASSWORD", pair[1])
		dir := t.TempDir()
		a, err := newAppWithAdmin(dir, "", dockerAdmin())
		if err == nil {
			a.db.Close()
			t.Fatal("invalid preset accepted")
		}
		if pair[1] != "" && strings.Contains(err.Error(), pair[1]) {
			t.Fatal("bootstrap error leaked a password")
		}
		if _, err = os.Stat(filepath.Join(dir, "setup-code")); !os.IsNotExist(err) {
			t.Fatal("unexpected setup fallback")
		}
	}
}

func TestDockerAdminEnvironmentPresence(t *testing.T) {
	// Clear inherited values while letting t.Setenv restore both on cleanup.
	t.Setenv("USER", "")
	t.Setenv("PASSWORD", "")
	must(t, os.Unsetenv("USER"))
	must(t, os.Unsetenv("PASSWORD"))
	if dockerAdmin() != nil {
		t.Fatal("absent credentials should allow setup by code")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "setup-code")
	first := testAdminServer(t, dir, dockerAdmin())
	code, err := os.ReadFile(path)
	must(t, err)
	must(t, first.db.Close())
	for _, item := range [][2]string{{"USER", "root"}, {"PASSWORD", randomID(18)}} {
		t.Setenv(item[0], item[1])
		if s, err := newAppWithAdmin(dir, "", dockerAdmin()); err == nil {
			s.db.Close()
			t.Fatalf("accepted %s alone", item[0])
		}
		must(t, os.Unsetenv(item[0]))
	}
	restarted := testAdminServer(t, dir, dockerAdmin())
	restarted.call("POST", "login", object{"setup": strings.TrimSpace(string(code)), "password": randomID(18)}, "", 200)
}

func TestInterruptedSetupCodeWriteCanRecover(t *testing.T) {
	for name, interrupted := range map[string]string{"empty": "", "partial": "partial", "invalid": strings.Repeat("!", 32)} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "setup-code")
			first := testAdminServer(t, dir, nil)
			must(t, first.db.Close())
			must(t, os.WriteFile(path, []byte(interrupted), 0600))
			recovered := testAdminServer(t, dir, nil)
			b, err := os.ReadFile(path)
			must(t, err)
			if len(strings.TrimSpace(string(b))) != 32 {
				t.Fatal("restart left the incomplete setup code in place")
			}
			info, err := os.Stat(path)
			must(t, err)
			if info.Mode().Perm() != 0600 {
				t.Fatal("wrong setup file mode")
			}
			must(t, recovered.db.Close())
			// A complete code must survive another restart until it is used.
			next := testAdminServer(t, dir, nil)
			pass := randomID(18)
			next.call("POST", "login", object{"setup": strings.TrimSpace(string(b)), "password": pass}, "", 200)
			must(t, next.db.Close())
			must(t, os.WriteFile(path, []byte(interrupted), 0600))
			claimed := testAdminServer(t, dir, nil)
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("claimed instance unexpectedly has a setup code")
			}
			claimed.call("POST", "login", object{"password": pass}, "", 200)
		})
	}
}

func TestSetupPathIsNotOverwrittenOnReadError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "setup-code")
	must(t, os.Mkdir(path, 0700))
	if app, err := newApp(dir, ""); err == nil {
		app.db.Close()
		t.Fatal("unexpectedly accepted directory as setup code")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatal("unexpectedly replaced the setup directory")
	}
	must(t, os.Remove(path))
	testAdminServer(t, dir, nil).setup()
}

func TestDockerAdminSetupCompatibility(t *testing.T) {
	password := randomID(18)
	preset := &initialAdmin{Username: "ops", Hash: newPassword(password)}
	for _, claimed := range []bool{false, true} {
		dir := t.TempDir()
		old := testAdminServer(t, dir, nil)
		path := filepath.Join(dir, "setup-code")
		b, err := os.ReadFile(path)
		must(t, err)
		legacyPassword := randomID(18)
		if claimed {
			old.call("POST", "login", object{"setup": strings.TrimSpace(string(b)), "password": legacyPassword}, "", 200)
		}
		must(t, old.db.Close())
		s := testAdminServer(t, dir, preset)
		if _, err = os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("old setup code was not retired")
		}
		if claimed {
			s.call("POST", "login", object{"username": "ops", "password": password}, "", 401)
			s.call("POST", "login", object{"password": legacyPassword}, "", 200)
		} else {
			s.call("POST", "login", object{"setup": strings.TrimSpace(string(b)), "password": legacyPassword}, "", 401)
			s.call("POST", "login", object{"username": "ops", "password": password}, "", 200)
		}
	}
}
