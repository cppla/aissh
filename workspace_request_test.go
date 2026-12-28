package main

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
)

func TestWorkspaceRequestRetry(t *testing.T) {
	for _, action := range []string{"restart", "rebuild"} {
		t.Run(action, func(t *testing.T) {
			s, f := workspaceServer(t)
			h, other := s.space("first", 0), s.space("second", 0)
			path := "workspaces/" + h.ID + "/"
			in := object{"request_id": "shared-key"}
			f.calls = nil
			// The browser loses the first reply. Only the original confirmation
			// may actually stop or replace the running environment.
			s.call("POST", path+action, in, "", 200)
			checkReplay := func() {
				t.Helper()
				var got struct {
					Host
					Replayed bool
				}
				must(t, json.Unmarshal(s.call("POST", path+action, in, "", 200), &got))
				if !got.Replayed || got.ID != h.ID || got.Workspace == nil || got.Workspace.State != "running" {
					t.Fatal("missing replay marker or current workspace")
				}
			}
			checkReplay()
			s.call("POST", "workspaces/"+other.ID+"/"+action, in, "", 409)
			otherAction := "restart"
			if action == "restart" {
				otherAction = "rebuild"
			}
			s.call("POST", path+otherAction, in, "", 409)

			// A different confirmation was committed just before the process
			// stopped. Its external outcome is unknown and must stay that way.
			_, err := s.beginWorkspaceAction(Actor{ID: "admin"}, other, action, digest("unfinished"))
			must(t, err)
			password := randomID(18)
			must(t, s.saveWebPassword(Actor{ID: "admin", Name: "admin", Source: "Web"}, password, false))
			must(t, s.db.Close())
			s = testAdminServer(t, s.dir, nil)
			s.manager, s.channels = f, f.root
			s.call("POST", "login", object{"password": password}, "", 200)
			checkReplay()
			b := s.call("POST", "workspaces/"+other.ID+"/"+action, object{"request_id": "unfinished"}, "", 409)
			if !strings.Contains(string(b), "中断") {
				t.Fatal("did not explain the interrupted request")
			}
			var n int
			must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='workspace' AND target=? AND detail=?", h.ID, workspaceActions[action]+" CloudShell").Scan(&n))
			if n != 1 || len(f.calls) != 1 || f.calls[0].Action != action {
				t.Fatalf("got %d events, %d manager calls", n, len(f.calls))
			}

			s.call("POST", path+"stop", object{}, "", 200)
			s.call("POST", path+action, in, "", 409)
			if len(f.calls) != 2 || f.states[h.ID] != "stopped" {
				t.Fatal("a stale confirmation revived a stopped workspace")
			}
			s.call("DELETE", "workspaces/"+h.ID, object{"confirm": h.Name}, "", 200)
			s.call("POST", path+action, in, "", 404)
			if len(f.calls) != 3 {
				t.Fatal("retry after deletion reached the manager")
			}
		})
	}
}

func TestWorkspaceRequestInProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := workspaceServer(t)
		h := s.space("busy", 0)
		path, in := "workspaces/"+h.ID+"/restart", object{"request_id": "busy"}
		f.delayAction, f.calls = "restart", nil
		first := *s
		done := make(chan struct{})
		go func() {
			defer close(done)
			first.call("POST", path, in, "", 200)
		}()
		synctest.Wait() // The first operation is inside the manager.
		if b := s.call("POST", path, in, "", 409); !strings.Contains(string(b), "处理中") {
			t.Fatal("did not explain the pending operation")
		}
		<-done
		if len(f.calls) != 1 {
			t.Fatal("concurrent retry reached the manager")
		}
	})
}

func TestWorkspaceRequestDurability(t *testing.T) {
	s, f := workspaceServer(t)
	h := s.space("durability", 1)
	path, in := "workspaces/"+h.ID+"/rebuild", object{"request_id": "durable"}
	f.calls = nil
	// If saving the request fails, the audit event must roll back with it.
	_, err := s.db.Exec(`CREATE TEMP TRIGGER fail_request BEFORE INSERT ON workspace_requests
		BEGIN SELECT RAISE(ABORT,'storage busy'); END`)
	must(t, err)
	s.call("POST", path, in, "", 500)
	var n int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='workspace' AND state='running'").Scan(&n))
	if n != 0 || len(f.calls) != 0 {
		t.Fatal("an unrecorded request changed the workspace")
	}
	_, err = s.db.Exec(`DROP TRIGGER fail_request;
		CREATE TEMP TRIGGER fail_completion BEFORE UPDATE OF state ON events
		WHEN NEW.kind='workspace' AND NEW.state='success'
		BEGIN SELECT RAISE(ABORT,'storage busy'); END`)
	must(t, err)
	s.call("POST", path, in, "", 503)
	s.call("POST", path, in, "", 409)
	must(t, s.state(h, "deleting"))
	s.call("POST", path, in, "", 410)
	must(t, s.state(h, "running"))
	_, err = s.db.Exec("DROP TRIGGER fail_completion")
	must(t, err)
	must(t, s.retryEnds())
	s.call("POST", path, in, "", 200)
	h.Workspace.Expires = now() - 1
	must(t, s.state(h, "running"))
	s.call("POST", path, in, "", 410)
	if len(f.calls) != 1 {
		t.Fatalf("got %d manager calls during audit recovery", len(f.calls))
	}
}

func TestWorkspaceRequestFailureAndLegacy(t *testing.T) {
	s, f := workspaceServer(t)
	h := s.space("test", 0)
	path := "workspaces/" + h.ID + "/"
	in := object{"request_id": "cannot-retry"}
	f.calls = nil
	for _, key := range []string{" leading", "trailing ", strings.Repeat("a", 101)} {
		s.call("POST", path+"rebuild", object{"request_id": key}, "", 400)
	}
	s.call("POST", path+"start", in, "", 400)
	f.offline = true
	s.call("POST", path+"rebuild", in, "", 503)
	f.offline = false
	s.call("POST", path+"rebuild", in, "", 409)
	if len(f.calls) != 1 {
		t.Fatal("retried a failed operation with unknown external effects")
	}
	s.call("POST", path+"rebuild", object{"request_id": "confirmed-again"}, "", 200)
	s.call("POST", path+"rebuild", object{}, "", 200)
	s.call("POST", path+"rebuild", object{}, "", 200)
	if len(f.calls) != 4 {
		t.Fatal("independent requests should still execute")
	}
}
