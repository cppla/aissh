package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func cliServer(t *testing.T, h http.HandlerFunc) profile {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	t.Setenv("AISSH_PROFILE", filepath.Join(t.TempDir(), "unused.json"))
	t.Setenv("AISSH_URL", s.URL+"/")
	t.Setenv("AISSH_TOKEN", "ais_test")
	p, err := loadProfile()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCLINoLocalMCP(t *testing.T) {
	// A directory instead of a profile makes accidental configuration loading visible.
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, args := range []string{"--help", "mcp", "mcp --help"} {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeCommandArgs$")
		cmd.Env = []string{"GOMAXPROCS=2", "AISSH_TEST_NATIVE_CMD=" + args, "AISSH_PROFILE=" + dir}
		data, err := cmd.CombinedOutput()
		out := strings.TrimSpace(string(data))
		if args == "--help" {
			if err != nil || !strings.Contains(out, "aissh hosts") || strings.Contains(out, "aissh mcp") || strings.Contains(out, "stdio") {
				t.Error("expected CLI help without a local MCP command")
			}
		} else if err == nil || out != "未知命令，请查看 aissh help" {
			t.Errorf("%q should be rejected before loading a profile, got %q, %v", args, out, err)
		}
	}
}

func TestCLIInspectionHelp(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeCommandArgs$")
	cmd.Env = []string{"GOMAXPROCS=2", "AISSH_TEST_NATIVE_CMD=inspect --help", "AISSH_PROFILE=" + t.TempDir()}
	data, err := cmd.CombinedOutput()
	must(t, err)
	for _, part := range []string{"aissh hosts", "aissh inspect [-key KEY] ID [ID ...]", "state", "task_id", "host_key_mismatch"} {
		if !strings.Contains(string(data), part) {
			t.Errorf("inspection help missing %q", part)
		}
	}
}

func TestCLIRejectsInvalidArgumentsBeforeRequest(t *testing.T) {
	var calls atomic.Int32
	cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected request", http.StatusBadRequest)
	})
	for _, args := range [][]string{
		{"task", "9223372036854775808"}, {"cancel", "9999999999999999999999"},
		{"task", "-1"}, {"cancel", "0"}, {"task", "abc"},
		{"hosts", "extra"}, {"tasks", "extra"},
		{"inspect"}, {"inspect", ""}, {"inspect", " a"}, {"inspect", "a", "a"}, {"inspect", "cloud"},
		{"inspect", "cs-0123456789abcdef01234567"}, {"inspect", "a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"},
		{"inspect", "-key", strings.Repeat("k", 101), "a"}, {"inspect", "-key", " ", "a"},
		{"inspect", "-key", "", "a"}, {"inspect", "--key=", "a"},
		{"inspect", "-key", "first", "--key=other", "a"},
		{"run", "-key", "", "cloud", "pwd"}, {"run", "--key=", "cloud", "pwd"},
		{"run", "-key", " retry", "cloud", "pwd"}, {"run", "-key", "retry ", "cloud", "pwd"},
		{"run", "-no-wait", "-key", "first", "-key", "other", "cloud", "pwd"},
		{"task", "-tail", "0", "1"}, {"task", "-tail", "-1", "1"},
		{"task", "-before", "3", "1"}, {"task", "-tail", "3", "-before", "-1", "1"},
		{"task", "-tail", "3", "-before", "0", "1"},
		{"task", "-tail", "9223372036854775808", "1"}, {"tasks", "-before", "9223372036854775808"},
		{"run", "-timeout", "0", "cloud", "pwd"}, {"run", "-timeout", "86401", "cloud", "pwd"},
		{"run", "-key", strings.Repeat("k", 101), "cloud", "pwd"},
	} {
		err := command(args)
		if n := calls.Swap(0); err == nil || n != 0 {
			t.Errorf("%q made %d requests, error = %v", args, n, err)
		}
	}
}

