package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestMaskedRetryAfterCompletion(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	token := s.grant("cloud", false).Token
	original := TaskSpec{Target: "cloud", Command: "echo token=example-a", Timeout: 120, RequestID: "review"}
	var event Event
	submit := func(spec TaskSpec, status int) Event {
		var got Event
		b := s.call("POST", "tasks", spec, token, status)
		if bytes.Contains(b, []byte("example-")) {
			t.Fatal("unmasked response")
		}
		if status == 200 {
			must(t, json.Unmarshal(b, &got))
		}
		return got
	}
	event = submit(original, 200)
	other := original
	other.Command = "echo token=example-b"
	if event.State != "pending" || event.Detail != redact(other.Command) {
		t.Fatal("expected two identical masked summaries")
	}
	for _, phase := range []string{"pending", "rejected"} {
		if phase == "rejected" {
			s.finish(event.ID, "rejected", "", nil, nil)
		}
		if repeat := submit(original, 200); repeat.ID != event.ID || repeat.State != phase || repeat.Timeout != 120 {
			t.Fatalf("retry did not recover %s task", phase)
		}
		submit(other, 409)
		masked := original
		masked.Command = event.Detail
		submit(masked, 409)
	}
	var originalGone bool
	must(t, s.db.QueryRow("SELECT secret IS NULL FROM events WHERE id=?", event.ID).Scan(&originalGone))
	if !originalGone {
		t.Fatal("original command not cleared")
	}
	// Legacy redacted summaries without verification data must not silently match.
	_, err := s.db.Exec("DELETE FROM masked_requests WHERE event_id=?", event.ID)
	must(t, err)
	submit(original, 409)
	var n int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='task'").Scan(&n))
	if n != 1 {
		t.Fatalf("created %d tasks", n)
	}
}

func TestExpiredApprovalsDoNotBlockOtherJobs(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	expired, active := s.grant("cloud", false), s.grant("cloud", false)
	for _, g := range []grant{expired, active} {
		s.call("POST", "tasks", TaskSpec{Target: "cloud", Command: "pwd"}, g.Token, 200)
	}
	_, err := s.db.Exec("UPDATE tokens SET expires=1 WHERE id=?", expired.ID)
	must(t, err)
	must(t, s.expireApprovals())
	must(t, s.expireApprovals())
	for _, tc := range []struct {
		owner, state string
		removed      bool
	}{{expired.ID, "rejected", true}, {active.ID, "pending", false}} {
		var state string
		var removed bool
		must(t, s.db.QueryRow("SELECT state, secret IS NULL FROM events WHERE kind='task' AND owner=?", tc.owner).Scan(&state, &removed))
		if state != tc.state || removed != tc.removed {
			t.Fatalf("wrong expiry result: %s, cleared %v", state, removed)
		}
	}
}
