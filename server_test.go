package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type testApp struct {
	*App
	t       *testing.T
	handler http.Handler
	cookie  *http.Cookie
}

func testServer(t *testing.T) *testApp {
	t.Helper()
	return testAdminServer(t, t.TempDir(), nil)
}

func testAdminServer(t *testing.T, dir string, preset *initialAdmin) *testApp {
	t.Helper()
	a, e := newAppWithAdmin(dir, "", preset)
	must(t, e)
	s := &testApp{App: a, t: t, handler: a.router()}
	t.Cleanup(func() {
		a.authMu.Lock()
		for _, sess := range a.sessions {
			sess.stop()
		}
		a.authMu.Unlock()
		a.jobs.Wait()
		a.db.Close()
	})
	return s
}
func (s *testApp) call(verb, path string, data any, token string, status int) []byte {
	s.t.Helper()
	var b []byte
	if data != nil {
		b = jsonBytes(data)
	}
	r := httptest.NewRequest(verb, "http://127.0.0.1:8022/api/"+path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	} else {
		r.Header.Set("Origin", "http://127.0.0.1:8022")
		if s.cookie != nil {
			r.AddCookie(s.cookie)
		}
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	if status != w.Code {
		s.t.Fatalf("%s %s: HTTP %d (want %d)", verb, path, w.Code, status)
	}
	if cookies := w.Result().Cookies(); len(cookies) > 0 {
		s.cookie = cookies[0]
	}
	return w.Body.Bytes()
}
func (s *testApp) setup() {
	s.t.Helper()
	path := filepath.Join(s.dir, "setup-code")
	b, e := os.ReadFile(path)
	must(s.t, e)
	s.call("POST", "login", map[string]string{"setup": strings.TrimSpace(string(b)), "password": randomID(18)}, "", 200)
	if _, e = os.Stat(path); !os.IsNotExist(e) || !s.cookie.HttpOnly || s.cookie.SameSite != http.SameSiteStrictMode {
		s.t.Fatal("setup or cookie policy failed")
	}
}
func TestBootstrapSessionAndOrigin(t *testing.T) {
	s := testServer(t)
	s.call("GET", "hosts", nil, "", 401)
	s.call("POST", "login", map[string]string{"setup": "wrong", "password": randomID(18)}, "", 401)
	s.setup()
	s.call("GET", "hosts", nil, "", 200)
	for _, uri := range []string{"http://127.0.0.1:8022/api/logout", "http://127.0.0.1:8022/api/terminal/cloud"} {
		method := "POST"
		if strings.HasSuffix(uri, "cloud") {
			method = "GET"
		}
		r := httptest.NewRequest(method, uri, nil)
		r.AddCookie(s.cookie)
		r.Header.Set("Origin", "https://unrelated.invalid")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal("expected same-origin requirement")
		}
	}
	var events []Event
	must(t, json.Unmarshal(s.call("GET", "events?kind=login", nil, "", 200), &events))
	if len(events) != 3 || events[2].State != "failed" || events[0].IP == "" {
		t.Fatal("missing sign-in records")
	}
	old := s.cookie
	s.call("POST", "logout", struct{}{}, "", 200)
	s.cookie = old
	s.call("GET", "hosts", nil, "", 401)
}

type grant struct {
	ID    string
	Token string
}

