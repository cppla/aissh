package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type checkingResponseWriter struct {
	http.ResponseWriter
	check func()
}

func (w checkingResponseWriter) Write(b []byte) (int, error) {
	w.check()
	return w.ResponseWriter.Write(b)
}

// All operations in this test are synchronous, with no competing workers.
// A lock held in Write would also be held across a slow network response.
func TestMutationsReleaseLocksBeforeReply(t *testing.T) {
	check := func(s *testApp) {
		handler := s.handler
		s.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(checkingResponseWriter{w, func() {
				for _, mu := range []*sync.Mutex{&s.authMu, &s.tasksMu, &s.workspaceMu} {
					if !mu.TryLock() {
						t.Errorf("%s %s still holds a shared lock while replying", r.Method, r.URL.Path)
						continue
					}
					mu.Unlock()
				}
			}}, r)
		})
	}
	password := randomID(18)
	s := testAdminServer(t, t.TempDir(), &initialAdmin{Username: "ops", Hash: newPassword(password)})
	check(s)
	login := object{"username": "ops", "password": password}
	s.call("POST", "login", login, "", 200)
	h, _ := sshFixture(t)
	var saved Host
	must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &saved))
	g := s.grant(saved.ID, false)
	spec := TaskSpec{Target: saved.ID, Command: "pwd", RequestID: "submit-once"}
	var first, retry Event
	must(t, json.Unmarshal(s.call("POST", "tasks", spec, g.Token, 200), &first))
	must(t, json.Unmarshal(s.call("POST", "tasks", spec, g.Token, 200), &retry))
	if first.ID == 0 || retry.ID != first.ID {
		t.Fatal("retry returned a different task")
	}
	s.call("POST", fmt.Sprintf("tasks/%d/cancel", first.ID), object{}, g.Token, 200)
	s.call("DELETE", "tokens/"+g.ID, nil, "", 200)
	s.call("DELETE", "hosts/"+saved.ID, nil, "", 200)
	s.call("POST", "logout", object{}, "", 200)
	s.call("POST", "login", login, "", 200)
	s.call("POST", "password", object{"current": password, "password": randomID(18)}, "", 200)

	spaces, _ := workspaceServer(t)
	check(spaces)
	space := spaces.space("test", 0)
	spaces.call("POST", "workspaces/"+space.ID+"/stop", object{}, "", 200)
	spaces.call("DELETE", "workspaces/"+space.ID, object{"confirm": space.Name}, "", 200)
}

func TestServerLifecycle(t *testing.T) {
	if dir := os.Getenv("AISSH_TEST_SERVE_DIR"); dir != "" {
		must(t, serve(dir))
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestServerLifecycle$")
	cmd.Env = []string{"GOMAXPROCS=2", "AISSH_TEST_SERVE_DIR=" + t.TempDir(), "AISSH_LISTEN=127.0.0.1:0"}
	output, err := cmd.StderrPipe()
	must(t, err)
	must(t, cmd.Start())
	lines := bufio.NewScanner(output)
	for lines.Scan() {
		_, addr, ok := strings.Cut(lines.Text(), "AiSSH listening on ")
		if !ok {
			continue
		}
		client := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		res, err := client.Get("http://" + addr + "/healthz")
		must(t, err)
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		must(t, err)
		if res.StatusCode != 200 || string(body) != "ok\n" {
			t.Fatalf("health check returned HTTP %d %q", res.StatusCode, body)
		}
		must(t, cmd.Process.Signal(syscall.SIGTERM))
		must(t, cmd.Wait())
		return
	}
	t.Fatal("service did not start", cmd.Wait())
}

func TestServerBusyListener(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer busy.Close()
	dir := t.TempDir()
	logDir := t.TempDir()
	t.Setenv("AISSH_LISTEN", busy.Addr().String())
	t.Setenv("AISSH_LOG_DIR", logDir)
	for _, key := range []string{"AISSH_STANDALONE", "AISSH_ORIGIN", "AISSH_MANAGER_SOCKET", "AISSH_CLOUD_DIR"} {
		t.Setenv(key, "")
	}
	mask := syscall.Umask(0077)
	defer syscall.Umask(mask)
	if err = serve(dir); !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("expected address in use, got %v", err)
	}
	data, err := os.ReadFile(filepath.Join(logDir, "aissh.log"))
	must(t, err)
	if bytes.Contains(data, []byte("listening on")) || !bytes.Contains(data, []byte(busy.Addr().String())) {
		t.Errorf("misleading startup log: %s", data)
	}
	for _, name := range []string{"aissh.db", "master.key", "setup-code"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("failed listen initialized %s", name)
		}
	}
}

func TestServerExportAuditFailure(t *testing.T) {
	s := testServer(t)
	s.setup()
	_, err := s.db.Exec(`CREATE TEMP TRIGGER stop_export BEFORE INSERT ON events
		WHEN NEW.kind='access' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`)
	must(t, err)
	r := httptest.NewRequest("GET", "http://localhost/api/export", nil)
	r.AddCookie(s.cookie)
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	var body struct{ Error string }
	if w.Code != 500 || w.Result().Header.Get("Content-Disposition") != "" ||
		json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Error != "服务内部错误" {
		t.Fatalf("expected one JSON error before download, got HTTP %d %s", w.Code, w.Body)
	}
}

