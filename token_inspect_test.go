package main

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

func inspectionTokenInventory(t *testing.T, s *testApp) {
	t.Helper()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	for _, h := range []Host{
		{ID: "node-a", Name: "Alpha", Address: "example.invalid", User: "ops", Port: 22, Group: "test", Auth: "key", Fingerprint: "demo"},
		{ID: "node-b", Name: "Beta", Address: "second.invalid", User: "ops", Port: 22},
		{ID: "cs-0123456789abcdef01234567", Name: "Space", Workspace: &workspace{State: "stopped"}},
	} {
		_, err := s.db.Exec("INSERT INTO hosts(id,name,public,secret) VALUES(?,?,?,?)", h.ID, h.Name, jsonBytes(h), s.seal("host:"+h.ID, jsonBytes(credential{})))
		must(t, err)
	}
}

func TestInspectionTokenAccess(t *testing.T) {
	s := testServer(t)
	s.setup()
	inspectionTokenInventory(t, s)
	s.call("PUT", "hosts/node-a/note", object{"note": "shared memo", "tags": []string{"demo"}, "shareNote": true, "baseRevision": ""}, "", 200)
	in := object{"name": "inventory", "hosts": []string{"node-a"}, "days": 1, "inspect": true, "request_id": "read-only-request"}
	var g grant
	must(t, json.Unmarshal(s.call("POST", "tokens", in, "", 200), &g))
	if g.ID == "" || g.Token == "" {
		t.Fatal("inspection grant missing")
	}
	var got []object
	must(t, json.Unmarshal(s.call("GET", "hosts", nil, g.Token, 200), &got))
	if len(got) != 1 || !maps.Equal(got[0], object{"id": "node-a", "name": "Alpha"}) {
		t.Fatal("expected only the authorized SSH host ID and name")
	}
	s.call("GET", "doctor", nil, g.Token, 200)
	s.call("POST", "tasks", TaskSpec{Target: "node-a", Command: "pwd"}, g.Token, 403)
	s.call("GET", "tasks", nil, g.Token, 403)
	s.call("GET", "tasks/1?tail=10", nil, g.Token, 403)
	for _, action := range []string{"approve", "reject", "cancel"} {
		s.call("POST", "tasks/1/"+action, object{}, g.Token, 403)
	}
	s.call("GET", "events", nil, g.Token, 403)
	s.call("PUT", "hosts/node-a/pin", object{"pinned": true}, g.Token, 403)
	var tasks int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='task'").Scan(&tasks))
	if tasks != 0 {
		t.Fatal("read-only request created a task")
	}
	var replay object
	must(t, json.Unmarshal(s.call("POST", "tokens", in, "", 200), &replay))
	if _, issued := replay["token"]; issued || replay["id"] != g.ID || replay["replayed"] != true {
		t.Fatal("inspection retry must only return original metadata")
	}
	in["inspect"] = false
	s.call("POST", "tokens", in, "", 409)
	var list []object
	must(t, json.Unmarshal(s.call("GET", "tokens", nil, "", 200), &list))
	if len(list) != 1 || list[0]["inspect"] != true || list[0]["auto"] != false {
		t.Fatal("incorrect inspection mode in token list")
	}
	var detail string
	must(t, s.db.QueryRow("SELECT detail FROM events WHERE kind='access' AND detail LIKE '创建令牌 %'").Scan(&detail))
	if !strings.Contains(detail, "只读巡检") {
		t.Fatal("missing inspection mode in audit")
	}
	s.call("DELETE", "tokens/"+g.ID, nil, "", 200)
	s.call("GET", "hosts", nil, g.Token, 401)
}

func TestInspectionTokenScope(t *testing.T) {
	s := testServer(t)
	s.setup()
	inspectionTokenInventory(t, s)
	in := object{"name": "demo", "hosts": []string{"node-a"}, "days": 1, "inspect": true, "auto": true}
	s.call("POST", "tokens", in, "", 400)
	delete(in, "auto")
	for _, invalid := range []string{"cloud", "cs-0123456789abcdef01234567"} {
		in["hosts"] = []string{"node-a", invalid}
		s.call("POST", "tokens", in, "", 400)
	}
	checkTokenWrites(t, s, 0, 0)
}

func TestInspectionTokenUpgrade(t *testing.T) {
	dir, password := t.TempDir(), randomID(18)
	open := func(preset *initialAdmin) *testApp {
		s := testAdminServer(t, dir, preset)
		s.call("POST", "login", object{"username": "ops", "password": password}, "", 200)
		return s
	}
	s := open(&initialAdmin{Username: "ops", Hash: newPassword(password)})
	inspectionTokenInventory(t, s)
	automatic := s.grant("node-a", true)
	in := object{"name": "legacy", "hosts": []string{"node-a"}, "days": 7, "request_id": "legacy-key"}
	var manual grant
	must(t, json.Unmarshal(s.call("POST", "tokens", in, "", 200), &manual))
	// Model a pre-upgrade database, including the precise request format it persisted.
	_, err := s.db.Exec("ALTER TABLE tokens DROP COLUMN inspect")
	must(t, err)
	_, err = s.db.Exec("UPDATE token_requests SET content_hash=? WHERE token_id=?", digest(`["legacy",["node-a"],false,7]`), manual.ID)
	must(t, err)
	must(t, s.db.Close())
	s = open(nil)
	for id, auto := range map[string]bool{automatic.ID: true, manual.ID: false} {
		u, err := s.tokenActor(t.Context(), "id", id)
		must(t, err)
		if u.Inspect || u.Auto != auto {
			t.Fatal("upgrade changed an existing token mode")
		}
		must(t, s.checkTaskGrant(t.Context(), u, "node-a"))
	}
	var retry object
	must(t, json.Unmarshal(s.call("POST", "tokens", in, "", 200), &retry))
	if retry["replayed"] != true || retry["id"] != manual.ID {
		t.Fatal("legacy grant was issued twice")
	}
	in["inspect"] = true
	s.call("POST", "tokens", in, "", 409)
	in["request_id"] = "new-inspection-key"
	var g grant
	must(t, json.Unmarshal(s.call("POST", "tokens", in, "", 200), &g))
	must(t, s.db.Close())
	s = open(nil)
	u, err := s.tokenActor(t.Context(), "id", g.ID)
	must(t, err)
	if !u.Inspect || u.Auto || s.checkTaskGrant(t.Context(), Actor{ID: g.ID}, "node-a") != errTaskGrant {
		t.Fatal("restart allowed command execution with an inspection grant")
	}
	s.call("GET", "hosts", nil, g.Token, 200)
	s.call("GET", "tasks", nil, g.Token, 403)
	_, err = s.db.Exec("UPDATE tokens SET expires=? WHERE id=?", now(), g.ID)
	must(t, err)
	s.call("GET", "hosts", nil, g.Token, 401)
}
