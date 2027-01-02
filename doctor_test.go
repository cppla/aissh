package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"testing"
)

func TestDoctorIsReadOnly(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, logins := sshFixture(t)
	h.ID = "cloud"
	s.cloud = &h
	manual, auto := s.grant(h.ID, false), s.grant(h.ID, true)
	revoked := s.grant(h.ID, true)
	s.call("DELETE", "tokens/"+revoked.ID, nil, "", 200)
	s.call("GET", "doctor", nil, "", 401) // An admin cookie cannot substitute for a bearer token.
	s.call("GET", "doctor", nil, revoked.Token, 401)
	_, err := s.db.Exec("PRAGMA query_only = ON")
	must(t, err)
	defer s.db.Exec("PRAGMA query_only = OFF")
	for _, tt := range []struct {
		g    grant
		mode string
	}{{manual, "manual"}, {auto, "automatic"}} {
		data := s.call("GET", "doctor", nil, tt.g.Token, 200)
		var v agentStatus
		must(t, json.Unmarshal(data, &v))
		if v.Version != appVersion || v.Approval != tt.mode || v.Targets != 1 || v.Inactive != 0 || v.Expires <= now() ||
			!slices.Equal(v.Features, []string{"task_filters", "task_wait", "output_pages", "output_tail", "cancel_retry"}) || !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$`).MatchString(v.Version) {
			t.Fatal("wrong version, grant or capability report")
		}
		for _, sensitive := range []string{tt.g.Token, tt.g.ID, h.Address, h.Fingerprint} {
			if bytes.Contains(data, []byte(sensitive)) {
				t.Fatal("diagnostics included credentials or inventory details")
			}
		}
	}
	if logins.Load() != 0 {
		t.Fatalf("diagnostics opened %d SSH connections", logins.Load())
	}
}

func TestDoctorStoppedWorkspace(t *testing.T) {
	s, _ := workspaceServer(t)
	space := s.space("Development", 0)
	g := s.grant(space.ID, false)
	s.call("POST", "workspaces/"+space.ID+"/stop", object{}, "", 200)
	var status agentStatus
	must(t, json.Unmarshal(s.call("GET", "doctor", nil, g.Token, 200), &status))
	if status.Targets != 1 || status.Inactive != 1 || status.Approval != "manual" {
		t.Fatalf("incorrect grant status: %+v", status)
	}
}
