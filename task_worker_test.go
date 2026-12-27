package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestWorkerDoesNotInventSSHExitCode(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, command string) {
		fmt.Fprint(ch, "started")
		switch command {
		case "signal":
			ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
				Signal string
				Core   bool
				Msg    string
				Lang   string
			}{Signal: "TERM"}))
		case "status-143":
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{143}))
		}
	})
	h.ID = "cloud"
	s.cloud = &h
	g := s.grant(h.ID, true)
	for _, command := range []string{"no-status", "signal", "status-143"} {
		spec := TaskSpec{Target: h.ID, Command: command, RequestID: command}
		var task, result, retry Event
		must(t, json.Unmarshal(s.call("POST", "tasks", spec, g.Token, 200), &task))
		s.jobs.Wait()
		must(t, json.Unmarshal(s.call("GET", fmt.Sprintf("tasks/%d", task.ID), nil, g.Token, 200), &result))
		if result.Output != "started" || !strings.Contains(result.Msg, "退出码") {
			t.Errorf("missing output or exit information for %s", command)
		}
		if command == "status-143" {
			if result.State != "failed" || result.Code == nil || *result.Code != 143 {
				t.Error("a real exit status was confused with an SSH signal")
			}
		} else if result.State != "interrupted" || result.Code != nil {
			t.Errorf("%s: state=%s code=%v msg=%s output=%q", command, result.State, result.Code, result.Msg, result.Output)
		}
		must(t, json.Unmarshal(s.call("POST", "tasks", spec, g.Token, 200), &retry))
		if retry.ID != task.ID || retry.State != result.State {
			t.Error("retry must return the original task")
		}
	}
	if calls.Load() != 3 {
		t.Fatal("a task with an unknown remote outcome ran twice")
	}
}

func TestWithdrawnGrantReleasesQueueButKeepsRunningJob(t *testing.T) {
	for _, how := range []string{"revoked", "expired", "rollback"} {
		t.Run(how, func(t *testing.T) {
			s := testServer(t)
			s.setup()
			s.workers = make(chan struct{}, 1)
			started, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			h, calls := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, command string) {
				if command == "long" {
					close(started)
					<-release
				}
				fmt.Fprint(ch, command)
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
			})
			var saved Host
			must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &saved))
			h.ID = "cloud"
			s.cloud = &h
			var g grant
			must(t, json.Unmarshal(s.call("POST", "tokens", object{
				"name": "agent", "hosts": []string{h.ID, saved.ID}, "auto": true, "days": 1,
			}, "", 200), &g))
			var running, waiting Event
			must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "long"}, g.Token, 200), &running))
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("first job did not start")
			}
			must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: saved.ID, Command: "short"}, g.Token, 200), &waiting))
			switch how {
			case "expired":
				_, err := s.db.Exec("UPDATE tokens SET expires=1 WHERE id=?", g.ID)
				must(t, err)
				must(t, s.expireApprovals())
			case "revoked":
				s.call("DELETE", "tokens/"+g.ID, nil, "", 200)
			case "rollback":
				restore := blockAuthAudit(t, s)
				s.call("DELETE", "tokens/"+g.ID, nil, "", 500)
				restore()
			}
			if how != "rollback" {
				var state string
				var cleared bool
				must(t, s.db.QueryRow("SELECT state,secret IS NULL FROM events WHERE id=?", waiting.ID).Scan(&state, &cleared))
				if state != "rejected" || !cleared {
					t.Fatalf("invalid grant still occupies queue: state=%s cleared=%v", state, cleared)
				}
				deadline := time.Now().Add(3 * time.Second)
				for {
					s.tasksMu.Lock()
					queued := s.running[waiting.ID] != nil
					s.tasksMu.Unlock()
					if !queued {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("rejected worker is still waiting for an execution slot")
					}
					time.Sleep(time.Millisecond)
				}
				// Removing the idle host must not depend on an unrelated SSH command.
				s.call("DELETE", "hosts/"+saved.ID, nil, "", 200)
			}
			resume()
			s.jobs.Wait()
			read := func(id int64) Event {
				v, err := s.getEvent(t.Context(), Actor{Admin: true}, id, true)
				must(t, err)
				return v
			}
			if v := read(running.ID); v.State != "success" || v.Output != "long" {
				t.Fatalf("already running job was changed: %s", v.State)
			}
			v := read(waiting.ID)
			if how == "rollback" {
				if calls.Load() != 3 || v.State != "success" || v.Output != "short" {
					t.Fatal("failed grant withdrawal canceled the queued worker")
				}
			} else if calls.Load() != 2 || v.State != "rejected" {
				t.Fatal("rejected worker dialed SSH or overwrote the final state")
			}
		})
	}
}

