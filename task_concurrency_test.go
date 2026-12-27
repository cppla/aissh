package main

import (
	"net/http/httptest"
	"sync"
	"testing"
)

func TestConcurrentTaskRetriesByToken(t *testing.T) {
	s := testServer(t)
	s.setup()
	host, logins := sshFixture(t)
	host.ID = "cloud"
	s.cloud = &host
	api := httptest.NewServer(s.handler)
	defer api.Close()

	// Even agents with identical names, commands and request IDs are independent.
	commands := []string{"pwd", "date", "pwd"}
	agents := make([]profile, len(commands))
	for i := range agents {
		agents[i] = profile{URL: api.URL, Token: s.grant("cloud", true).Token, via: "MCP"}
	}
	specFor := func(i int) TaskSpec {
		return TaskSpec{Target: "cloud", Command: commands[i], RequestID: "step-1"}
	}
	type submission struct {
		event taskPage
		err   error
	}
	const attempts = 8
	results := make([][attempts]submission, len(agents))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, agent := range agents {
		for j := range attempts {
			wg.Go(func() {
				<-start
				spec := specFor(i)
				if j%2 == 1 {
					spec.Timeout = 900 // Explicit and implicit defaults are equivalent.
				}
				r := &results[i][j]
				r.event, r.err = agent.run(t.Context(), spec)
			})
		}
	}
	close(start)
	wg.Wait()
	s.jobs.Wait()

	seen := make(map[int64]bool)
	for i, agent := range agents {
		id := results[i][0].event.ID
		for j, r := range results[i] {
			must(t, r.err)
			if id <= 0 || r.event.ID != id || r.event.Detail != commands[i] || r.event.Source != "MCP" {
				t.Fatalf("agent %d attempt %d: expected task %d for %q, got %+v", i, j, id, commands[i], r.event)
			}
		}
		if seen[id] {
			t.Fatalf("different tokens shared task %d", id)
		}
		seen[id] = true
		// A lost response after execution must recover the original exit status.
		retry, err := agent.run(t.Context(), specFor(i))
		must(t, err)
		if retry.ID != id || retry.State != "failed" || retry.Code == nil || *retry.Code != 7 {
			t.Fatalf("agent %d retry did not recover task %d: %+v", i, id, retry)
		}
		changed := specFor(i)
		changed.Timeout = 30
		s.call("POST", "tasks", changed, agent.Token, 409)
	}
	s.jobs.Wait()
	var count int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='task'").Scan(&count))
	if count != len(agents) || int(logins.Load()) != len(agents) {
		t.Fatalf("expected one task and SSH login per token, got %d tasks and %d logins", count, logins.Load())
	}

	fresh := specFor(0)
	fresh.RequestID = "step-2"
	next, err := agents[0].run(t.Context(), fresh)
	must(t, err)
	s.jobs.Wait()
	if next.ID <= 0 || seen[next.ID] || int(logins.Load()) != len(agents)+1 {
		t.Fatal("a fresh request ID must execute the same command again")
	}
}