func TestServerExportInterrupted(t *testing.T) {
	s := testServer(t)
	u := Actor{Admin: true}
	for range 51 {
		must(t, s.record(u, "login", Host{}, "test", "success", 0))
	}
	// Simulate an unreadable event in the second page.
	_, err := s.db.Exec("UPDATE events SET msg=NULL WHERE id=1")
	must(t, err)
	w := httptest.NewRecorder()
	defer func() {
		if recover() != http.ErrAbortHandler || bytes.Count(w.Body.Bytes(), []byte("\n")) != 50 {
			t.Fatal("partial export was not aborted after the first page")
		}
		var state string
		must(t, s.db.QueryRow("SELECT state FROM events WHERE kind='access'").Scan(&state))
		if state != "failed" {
			t.Fatalf("partial export recorded as %s", state)
		}
	}()
	_ = s.exportLogs(w, httptest.NewRequest("GET", "/api/export", nil), u)
}

func TestAbandonedBrowserReadsReleaseDatabaseQueue(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", false)
	// Occupy the main and history pools. Canceled reads must finish without waiting
	// for a connection or executing another stale search later.
	conn, err := s.db.Conn(t.Context())
	must(t, err)
	s.db.history.SetMaxOpenConns(1)
	reader, err := s.db.history.Conn(t.Context())
	must(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	paths := []string{"session", "tasks/1", "events?q=old", "tasks?q=old", "counts", "recordings/1", "events/1", "hosts", "tokens", "workspaces"}
	waitCount := func() int64 { return s.db.Stats().WaitCount + s.db.history.Stats().WaitCount }
	waiting := waitCount()
	done := make(chan struct{}, len(paths))
	var wg sync.WaitGroup
	defer func() {
		cancel()
		conn.Close()
		reader.Close()
		wg.Wait()
	}()
	for _, path := range paths {
		r := httptest.NewRequestWithContext(ctx, "GET", "http://localhost/api/"+path, nil)
		if path == "tasks/1" {
			r.Header.Set("Authorization", "Bearer "+g.Token)
		} else {
			r.AddCookie(s.cookie)
		}
		wg.Go(func() {
			w := httptest.NewRecorder()
			s.handler.ServeHTTP(w, r)
			if w.Body.Len() != 0 {
				t.Errorf("abandoned %s wrote a response", path)
			}
			done <- struct{}{}
		})
	}
	deadline := time.Now().Add(3 * time.Second)
	for waitCount()-waiting < int64(len(paths)) {
		if time.Now().After(deadline) {
			t.Fatal("browser requests did not enter the database queue")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	for range paths {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("an abandoned read still waits for the database")
		}
	}
}

func TestBrowserStopsExport(t *testing.T) {
	s := testServer(t)
	s.setup()
	for range 51 {
		must(t, s.record(Actor{Admin: true}, "login", Host{}, "fixture", "success", 0))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", "http://localhost/api/export", nil)
	req.AddCookie(s.cookie)
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(checkingResponseWriter{w, cancel}, req)
	if n := bytes.Count(w.Body.Bytes(), []byte("\n")); n != 1 {
		t.Errorf("export kept streaming after browser disconnected (%d lines)", n)
	}
	var state string
	must(t, s.db.QueryRow("SELECT state FROM events WHERE kind='access' AND detail='导出审计记录'").Scan(&state))
	if state != "interrupted" {
		t.Fatalf("abandoned download recorded as %s", state)
	}
}

type disconnectedExport struct{ http.ResponseWriter }

func (disconnectedExport) FlushError() error { return io.ErrClosedPipe }

func TestServerExportFlushError(t *testing.T) {
	s := testServer(t)
	s.setup()
	w := httptest.NewRecorder()
	defer func() {
		if recover() != http.ErrAbortHandler {
			t.Fatal("expected the download to be aborted on a flush error")
		}
		var state string
		must(t, s.db.QueryRow("SELECT state FROM events WHERE kind='access'").Scan(&state))
		if state != "interrupted" {
			t.Fatalf("interrupted export recorded as %s", state)
		}
	}()
	_ = s.exportLogs(disconnectedExport{w}, httptest.NewRequest("GET", "/api/export", nil), Actor{Admin: true})
}

func TestServerEmbeddedWeb(t *testing.T) {
	handler := (&App{}).router()
	for _, name := range []string{
		"index.html", "app.js", "term.js", "highlight.js", "syntax.js", "history.js", "guide.js", "client-guide.js",
		"style.css", "panels.css", "history.css", "guide.css", "batch.js", "batch.css",
		"vendor/icons.js", "vendor/xterm.js",
	} {
		path := "/" + name
		if name == "index.html" {
			path = "/"
		}
		want, err := web.ReadFile("web/" + name)
		if err != nil {
			t.Errorf("read embedded %s: %v", name, err)
			continue
		}
		if len(want) == 0 {
			t.Errorf("empty embedded asset %s", name)
		}
		r := httptest.NewRequest("GET", "http://localhost"+path, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || !bytes.Equal(w.Body.Bytes(), want) {
			t.Errorf("missing or stale asset %s", name)
		}
		mediaType, _, _ := strings.Cut(w.Header().Get("Content-Type"), ";")
		if strings.HasSuffix(name, ".js") && !strings.Contains(mediaType, "javascript") {
			t.Errorf("invalid module content type %q for %s", mediaType, name)
		}
		if strings.HasSuffix(name, ".css") && mediaType != "text/css" {
			t.Errorf("invalid stylesheet content type %q for %s", mediaType, name)
		}
	}
}

func TestServerBrowserOrigin(t *testing.T) {
	handler := (&App{origin: "https://SSH.Example.com:443"}).router()
	for _, tc := range []struct {
		host, origin string
		status       int
	}{
		{"ssh.example.com", "https://ssh.example.com", 404},
		{"SSH.Example.com:443", "https://SSH.Example.com:443", 404},
		{"ssh.example.com:8443", "https://ssh.example.com", 403},
		{"ssh.example.com", "https://ssh.example.com:8443", 403},
		{"ssh.example.com", "http://ssh.example.com", 403},
		{"ssh.example.com", "https://another.example.com", 403},
	} {
		r := httptest.NewRequest("GET", "https://"+tc.host+"/api/missing", nil)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("host %q origin %q: HTTP %d, want %d", tc.host, tc.origin, w.Code, tc.status)
		}
	}
}

func TestRequestIDsRejectOverflow(t *testing.T) {
	s := testServer(t)
	s.setup()
	const over = "9223372036854775808"
	for _, path := range []string{"events/" + over, "tasks/" + over, "recordings/" + over, "events?before=" + over, "tasks?before=-1", "events/0"} {
		s.call("GET", path, nil, "", 400)
	}
	s.call("POST", "tasks/"+over+"/cancel", map[string]string{}, "", 400)
}

func TestSearchDisplayedEventNumberAndHistoricalTarget(t *testing.T) {
	s := testServer(t)
	s.setup()
	h := Host{ID: "retired-host-id", Name: "Build", Address: "build.example", User: "ci", Port: 22}
	u := Actor{ID: "previous-agent-id", Name: "CI", Source: "MCP", IP: "192.0.2.40"}
	id, err := s.event(u, "task", h, "pwd", "success", 0)
	must(t, err)
	number := fmt.Sprintf("#%d", id)
	must(t, s.record(Actor{ID: "admin"}, "access", Host{}, "批准任务 "+number, "success", id))
	must(t, s.record(Actor{ID: "admin"}, "task", Host{ID: "new-host-id", Name: "Build"}, "echo "+number+"0", "success", 0))
	for _, q := range []string{number, " " + number + " ", h.ID, u.ID, "build.example", "192.0.2.40"} {
		for _, endpoint := range []string{"events", "tasks", "export"} {
			body := s.call("GET", endpoint+"?q="+url.QueryEscape(q), nil, "", 200)
			var found []Event
			if endpoint == "export" {
				var v Event
				must(t, json.Unmarshal(body, &v))
				found = append(found, v)
			} else {
				must(t, json.Unmarshal(body, &found))
			}
			if len(found) != 1 || found[0].ID != id {
				t.Fatalf("%s search %q failed to identify event %d", endpoint, q, id)
			}
		}
	}
}

func TestWatchedRecordStatesIncludeSecondPage(t *testing.T) {
	s := testServer(t)
	s.setup()
	u := Actor{ID: "admin", Name: "web", Admin: true}
	old, err := s.event(u, "task", Host{ID: "cloud"}, "original", "running", 0)
	must(t, err)
	for range 51 {
		must(t, s.record(u, "task", Host{ID: "cloud"}, "other", "pending", 0))
	}
	for _, state := range []string{"queued", "running", "canceling", "failed", "canceled", "interrupted", "timeout", "rejected"} {
		must(t, s.record(u, "task", Host{ID: "cloud"}, "status", state, 0))
	}
	must(t, s.record(u, "terminal", Host{ID: "cloud"}, "terminal", "running", 0))
	s.finish(old, "success", "", new(0), []byte("output"))
	path := "counts?watch=" + url.QueryEscape(string(jsonBytes([]int64{old, old})))
	var got struct {
		Pending int
		Running int
		States  []map[string]any
	}
	must(t, json.Unmarshal(s.call("GET", path, nil, "", 200), &got))
	if got.Pending != 51 || got.Running != 3 || len(got.States) != 1 {
		t.Fatalf("bad counts: %+v", got)
	}
	v := got.States[0]
	if len(v) != 4 || v["id"] != float64(old) || v["state"] != "success" || v["code"] != float64(0) || v["updated"] == nil {
		t.Fatalf("unexpected watch fields: %v", v)
	}
	for _, bad := range []string{"[]", "bad", "[0]", "[null]", "[" + strings.Repeat("1,", 200) + "1]"} {
		s.call("GET", "counts?watch="+url.QueryEscape(bad), nil, "", 400)
	}
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	s.call("GET", path, nil, s.grant("cloud", false).Token, 403)
}
