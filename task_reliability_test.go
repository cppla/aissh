package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestWorkerExecConfirmation(t *testing.T) {
	s := testServer(t)
	s.setup()
	var received atomic.Int32
	h, logins := sshFixtureWithExecReply(t, nil, nil, func(req *ssh.Request, cmd string) {
		received.Add(1)
		if cmd == "reject" {
			_ = req.Reply(false, nil)
		}
		// The other request reached the server but the channel closed before
		// its acknowledgment. The client cannot know whether it executed.
	})
	h.ID = "cloud"
	s.cloud = &h
	g := s.grant("cloud", true)
	for _, tc := range []struct{ cmd, state string }{{"lost-reply", "interrupted"}, {"reject", "failed"}} {
		spec := TaskSpec{Target: "cloud", Command: tc.cmd, RequestID: tc.cmd}
		var job, retry Event
		must(t, json.Unmarshal(s.call("POST", "tasks", spec, g.Token, 200), &job))
		s.jobs.Wait()
		v, err := s.getEvent(t.Context(), Actor{Admin: true}, job.ID, true)
		must(t, err)
		if v.State != tc.state || v.Code != nil || v.Msg == "" || strings.Contains(v.Msg, tc.cmd) {
			t.Errorf("%s state=%s code=%v message=%q", tc.cmd, v.State, v.Code, v.Msg)
		}
		must(t, json.Unmarshal(s.call("POST", "tasks", spec, g.Token, 200), &retry))
		s.call("POST", fmt.Sprintf("tasks/%d/cancel", v.ID), object{}, g.Token, 409)
		if retry.ID != v.ID || retry.State != v.State {
			t.Error("lost original execution state on retry")
		}
	}
	if received.Load() != 2 || logins.Load() != 2 {
		t.Fatal("an ambiguous command was repeated")
	}
}

func TestConcurrentCancelRetries(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", false)
	other := s.grant("cloud", false)
	var v Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: "cloud", Command: "pwd"}, g.Token, 200), &v))
	path := fmt.Sprintf("tasks/%d/cancel", v.ID)
	p := cliServer(t, s.handler.ServeHTTP)
	p.Token = g.Token
	p.via = "MCP"
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			got, err := p.task(t.Context(), v.ID, true)
			if err != nil || got.State != "canceled" || got.ID != v.ID {
				t.Errorf("concurrent cancel returned %q with %v", got.State, err)
			}
		})
	}
	close(start)
	wg.Wait()
	s.call("POST", path, object{}, other.Token, 404)
	var count int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='access' AND parent=? AND source='MCP'", v.ID).Scan(&count))
	if count != 1 {
		t.Fatalf("expected a single recorded cancellation, got %d", count)
	}
}

func TestDuplicateCancelWhileStopping(t *testing.T) {
	s := testServer(t)
	s.setup()
	h := Host{ID: "cloud", Name: "CloudShell"}
	s.cloud = &h
	g := s.grant("cloud", true)
	u, err := s.tokenActor(t.Context(), "id", g.ID)
	must(t, err)
	id, err := s.event(u, "task", h, "test", "running", 0)
	must(t, err)
	stops := 0
	s.running[id] = &taskWorker{cancel: func() { stops++ }, done: make(chan struct{})}
	for range 2 {
		var v Event
		must(t, json.Unmarshal(s.call("POST", fmt.Sprintf("tasks/%d/cancel", id), object{}, g.Token, 200), &v))
		if v.State != "canceling" || v.ID != id {
			t.Fatal("wrong in-flight cancellation")
		}
	}
	if stops != 1 {
		t.Fatalf("stop called %d times", stops)
	}
	delete(s.running, id)
}

func TestCLICancelChecksOutcome(t *testing.T) {
	p := cliServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = reply(w, Event{ID: 13, Kind: "task", Target: "cloud", State: "running"})
	})
	if _, err := p.task(t.Context(), 13, true); err == nil || !strings.Contains(err.Error(), "aissh task 13") {
		t.Fatalf("incorrect cancel response should not be accepted: %v", err)
	}
}