func TestRunningWorkerRetriesProgressWithoutStoppingSSH(t *testing.T) {
	s := testServer(t)
	s.setup()
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	h, calls := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, _ string) {
		fmt.Fprintln(ch, "first")
		<-release
		fmt.Fprintln(ch, "second")
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
	})
	h.ID = "cloud"
	s.cloud = &h
	// RAISE(FAIL) leaves the trigger's marker visible without committing the
	// partial output, so the test can restore storage at the first failure.
	_, err := s.db.Exec(`CREATE TEMP TABLE attempts(id INTEGER);
 CREATE TEMP TRIGGER no_progress BEFORE UPDATE OF result ON events
 WHEN OLD.kind='task' AND NEW.state='running' BEGIN
 INSERT INTO attempts VALUES(NEW.id);
 SELECT RAISE(FAIL,'temporary progress write failure'); END`)
	must(t, err)
	var task Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: "cloud", Command: "stream", Timeout: 30}, "", 200), &task))
	read := func() Event {
		t.Helper()
		v, err := s.getEvent(t.Context(), Actor{Admin: true}, task.ID, true)
		must(t, err)
		return v
	}
	deadline := time.Now().Add(12 * time.Second)
	blocked := true
	for {
		v := read()
		if v.State != "queued" && v.State != "running" {
			t.Fatalf("progress write failure ended the SSH command: %s %s", v.State, v.Msg)
		}
		if blocked {
			var attempts int
			must(t, s.db.QueryRow("SELECT count(*) FROM attempts WHERE id=?", task.ID).Scan(&attempts))
			if attempts > 0 {
				_, err := s.db.Exec("DROP TRIGGER no_progress")
				must(t, err)
				blocked = false
			}
		} else if v.Output == "first\n" {
			break // No more bytes were sent. The old snapshot itself was retried.
		}
		if time.Now().After(deadline) {
			t.Fatalf("partial output did not recover, still blocked=%v", blocked)
		}
		time.Sleep(20 * time.Millisecond)
	}
	resume()
	s.jobs.Wait()
	v := read()
	if calls.Load() != 1 || v.State != "success" || v.Code == nil || *v.Code != 0 || v.Output != "first\nsecond\n" {
		t.Fatalf("expected one complete execution, got %d logins, %s, %q", calls.Load(), v.State, v.Output)
	}
}

func TestCompletedWorkerRetriesStorageWithoutRerunningSSH(t *testing.T) {
	s := testServer(t)
	s.setup()
	host, calls := sshFixture(t)
	host.ID = "cloud"
	s.cloud = &host
	_, err := s.db.Exec(`CREATE TEMP TRIGGER block_worker_result BEFORE UPDATE OF state ON events
 WHEN OLD.kind='task' AND NEW.state='failed' BEGIN SELECT RAISE(ABORT, 'result unavailable'); END`)
	must(t, err)
	spec := TaskSpec{Target: "cloud", Command: "fixture", RequestID: "one-execution"}
	var v Event
	must(t, json.Unmarshal(s.call("POST", "tasks", spec, "", 200), &v))
	s.jobs.Wait()
	read := func() Event {
		t.Helper()
		row, err := s.getEvent(t.Context(), Actor{Admin: true}, v.ID, true)
		must(t, err)
		return row
	}
	if read().State != "running" || calls.Load() != 1 || len(s.running) != 0 {
		t.Fatal("expected a completed worker whose final write was blocked")
	}
	_, err = s.db.Exec("DROP TRIGGER block_worker_result")
	must(t, err)
	drain, err := s.auditWriter(t.TempDir())
	must(t, err)
	drain()
	got := read()
	if got.State != "failed" || got.Code == nil || *got.Code != 7 || got.Output != "fixture-output\n" {
		t.Fatalf("worker result missing after storage recovered: %s, code %v, output %q", got.State, got.Code, got.Output)
	}
	var retry Event
	must(t, json.Unmarshal(s.call("POST", "tasks", spec, "", 200), &retry))
	s.jobs.Wait()
	var cleared bool
	must(t, s.db.QueryRow("SELECT secret IS NULL FROM events WHERE id=?", v.ID).Scan(&cleared))
	if !cleared || retry.ID != v.ID || retry.State != got.State || calls.Load() != 1 {
		t.Fatal("recovery resubmitted the command or kept an executable copy")
	}
}

func TestWorkerCancelBeforeFinalWrite(t *testing.T) {
	s := testServer(t)
	// The empty synthetic host fails locally before dialing.
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	admin := Actor{ID: "admin", Admin: true}
	id, err := s.event(admin, "task", *s.cloud, "fixture", "queued", 0)
	must(t, err)
	_, err = s.db.Exec("UPDATE events SET timeout=30, secret=? WHERE id=?", s.seal(fmt.Sprint("task:", id), []byte("fixture")), id)
	must(t, err)
	v, err := s.getEvent(t.Context(), admin, id, false)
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
		s.running[id].cancel()
	}()
	s.jobs.Wait()
	got, err := s.getEvent(t.Context(), admin, id, false)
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
