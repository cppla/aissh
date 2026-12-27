package main

import (
	"encoding/json"
	"testing"
)

// A slot can open during the interval between grant expiration and the next
// maintenance tick. A job that never ran should have the same outcome either way.
func TestQueuedTaskExpiresBeforeMaintenance(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	h.ID = "cloud"
	s.cloud = &h
	g := s.grant(h.ID, true)
	s.workers = make(chan struct{}, 1)
	s.workers <- struct{}{}
	var task Event
	func() {
		defer func() { <-s.workers }()
		must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "fixture"}, g.Token, 200), &task))
		_, err := s.db.Exec("UPDATE tokens SET expires=1 WHERE id=?", g.ID)
		must(t, err)
	}()
	s.jobs.Wait()
	must(t, s.expireApprovals())
	got, err := s.getEvent(t.Context(), Actor{Admin: true}, task.ID, true)
	must(t, err)
	var cleared bool
	must(t, s.db.QueryRow("SELECT secret IS NULL FROM events WHERE id=?", task.ID).Scan(&cleared))
	if got.State != "rejected" || got.Code != nil || !cleared || calls.Load() != 0 || len(s.running) != 0 {
		t.Fatalf("expired queued task: state=%s, cleared=%v, attempts=%d, workers=%d", got.State, cleared, calls.Load(), len(s.running))
	}
}

// An SSH login may finish after approval expires. The login is real but the
// request was never sent for execution, so keep the decision separate.
func TestTaskExpiresDuringLogin(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	h.ID = "cloud"
	s.cloud = &h
	g := s.grant(h.ID, true)
	_, err := s.db.Exec(`CREATE TEMP TRIGGER expire_on_login AFTER UPDATE OF state ON events
        WHEN NEW.kind='ssh' AND NEW.state='success' BEGIN
        UPDATE tokens SET expires=1 WHERE id=NEW.owner; END`)
	must(t, err)
	var task Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "fixture"}, g.Token, 200), &task))
	s.jobs.Wait()
	got, err := s.getEvent(t.Context(), Actor{Admin: true}, task.ID, true)
	must(t, err)
	if got.State != "rejected" || got.Output != "" || got.Code != nil || calls.Load() != 1 {
		t.Fatalf("grant expired before dispatch: state=%s, logins=%d, output=%q", got.State, calls.Load(), got.Output)
	}
}
