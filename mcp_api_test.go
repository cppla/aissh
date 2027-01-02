package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func stubMCPHandler(h http.HandlerFunc) *mcpBridge {
	return testMCPBridge(h, "ais_test")
}

func TestLostTaskResponseCanBeRetriedOnce(t *testing.T) {
	s := testServer(t)
	s.setup()
	host, logins := sshFixture(t)
	host.ID = "cloud"
	s.cloud = &host
	g := s.grant(host.ID, true)
	var requests atomic.Int32
	p := testMCPBridge(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}), g.Token)
	spec := TaskSpec{Target: host.ID, Command: "fixture"}
	_, err := p.run(t.Context(), spec)
	s.jobs.Wait()
	var id int64
	var key string
	must(t, s.db.QueryRow("SELECT id,nonce FROM events WHERE kind='task'").Scan(&id, &key))
	if err == nil || key == "" || !strings.Contains(err.Error(), "request_id="+strconv.Quote(key)) ||
		!strings.Contains(err.Error(), "list_tasks") || strings.Contains(err.Error(), g.Token) ||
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
		p := testMCPBridge(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }), "ais_test")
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
	p := stubMCPHandler(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":"未授权"}`)
	})
	if _, err := p.run(t.Context(), TaskSpec{Target: "cloud", Command: "pwd"}); err == nil || err.Error() != "未授权" {
		t.Errorf("definitive denial should not suggest a retry: %v", err)
	}
}

func TestMCPInvalidResponse(t *testing.T) {
	for _, body := range []string{"null", "[] {}", "[] trailing", "["} {
		p := stubMCPHandler(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
		if _, err := p.hosts(t.Context()); err == nil {
			t.Errorf("accepted invalid host list %q", body)
		}
	}

}

func TestMCPTaskListPreservesID(t *testing.T) {
	const body = `[{"id":9007199254740993}]`
	p := stubMCPHandler(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
	var out any
	if err := p.request(t.Context(), "tasks", nil, &out); err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(out); err != nil || string(b) != body {
		t.Errorf("task list = %s, error = %v", b, err)
	}
}

func TestMCPTaskRejectsWrongID(t *testing.T) {
	p := stubMCPHandler(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"id":2}`) })
	if v, err := p.requestTask(t.Context(), 1, "", nil); err == nil || v.ID != 0 {
		t.Errorf("accepted unrelated task: %+v", v)
	}
	if v, err := p.cancelTask(t.Context(), 1); err == nil || v.ID != 0 {
		t.Errorf("accepted unrelated cancellation: %+v", v)
	}
}

func TestMCPRequestAndLongOutput(t *testing.T) {
	output := strings.Repeat("<", 1<<20) + "\n[仅保留前 1 MiB 输出]"
	p := stubMCPHandler(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ais_test" || r.Context().Value(mcpRequestKey{}) != true {
			t.Error("missing MCP identity")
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
	if task, err := p.requestTask(t.Context(), 12, "", nil); err != nil || task.Output != output {
		t.Errorf("got %d output bytes, error = %v", len(task.Output), err)
	}
	if _, err := p.cancelTask(t.Context(), 12); err == nil || err.Error() != "任务已完成" {
		t.Errorf("lost API error: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.requestTask(ctx, 12, "", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("lost cancellation: %v", err)
	}
}

func TestMCPValidateCommandLocally(t *testing.T) {
	var calls atomic.Int32
	p := stubMCPHandler(func(w http.ResponseWriter, _ *http.Request) {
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
	if n := calls.Load(); n != 0 {
		t.Fatalf("%d requests from invalid commands", n)
	}
}

func TestMCPTaskResponseNeedsAState(t *testing.T) {
	for _, body := range []string{`{"id":1}`, `{"id":1,"kind":"login","state":"success","target":"cloud"}`, `{"id":1,"kind":"task","state":"","target":"cloud"}`} {
		p := stubMCPHandler(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) })
		if _, err := p.requestTask(t.Context(), 1, "", nil); err == nil {
			t.Errorf("accepted incomplete task %s", body)
		}
		if _, err := p.cancelTask(t.Context(), 1); err == nil {
			t.Errorf("accepted incomplete cancellation %s", body)
		}
	}
}

func TestReviewLinkUsesConfiguredOrigin(t *testing.T) {
	p := stubMCPHandler(func(w http.ResponseWriter, r *http.Request) {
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
	if job.ReviewURL != p.origin+"/#tasks/27" {
		t.Fatal("approval link was not derived locally")
	}
	v, err := p.requestTask(t.Context(), job.ID, "", nil)
	must(t, err)
	if v.ReviewURL != "" {
		t.Fatal("non-pending task contained a review link")
	}
}
