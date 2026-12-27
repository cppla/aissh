package main

import (
	"encoding/json"
	"fmt"
	"testing"
)

// The access record and task transition must either both commit or both
// disappear. Failure must not send a stop signal or consume an approval.
func TestTaskDecisionRollback(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	h.ID = "cloud"
	s.cloud = &h
	reviewer := s.grant(h.ID, false)
	for _, action := range []string{"reject", "cancel", "approve"} {
		var task Event
		must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "fixture"}, reviewer.Token, 200), &task))
		path := fmt.Sprintf("tasks/%d/%s", task.ID, action)
		count := func() int {
			var n int
			must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='access' AND parent=?", task.ID).Scan(&n))
			return n
		}
		previous := count()
		restore := blockAuthAudit(t, s)
		s.call("POST", path, object{}, "", 500)
		restore()
		s.jobs.Wait()
		checkPending := func() {
			t.Helper()
			got, err := s.getEvent(Actor{Admin: true}, task.ID, false)
			must(t, err)
			if got.State != "pending" || calls.Load() != 0 || count() != previous {
				t.Errorf("%s left state=%s, logins=%d, decisions=%d after rollback", action, got.State, calls.Load(), count()-previous)
			} else if command, err := s.taskCommand(task.ID); err != nil || command != "fixture" {
				t.Errorf("%s lost the pending command", action)
			}
		}
		checkPending()
		if action == "approve" {
			_, err := s.db.Exec("CREATE TEMP TRIGGER fail_approval BEFORE UPDATE OF state ON events WHEN NEW.kind='task' BEGIN SELECT RAISE(ABORT, 'storage offline'); END")
			must(t, err)
			s.call("POST", path, object{}, "", 500)
			_, err = s.db.Exec("DROP TRIGGER fail_approval")
			must(t, err)
			checkPending()
		}
		s.call("POST", path, object{}, "", 200)
		s.jobs.Wait()
		if count() != previous+1 {
			t.Fatalf("%s should have exactly one decision", action)
		}
		if action == "approve" && calls.Load() != 1 {
			t.Fatal("retry should start exactly one job")
		}
	}
}

func TestQueuedCancelRollback(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	h.ID = "cloud"
	s.cloud = &h
	s.workers = make(chan struct{}, 1)
	s.workers <- struct{}{}
	var task Event
	func() {
		defer func() { <-s.workers }()
		must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "fixture"}, "", 200), &task))
		restore := blockAuthAudit(t, s)
		s.call("POST", fmt.Sprintf("tasks/%d/cancel", task.ID), object{}, "", 500)
		restore()
	}()
	s.jobs.Wait()
	got, err := s.getEvent(Actor{Admin: true}, task.ID, true)
	must(t, err)
	if calls.Load() != 1 || got.Output != "fixture-output\n" {
		t.Fatalf("failed cancellation stopped a queued task: state=%s, logins=%d", got.State, calls.Load())
	}
}

func TestTaskReviewOnlyForPendingWebDetail(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", false)
	cmd := "echo token=placeholder"
	var task Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: "cloud", Command: cmd}, g.Token, 200), &task))
	path := fmt.Sprintf("tasks/%d", task.ID)
	check := func(token, state, expected string) {
		t.Helper()
		var result struct {
			Event
			Original string `json:"review"`
		}
		must(t, json.Unmarshal(s.call("GET", path, nil, token, 200), &result))
		if result.State != state || result.Original != expected || result.Detail != redact(cmd) {
			t.Fatal("unexpected command in task detail")
		}
	}
	check("", "pending", cmd)
	check(g.Token, "pending", "")
	s.call("POST", path+"/reject", object{}, "", 200)
	check("", "rejected", "")
	check(g.Token, "rejected", "")
}
