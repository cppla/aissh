//go:build aissh_browser

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Opt in with go test -tags=aissh_browser -run '^TestBrowserRecovery$' -count=1 .
// Requires Node.js, Playwright and its browser, but no running AiSSH or Docker.
func TestBrowserRecovery(t *testing.T) {
	password := randomID(18)
	s := testAdminServer(t, t.TempDir(), &initialAdmin{Username: "demo", Hash: newPassword(password)})
	s.call("POST", "login", object{"username": "demo", "password": password}, "", 200)
	h, _ := sshFixtureWithHandlers(t, func(ch ssh.Channel, _ string) {
		_, _ = io.Copy(io.Discard, ch)
	}, func(ch ssh.Channel, _ string) {
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
	})
	h.ID, h.Name = "cloud", "CloudShell"
	s.cloud = &h
	script, err := filepath.Abs("deploy/testdata/browser-recovery.cjs")
	must(t, err)
	// A relative Unix socket path also fits macOS when TMPDIR is long.
	t.Chdir(t.TempDir())
	s.channels = "."
	s.manager = &fixtureManager{t: t, root: s.channels, states: runtimeStates{}}

	grant := s.grant(h.ID, false)
	var pending Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "review-demo"}, grant.Token, 200), &pending))
	server := httptest.NewServer(s.handler)
	defer server.Close()
	cmd := exec.CommandContext(t.Context(), "node", script)
	cmd.Stdin = bytes.NewReader(jsonBytes(object{"url": server.URL, "password": password, "id": pending.ID}))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	must(t, cmd.Run())
}
