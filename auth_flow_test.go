package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Simulate a failed audit append on the temporary test database.
func blockAuthAudit(t *testing.T, s *testApp) func() {
	t.Helper()
	_, err := s.db.Exec(`CREATE TEMP TRIGGER fail_auth_audit BEFORE INSERT ON events
		WHEN NEW.kind IN ('login','access') AND NEW.detail != '初始化管理员'
		BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`)
	must(t, err)
	return func() {
		_, err := s.db.Exec("DROP TRIGGER fail_auth_audit")
		must(t, err)
	}
}

func TestAuthFlowSetupRetry(t *testing.T) {
	s := testServer(t)
	path := filepath.Join(s.dir, "setup-code")
	code, err := os.ReadFile(path)
	must(t, err)
	input := object{"setup": strings.TrimSpace(string(code)), "password": randomID(18)}
	restore := blockAuthAudit(t, s)
	s.call("POST", "login", input, "", 500)
	restore()
	pw, err := s.password(t.Context())
	must(t, err)
	if pw != nil || s.cookie != nil {
		t.Fatal("failed setup persisted a password or created a session")
	}
	var n int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='login'").Scan(&n))
	if n != 0 {
		t.Fatal("failed setup persisted a successful login event")
	}
	s.call("POST", "login", input, "", 200)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("setup code not retired on retry")
	}
}

func TestAuthFlowPasswordAndSessions(t *testing.T) {
	password := randomID(18)
	s := testAdminServer(t, t.TempDir(), &initialAdmin{Username: "ops", Hash: newPassword(password)})
	login := object{"username": "ops", "password": password}
	s.call("POST", "login", login, "", 200)
	first := s.sessions[digest(s.cookie.Value)]
	s.cookie = nil
	s.call("POST", "login", login, "", 200)
	second := s.sessions[digest(s.cookie.Value)]
	s.call("POST", "logout", object{}, "", 200)
	if first.ctx.Err() != nil || second.ctx.Err() == nil || len(s.sessions) != 1 {
		t.Fatal("logout should close only the current browser session")
	}
	s.call("POST", "login", login, "", 200)
	second = s.sessions[digest(s.cookie.Value)]
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", false)

	change := object{"current": password, "password": randomID(18)}
	restore := blockAuthAudit(t, s)
	s.call("POST", "password", change, "", 500)
	restore()
	if first.ctx.Err() != nil || second.ctx.Err() != nil || len(s.sessions) != 2 {
		t.Fatal("failed password change closed active sessions")
	}
	s.call("POST", "password", change, "", 200)
	if first.ctx.Err() == nil || second.ctx.Err() == nil || len(s.sessions) != 0 {
		t.Fatal("password change did not close both browser sessions")
	}
	s.call("GET", "hosts", nil, g.Token, 200)
}

func TestAuthFlowRevokeRetry(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", false)
	s.call("POST", "tasks", TaskSpec{Target: "cloud", Command: "pwd"}, g.Token, 200)
	restore := blockAuthAudit(t, s)
	s.call("DELETE", "tokens/"+g.ID, object{}, "", 500)
	restore()
	check := func(want string, cleared bool) {
		t.Helper()
		var state string
		var removed bool
		must(t, s.db.QueryRow("SELECT state,secret IS NULL FROM events WHERE kind='task' AND owner=?", g.ID).Scan(&state, &removed))
		if state != want || removed != cleared {
			t.Fatalf("task state %s, command cleared %v", state, removed)
		}
	}
	check("pending", false)
	s.call("GET", "hosts", nil, g.Token, 200)
	s.call("DELETE", "tokens/"+g.ID, object{}, "", 200)
	check("rejected", true)
	s.call("GET", "hosts", nil, g.Token, 401)
	s.call("DELETE", "tokens/"+g.ID, object{}, "", 404)
}

func TestGrantTargetLimitMessage(t *testing.T) {
	s := testServer(t)
	s.setup()
	targets := make([]string, 201)
	for i := range targets {
		targets[i] = "example-" + strconv.Itoa(i)
	}
	body := s.call("POST", "tokens", object{"name": "demo", "days": 1, "hosts": targets}, "", 400)
	if !strings.Contains(string(body), "200") {
		t.Fatal("target limit is missing from the validation error")
	}
}