func (s *testApp) grant(target string, auto bool) grant {
	s.t.Helper()
	var g grant
	must(s.t, json.Unmarshal(s.call("POST", "tokens", map[string]any{"name": "test", "hosts": []string{target}, "days": 1, "auto": auto}, "", 200), &g))
	var stored string
	must(s.t, s.db.QueryRow("SELECT hash FROM tokens WHERE id=?", g.ID).Scan(&stored))
	if stored != digest(g.Token) || bytes.Contains(s.call("GET", "tokens", nil, "", 200), []byte(g.Token)) {
		s.t.Fatal("unexpected token storage")
	}
	return g
}
func TestTokenScopeRevocationAndManualApproval(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell", secret: credential{Secret: "PRIVATE"}}
	a, b := s.grant("cloud", false), s.grant("cloud", false)
	if bytes.Contains(s.call("GET", "hosts", nil, a.Token, 200), []byte("PRIVATE")) {
		t.Fatal("host credential exposed")
	}
	s.call("GET", "events", nil, a.Token, 403)
	s.call("POST", "tasks", TaskSpec{Target: "elsewhere", Command: "pwd"}, a.Token, 403)
	spec := TaskSpec{Target: "cloud", Command: "pwd", RequestID: "first"}
	var v Event
	must(t, json.Unmarshal(s.call("POST", "tasks", spec, a.Token, 200), &v))
	if v.State != "pending" {
		t.Fatal("job must wait for approval")
	}
	var repeat Event
	must(t, json.Unmarshal(s.call("POST", "tasks", spec, a.Token, 200), &repeat))
	if v.ID != repeat.ID {
		t.Fatal("repeated task")
	}
	spec.Command = "date"
	s.call("POST", "tasks", spec, a.Token, 409)
	path := "tasks/" + strconv.FormatInt(v.ID, 10)
	s.call("GET", path, nil, b.Token, 404)
	s.call("POST", path+"/approve", struct{}{}, a.Token, 403)
	s.call("POST", path+"/cancel", struct{}{}, b.Token, 404)
	s.call("DELETE", "tokens/"+a.ID, struct{}{}, "", 200)
	s.call("GET", "hosts", nil, a.Token, 401)
	s.call("POST", path+"/approve", struct{}{}, "", 409)
	must(t, json.Unmarshal(s.call("GET", path, nil, "", 200), &v))
	if v.State != "rejected" {
		t.Fatal("pending request not rejected")
	}
	_, e := s.db.Exec("UPDATE tokens SET expires=1 WHERE id=?", b.ID)
	must(t, e)
	s.call("GET", "hosts", nil, b.Token, 401)
}

// A self-contained SSH fixture. It accepts a generated credential and sends
// canned output for the test request. No external SSH server or shell needed.
func sshFixture(t *testing.T) (Host, *atomic.Int32) {
	return sshFixtureWithPTY(t, nil)
}

func sshFixtureWithPTY(t *testing.T, shell func(ssh.Channel, string)) (Host, *atomic.Int32) {
	return sshFixtureWithHandlers(t, shell, nil)
}

func sshFixtureWithHandlers(t *testing.T, shell, command func(ssh.Channel, string)) (Host, *atomic.Int32) {
	return sshFixtureWithExecReply(t, shell, command, nil)
}

func sshFixtureWithExecReply(t *testing.T, shell, command func(ssh.Channel, string), reply func(*ssh.Request, string)) (Host, *atomic.Int32) {
	return sshFixtureWithRequests(t, shell, command, reply, ssh.DiscardRequests)
}

