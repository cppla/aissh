package main

import "testing"

func TestWorkspaceRestartRequiresRunning(t *testing.T) {
	s, f := workspaceServer(t)
	h := s.space("restart", 0)
	path := "workspaces/" + h.ID + "/"

	// The restart confirmation was opened before another client stopped the space.
	for _, step := range []struct {
		action string
		status int
		state  string
	}{
		{"stop", 200, "stopped"},
		{"restart", 409, "stopped"},
		{"start", 200, "running"},
		{"restart", 200, "running"},
	} {
		before := len(f.calls)
		s.call("POST", path+step.action, object{}, "", step.status)
		var actions []string
		for _, call := range f.calls[before:] {
			if call.Action != "list" {
				actions = append(actions, call.Action)
			}
		}
		if step.status == 409 {
			if len(actions) != 0 {
				t.Fatalf("rejected restart reached manager: %v", actions)
			}
		} else if len(actions) != 1 || actions[0] != step.action {
			t.Fatalf("%s: manager actions = %v", step.action, actions)
		}
		saved, err := s.workspaceHost(h.ID)
		must(t, err)
		if saved.Workspace.State != step.state || f.states[h.ID] != step.state {
			t.Fatalf("%s: stored = %q, manager = %q, want %q", step.action, saved.Workspace.State, f.states[h.ID], step.state)
		}
	}
}

func TestWorkspaceRestartExpiredAndRemoved(t *testing.T) {
	s, _ := workspaceServer(t)
	h := s.space("temporary", 1)
	path := "workspaces/" + h.ID + "/restart"
	h.Workspace.Expires = now() - 1
	must(t, s.state(h, "stopped"))
	s.call("POST", path, object{}, "", 410)
	must(t, s.reconcile(t.Context()))
	s.call("POST", path, object{}, "", 404)
}
