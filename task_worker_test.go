package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestWorkerCancelBeforeFinalWrite(t *testing.T) {
	s := testServer(t)
	// The empty synthetic host fails locally before dialing.
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	admin := Actor{ID: "admin", Admin: true}
	id, err := s.event(admin, "task", *s.cloud, "fixture", "queued", 0)
	must(t, err)
	_, err = s.db.Exec("UPDATE events SET timeout=30, secret=? WHERE id=?", s.seal(fmt.Sprint("task:", id), []byte("fixture")), id)
	must(t, err)
	v, err := s.getEvent(admin, id, false)
	must(t, err)
	func() {
		s.tasksMu.Lock()
		defer s.tasksMu.Unlock()
		s.startLocked(v)
		// Hold the cancellation lock until the worker has a result to save.
		deadline := time.Now().Add(5 * time.Second)
		for {
			var ready bool
			must(t, s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM events WHERE parent=? AND kind='ssh' AND state='failed')", id).Scan(&ready))
			if ready {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("worker did not finish its login attempt")
			}
			time.Sleep(time.Millisecond)
		}
		_, err := s.db.Exec("UPDATE events SET state='canceling' WHERE id=?", id)
		must(t, err)
		s.running[id]()
	}()
	s.jobs.Wait()
	got, err := s.getEvent(admin, id, false)
	must(t, err)
	if got.State != "canceled" || got.Code != nil {
		t.Fatalf("accepted cancellation overwritten by %s, code %v", got.State, got.Code)
	}
}

func TestWorkerCanceledQueueRetryUnavailableTarget(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", true)
	s.workers = make(chan struct{}, 1)
	s.workers <- struct{}{}
	spec := TaskSpec{Target: "cloud", Command: "fixture", RequestID: "retry-unavailable"}
	var v Event
	func() {
		defer func() { <-s.workers }()
		must(t, json.Unmarshal(s.call("POST", "tasks", spec, g.Token, 200), &v))
		if v.State != "queued" {
			t.Fatalf("unexpected state %s", v.State)
		}
		s.call("POST", fmt.Sprintf("tasks/%d/cancel", v.ID), struct{}{}, g.Token, 200)
	}()
	s.jobs.Wait()
	var cleared, attempted bool
	must(t, s.db.QueryRow(`SELECT secret IS NULL, EXISTS(SELECT 1 FROM events WHERE parent=? AND kind='ssh')
		FROM events WHERE id=?`, v.ID, v.ID).Scan(&cleared, &attempted))
	if !cleared || attempted || len(s.running) != 0 || len(s.workers) != 0 {
		t.Fatal("queued cancellation left work behind or attempted an SSH login")
	}
	s.cloud = nil
	var retry Event
	must(t, json.Unmarshal(s.call("POST", "tasks", spec, g.Token, 200), &retry))
	if retry.ID != v.ID || retry.State != "canceled" {
		t.Fatalf("retry did not return previous task: %+v", retry)
	}
	spec.Command = "different"
	s.call("POST", "tasks", spec, g.Token, 409)
	spec.RequestID = "new"
	s.call("POST", "tasks", spec, g.Token, 404)
}