func sshFixtureWithRequests(t *testing.T, shell, command func(ssh.Channel, string), reply func(*ssh.Request, string), global func(<-chan *ssh.Request)) (Host, *atomic.Int32) {
	t.Helper()
	_, key, e := ed25519.GenerateKey(rand.Reader)
	must(t, e)
	signer, e := ssh.NewSignerFromKey(key)
	must(t, e)
	auth := &atomic.Int32{}
	secret := randomID(24)
	cfg := &ssh.ServerConfig{PasswordCallback: func(m ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		auth.Add(1)
		if string(p) != secret || m.User() != "tester" {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, nil
	}}
	cfg.AddHostKey(signer)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, e := l.Accept()
			if e != nil {
				return
			}
			go func() {
				defer conn.Close()
				c, ch, requests, e := ssh.NewServerConn(conn, cfg)
				if e != nil {
					return
				}
				defer c.Close()
				go global(requests)
				for incoming := range ch {
					channel, reqs, e := incoming.Accept()
					if e != nil {
						return
					}
					go func() {
						defer channel.Close()
						pty := false
						for req := range reqs {
							if req.Type == "pty-req" && shell != nil {
								pty = true
								req.Reply(true, nil)
								continue
							}
							if req.Type != "exec" {
								req.Reply(false, nil)
								continue
							}
							var v struct{ Command string }
							if ssh.Unmarshal(req.Payload, &v) != nil {
								return
							}
							if reply != nil {
								reply(req, v.Command)
								return
							}
							req.Reply(true, nil)
							if pty {
								shell(channel, v.Command)
								return
							}
							if command != nil {
								command(channel, v.Command)
								return
							}
							if v.Command == "wait" {
								for range reqs {
								}
								return
							}
							channel.Write([]byte("fixture-output\n"))
							channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{7}))
							return
						}
					}()
				}
			}()
		}
	}()
	return Host{Name: "test", Address: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, User: "tester", Auth: "password", Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), secret: credential{Secret: secret}}, auth
}
func TestEnrollmentAndServerJob(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	_, pin, e := connectSSH(context.Background(), h, true)
	must(t, e)
	if pin != h.Fingerprint || calls.Load() != 0 {
		t.Fatal("unexpected enrollment")
	}
	bad := h
	bad.Fingerprint = "SHA256:untrusted"
	if _, _, e = connectSSH(context.Background(), bad, false); e == nil || calls.Load() != 0 {
		t.Fatal("host key must match before auth")
	}
	in := struct {
		Host
		Secret string `json:"secret"`
	}{h, h.secret.Secret}
	var saved Host
	must(t, json.Unmarshal(s.call("POST", "hosts", in, "", 200), &saved))
	var stored []byte
	must(t, s.db.QueryRow("SELECT secret FROM hosts WHERE id=?", saved.ID).Scan(&stored))
	if bytes.Contains(stored, []byte(h.secret.Secret)) || saved.ID == "" {
		t.Fatal("credential storage")
	}
	g := s.grant(saved.ID, false)
	var v Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: saved.ID, Command: "fixture"}, g.Token, 200), &v))
	path := "tasks/" + strconv.FormatInt(v.ID, 10)
	s.call("POST", path+"/approve", struct{}{}, "", 200)
	s.jobs.Wait()
	must(t, json.Unmarshal(s.call("GET", path, nil, g.Token, 200), &v))
	if v.Code == nil || *v.Code != 7 || v.State != "failed" || v.Output != "fixture-output\n" {
		t.Fatalf("incorrect task: %+v", v)
	}
	s.call("POST", path+"/approve", struct{}{}, "", 409)
	if calls.Load() != 2 {
		t.Fatal("unexpected login count")
	}
	auto := s.grant(saved.ID, true)
	for _, cancel := range []bool{false, true} {
		must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: saved.ID, Command: "wait", Timeout: 1}, auto.Token, 200), &v))
		path = "tasks/" + strconv.FormatInt(v.ID, 10)
		expected := "timeout"
		if cancel {
			expected = "canceled"
			s.call("POST", path+"/cancel", struct{}{}, auto.Token, 200)
		}
		s.jobs.Wait()
		must(t, json.Unmarshal(s.call("GET", path, nil, auto.Token, 200), &v))
		if v.State != expected {
			t.Fatalf("expected %s, got %s", expected, v.State)
		}
	}
	s.call("DELETE", "hosts/"+saved.ID, struct{}{}, "", 200)
	if string(bytes.TrimSpace(s.call("GET", "hosts", nil, auto.Token, 200))) != "[]" {
		t.Fatal("removed host still available")
	}
}

func TestRecordingMarkersAndExport(t *testing.T) {
	s := testServer(t)
	s.setup()
	u := Actor{ID: "admin", Admin: true, Name: "test", Source: "Web"}
	audit := streamAudit{a: s.App, u: u, id: 998, start: time.Now(), prefix: []byte("\x1b]777;tag;")}
	raw := "A\x1b]777;tag;start;" + base64.StdEncoding.EncodeToString([]byte(" 123  echo audit")) + "\aB\x1b]777;tag;end;0\aC"
	var output []byte
	for _, b := range []byte(raw) {
		out, e := audit.feed([]byte{b})
		must(t, e)
		output = append(output, out...)
	}
	must(t, audit.flush())
	if string(output) != "ABC" {
		t.Fatal("unexpected marker in PTY")
	}
	commands, e := s.events(t.Context(), u, "command", "", "", "", 0)
	must(t, e)
	if len(commands) != 1 || commands[0].Detail != "echo audit" || commands[0].Code == nil || *commands[0].Code != 0 {
		t.Fatal("command tracking")
	}
	for range 55 {
		must(t, s.record(u, "access", Host{}, "Authorization: Bearer opaque-test-value", "success", 0))
	}
	dump := s.call("GET", "export?kind=access", nil, "", 200)
	if bytes.Contains(dump, []byte("opaque-test-value")) || bytes.Count(dump, []byte("\n")) != 55 {
		t.Fatal("export filtering or paging failed")
	}
}

func TestRestartDoesNotRepeat(t *testing.T) {
	dir := t.TempDir()
	a, e := newApp(dir, "")
	must(t, e)
	id, e := a.event(Actor{ID: "admin"}, "task", Host{}, "old", "running", 0)
	must(t, e)
	must(t, a.db.Close())
	a, e = newApp(dir, "")
	must(t, e)
	defer a.db.Close()
	v, e := a.getEvent(t.Context(), Actor{Admin: true}, id, false)
	must(t, e)
	if v.State != "interrupted" {
		t.Fatal("unsafe restart behavior")
	}
}