func TestCLIRunRequest(t *testing.T) {
	want := TaskSpec{Target: "cs-12", Command: "printf 'hello world\\n'", Timeout: 120, RequestID: "example-001"}
	cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/hosts":
			io.WriteString(w, `[{"id":"cs-12","name":"Codex"}]`)
		case "POST /api/tasks":
			var got TaskSpec
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got != want {
				t.Errorf("submission = %+v, error = %v", got, err)
			}
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"error":"请求标识已用于其他任务"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})
	err := command([]string{"run", "-timeout", "120", "-key", want.RequestID, "Codex", want.Command})
	if err == nil || err.Error() != "请求标识已用于其他任务" {
		t.Errorf("lost submission error: %v", err)
	}
}

func TestLostTaskResponseCanBeRetriedOnce(t *testing.T) {
	s := testServer(t)
	s.setup()
	host, logins := sshFixture(t)
	host.ID = "cloud"
	s.cloud = &host
	g := s.grant(host.ID, true)
	var requests atomic.Int32
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		// Drop the response only after the real handler committed the task.
		if requests.Add(1) == 1 {
			rec := httptest.NewRecorder()
			s.handler.ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Errorf("first submission returned %d", rec.Code)
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		s.handler.ServeHTTP(w, r)
	})
	p.Token = g.Token
	spec := TaskSpec{Target: host.ID, Command: "fixture"}
	_, err := p.run(t.Context(), spec)
	s.jobs.Wait()
	var id int64
	var key string
	must(t, s.db.QueryRow("SELECT id,nonce FROM events WHERE kind='task'").Scan(&id, &key))
	if err == nil || key == "" || !strings.Contains(err.Error(), "-key "+key) ||
		!strings.Contains(err.Error(), "aissh tasks") || strings.Contains(err.Error(), g.Token) ||
		strings.Contains(err.Error(), spec.Command) || requests.Load() != 1 {
		t.Fatalf("lost request needs an actionable retry hint without an automatic resubmission: %v", err)
	}
	spec.RequestID = key
	v, err := p.run(t.Context(), spec)
	must(t, err)
	s.jobs.Wait()
	if v.ID != id || v.State != "failed" || v.Code == nil || *v.Code != 7 || logins.Load() != 1 || requests.Load() != 2 {
		t.Fatalf("retry did not recover the one original execution: %+v, logins=%d", v, logins.Load())
	}
}

func TestTaskSubmissionResponseValidation(t *testing.T) {
	for _, body := range []string{"", "null", "{}", `{"id":0}`, `{"id":1,"kind":"task","state":"pending","target":"other"}`} {
		p := testMCPProfile(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }), "ais_test")
		spec := TaskSpec{Target: "cloud", Command: "pwd"}
		if v, err := p.run(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "list_tasks") ||
			!strings.Contains(err.Error(), "request_id=") || v.ID != 0 {
			t.Errorf("unexpected result for %q: %+v, %v", body, v, err)
		}
		spec.RequestID = "user-provided-value"
		if _, err := p.run(t.Context(), spec); err == nil || strings.Contains(err.Error(), spec.RequestID) {
			t.Errorf("caller-supplied key should not be echoed: %v", err)
		}
	}
	p := cliServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":"未授权"}`)
	})
	if _, err := p.run(t.Context(), TaskSpec{Target: "cloud", Command: "pwd"}); err == nil || err.Error() != "未授权" {
		t.Errorf("definitive denial should not suggest a retry: %v", err)
	}
}

func TestCLIProfileSources(t *testing.T) {
	t.Setenv("AISSH_URL", "")
	t.Setenv("AISSH_TOKEN", "")
	t.Setenv("AISSH_PROFILE", "")
	t.Setenv("HOME", "")
	t.Chdir(t.TempDir())
	path := filepath.Join(".config", "aissh", "profile.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"url":"https://example.test","token":"ais_file"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadProfile(); err == nil {
		t.Error("missing HOME picked up a profile from the current directory")
	}
	t.Setenv("AISSH_PROFILE", path)
	if p, err := loadProfile(); err != nil || p.Token != "ais_file" || p.bridge != nil {
		t.Errorf("explicit profile failed: %v", err)
	}
	t.Setenv("AISSH_URL", "/")
	if _, err := loadProfile(); err == nil {
		t.Error("an invalid environment URL fell back to the profile")
	}
	t.Setenv("AISSH_URL", "")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadProfile(); err == nil {
		t.Error("accepted a world-readable profile")
	}
}

