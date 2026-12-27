package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// The command is already accepted. A busy connection during the last
// status check must not turn the short wait into an ambiguous submission.
func TestTaskWaitWithBusyDatabase(t *testing.T) {
	for _, via := range []string{"token", "session"} {
		t.Run(via, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := testServer(t)
				s.setup()
				s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
				var token string
				s.workers = make(chan struct{}, 1)
				s.workers <- struct{}{}
				defer func() { <-s.workers }()
				spec := TaskSpec{Target: "cloud", Command: "fixture", RequestID: "busy-wait"}
				r := httptest.NewRequest("POST", "http://127.0.0.1:8022/api/tasks?wait=true", bytes.NewReader(jsonBytes(spec)))
				if via == "token" {
					token = s.grant("cloud", true).Token
					r.Header.Set("Authorization", "Bearer "+token)
				} else {
					r.Header.Set("Origin", "http://127.0.0.1:8022")
					r.AddCookie(s.cookie)
				}
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				done := make(chan struct{})
				go func() { defer close(done); s.handler.ServeHTTP(w, r) }()
				synctest.Wait()
				conn, err := s.db.Conn(t.Context())
				must(t, err)
				time.Sleep(3100 * time.Millisecond)
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Error("still waiting for the database after the three-second submission budget")
				}
				must(t, conn.Close())
				<-done
				var v Event
				must(t, json.Unmarshal(w.Body.Bytes(), &v))
				if w.Code != 200 || v.ID == 0 || v.Kind != "task" || v.Target != spec.Target || v.State != "queued" || v.Output != "" || v.Detail != "" || v.Code != nil || v.Msg == "" {
					t.Fatalf("missing task receipt, status=%d, id=%d, state=%q, message=%q", w.Code, v.ID, v.State, v.Msg)
				}
				var retry Event
				must(t, json.Unmarshal(s.call("POST", "tasks", spec, token, 200), &retry))
				if retry.ID != v.ID {
					t.Fatal("retry changed the task ID")
				}
				s.call("POST", fmt.Sprintf("tasks/%d/cancel", v.ID), object{}, token, 200)
				s.jobs.Wait()
			})
		})
	}
}

// The result is already known, but a failed final write leaves it in the
// retry queue. No cancellation can change that outcome now.
func TestTaskCancelAfterDeferredResult(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	h.ID = "cloud"
	s.cloud = &h
	u := Actor{ID: "admin", Admin: true}
	id, err := s.event(u, "task", h, "fixture", "queued", 0)
	must(t, err)
	_, err = s.db.Exec("UPDATE events SET timeout=30, secret=? WHERE id=?", s.seal(fmt.Sprint("task:", id), []byte("fixture")), id)
	must(t, err)
	v, err := s.getEvent(t.Context(), u, id, false)
	must(t, err)
	_, err = s.db.Exec(`CREATE TEMP TRIGGER busy_result BEFORE UPDATE OF state ON events
      WHEN OLD.kind='task' AND NEW.state='failed' BEGIN SELECT RAISE(ABORT,'busy'); END`)
	must(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.running[id] = &taskWorker{cancel: cancel, done: make(chan struct{})}
	// Stop just before startLocked's deferred cleanup.
	s.run(ctx, v)
	_, err = s.db.Exec("DROP TRIGGER busy_result")
	must(t, err)
	s.call("POST", fmt.Sprintf("tasks/%d/cancel", id), object{}, "", 409)
	must(t, s.retryEnds())
	got, err := s.getEvent(t.Context(), u, id, true)
	must(t, err)
	var decisions int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='access' AND parent=?", id).Scan(&decisions))
	if ctx.Err() != nil || decisions != 0 || calls.Load() != 1 || got.State != "failed" || got.Code == nil || *got.Code != 7 || got.Output != "fixture-output\n" {
		t.Fatalf("late cancel changed the result: state=%q, canceled=%v, decisions=%d, logins=%d", got.State, ctx.Err(), decisions, calls.Load())
	}
}

func TestQueuedTaskWorkspaceExpiry(t *testing.T) {
	for _, first := range []string{"slot", "cleanup"} {
		t.Run(first, func(t *testing.T) {
			s, _ := workspaceServer(t)
			h := s.space("temporary", 1)
			g := s.grant(h.ID, true)
			s.workers = make(chan struct{}, 1)
			s.workers <- struct{}{}
			var task Event
			func() {
				defer func() { <-s.workers }()
				must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "fixture"}, g.Token, 200), &task))
				h.Workspace.Expires = now() - 1
				must(t, s.state(h, "running"))
				if first == "cleanup" {
					done := s.running[task.ID].done
					must(t, s.reconcile(t.Context()))
					select {
					case <-done:
					case <-time.After(3 * time.Second):
						t.Fatal("expired job was still waiting for an execution slot")
					}
				}
			}()
			s.jobs.Wait()
			if first == "slot" {
				must(t, s.reconcile(t.Context()))
			}
			got, err := s.getEvent(t.Context(), Actor{Admin: true}, task.ID, false)
			must(t, err)
			var cleared bool
			var attempts int
			must(t, s.db.QueryRow("SELECT secret IS NULL,(SELECT count(*) FROM events WHERE kind='ssh' AND parent=?) FROM events WHERE id=?", task.ID, task.ID).Scan(&cleared, &attempts))
			if got.State != "rejected" || !strings.Contains(got.Msg, "到期") || !cleared || attempts != 0 || len(s.running) != 0 || len(s.workers) != 0 {
				t.Fatalf("state=%s message=%q cleared=%t attempts=%d workers=%d", got.State, got.Msg, cleared, attempts, len(s.running))
			}
		})
	}
}
