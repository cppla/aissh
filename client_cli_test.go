package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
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
	if p, err := loadProfile(); err != nil || p.Token != "ais_file" || p.via != "CLI" {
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

func TestCLIRequestAndLongOutput(t *testing.T) {
	output := strings.Repeat("<", 1<<20) + "\n[仅保留前 1 MiB 输出]"
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ais_test" || r.Header.Get("X-AiSSH-Client") != "CLI" {
			t.Error("missing CLI headers")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/tasks/12":
			if err := json.NewEncoder(w).Encode(Event{ID: 12, Output: output}); err != nil {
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