func TestCLIRejectsInvalidOrigins(t *testing.T) {
	for _, address := range []string{"https://example.test?", "https://example.test#", "https://:443", "http://example.test", "https://example.test/path"} {
		if err := (profile{URL: address, Token: "ais_test"}).validate(); err == nil {
			t.Errorf("accepted invalid origin %q", address)
		}
	}
}

func TestCLIInvalidResponse(t *testing.T) {
	for _, body := range []string{"null", "[] {}", "[] trailing", "["} {
		p := cliServer(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
		if _, err := p.hosts(t.Context()); err == nil {
			t.Errorf("accepted invalid host list %q", body)
		}
	}
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "8")
		io.WriteString(w, "[]")
	})
	if _, err := p.hosts(t.Context()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("lost response read error: %v", err)
	}
}

func TestCLITaskListPreservesID(t *testing.T) {
	const body = `[{"id":9007199254740993}]`
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
	var out any
	if err := p.request(t.Context(), "tasks", nil, &out); err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(out); err != nil || string(b) != body {
		t.Errorf("task list = %s, error = %v", b, err)
	}
}

func TestCLITaskRejectsWrongID(t *testing.T) {
	p := cliServer(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"id":2}`) })
	for _, cancel := range []bool{false, true} {
		if v, err := p.task(t.Context(), 1, cancel); err == nil || v.ID != 0 {
			t.Errorf("accepted unrelated task (cancel=%v): %+v", cancel, v)
		}
	}
}

func TestCLIRequestAndLongOutput(t *testing.T) {
	output := strings.Repeat("<", 1<<20) + "\n[仅保留前 1 MiB 输出]"
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ais_test" || r.Header.Get("X-AiSSH-Client") != "CLI" {
			t.Error("missing CLI headers")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/tasks/12":
			if err := json.NewEncoder(w).Encode(Event{ID: 12, Kind: "task", Target: "cloud", State: "success", Output: output}); err != nil {
				t.Error(err)
			}
		case "POST /api/tasks/12/cancel":
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"error":"任务已完成"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})
	if task, err := p.task(t.Context(), 12, false); err != nil || task.Output != output {
		t.Errorf("got %d output bytes, error = %v", len(task.Output), err)
	}
	if _, err := p.task(t.Context(), 12, true); err == nil || err.Error() != "任务已完成" {
		t.Errorf("lost API error: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.task(ctx, 12, false); !errors.Is(err, context.Canceled) {
		t.Errorf("lost cancellation: %v", err)
	}
}

func TestCLIValidateCommandLocally(t *testing.T) {
	var calls atomic.Int32
	p := cliServer(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected", http.StatusBadGateway)
	})
	for _, arg := range []TaskSpec{
		{Target: "cloud", Command: "  "}, {Target: "", Command: "pwd"},
		{Target: "cloud", Command: "pwd", Timeout: -4},
		{Target: "cloud", Command: "pwd", RequestID: strings.Repeat("中", 34)},
		{Target: "cloud", Command: "x\x00y"},
		{Target: "cloud", Command: strings.Repeat("x", 16385)},
		{Target: "cloud", Command: "\xff"},
	} {
		if _, e := p.run(t.Context(), arg); e == nil || strings.Contains(e.Error(), "无法确认") {
			t.Errorf("invalid input gave a misleading result: %v", e)
		}
	}
	for _, args := range [][]string{{"run", "cloud", "  "}, {"run", "cloud", "\x00"}, {"tasks", "-before", "-1"}} {
		if command(args) == nil {
			t.Fatal("expected local argument error")
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("%d requests from invalid commands", n)
	}
}

func TestCLITaskResponseNeedsAState(t *testing.T) {
	for _, body := range []string{`{"id":1}`, `{"id":1,"kind":"login","state":"success","target":"cloud"}`, `{"id":1,"kind":"task","state":"","target":"cloud"}`} {
		p := cliServer(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) })
		for _, cancel := range []bool{false, true} {
			if _, err := p.task(t.Context(), 1, cancel); err == nil {
				t.Errorf("accepted incomplete task %s", body)
			}
		}
	}
}

func TestCLIRunDashPrefixedHostID(t *testing.T) {
	// A base64url-encoded 12-byte host ID can start with one or two dashes.
	for _, id := range []string{"-ABCDefghijklmn0", "--BCDefghijklmn0"} {
		cliServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/hosts" {
				_ = reply(w, []Host{{ID: id, Name: "test"}})
				return
			}
			var spec TaskSpec
			if r.Method != "POST" || r.URL.Path != "/api/tasks" || json.NewDecoder(r.Body).Decode(&spec) != nil || spec.Target != id || spec.Command != "pwd" || spec.Timeout != 33 {
				t.Error("wrong task submitted")
			}
			writeError(w, fail(409, "fixture received"))
		})
		for _, args := range [][]string{{"run", "-timeout", "33", id, "pwd"}, {"run", "-timeout=33", "--", id, "pwd"}} {
			if err := command(args); err == nil || err.Error() != "fixture received" {
				t.Errorf("%v: %v", args, err)
			}
		}
	}
}

func TestReviewLinkUsesConfiguredOrigin(t *testing.T) {
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		v := Event{ID: 27, Kind: "task", Target: "cloud", State: "pending", ReviewURL: "https://untrusted.invalid/"}
		if r.Method == "POST" {
			var body object
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if _, ok := body["no_wait"]; ok || r.URL.Query().Has("wait") {
				t.Error("no-wait should use the original API request")
			}
		} else {
			v.State = "success"
		}
		_ = reply(w, v)
	})
	job, err := p.run(t.Context(), TaskSpec{Target: "cloud", Command: "date", NoWait: true})
	must(t, err)
	if job.ReviewURL != p.URL+"/#tasks/27" {
		t.Fatal("approval link was not derived locally")
	}
	v, err := p.task(t.Context(), job.ID, false)
	must(t, err)
	if v.ReviewURL != "" {
		t.Fatal("non-pending task contained a review link")
	}
}

// Scripts often zero-pad numbers. The CLI must agree with decimal task
// numbers and offsets even if these flags start with zero.
func TestCLIDecimalTaskFlags(t *testing.T) {
	cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/hosts":
			_ = reply(w, []Host{{ID: "cloud", Name: "CloudShell"}})
			return
		case "/api/tasks/10":
			if q := r.URL.Query(); q.Get("tail") != "10" || q.Get("before") != "18" {
				t.Errorf("tail query = %v", q)
			}
		case "/api/tasks":
			if r.Method == "POST" {
				var spec TaskSpec
				if err := json.NewDecoder(r.Body).Decode(&spec); err != nil || spec.Timeout != 60 || r.URL.Query().Get("wait") != "true" {
					t.Errorf("timeout = %d, query = %s", spec.Timeout, r.URL.RawQuery)
				}
			} else if before := r.URL.Query().Get("before"); before != "100" {
				t.Errorf("before = %s", before)
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
		writeError(w, fail(400, "fixture received"))
	})
	for _, args := range [][]string{
		{"task", "-tail", "010", "-before", "018", "010"},
		{"tasks", "-before", "0100"},
		{"run", "-timeout", "060", "cloud", "pwd"},
		{"run", "-timeout", "0x3c", "cloud", "pwd"},
	} {
		if err := command(args); err == nil || err.Error() != "fixture received" {
			t.Errorf("%v: %v", args, err)
		}
	}
}
