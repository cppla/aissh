package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestHostNotesAndPins(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, calls := sshFixture(t)
	var host hostRecord
	must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &host))
	g := s.grant(host.ID, false)
	path := "hosts/" + host.ID
	put := func(action string, data object) hostRecord {
		t.Helper()
		var v hostRecord
		must(t, json.Unmarshal(s.call("PUT", path+"/"+action, data, "", 200), &v))
		return v
	}
	memo := object{"note": "  维护前请核对备份\n/srv/one  ", "tags": []string{"#生产", "Docker", " docker "}, "baseRevision": ""}
	s.call("PUT", path+"/note", memo, g.Token, 403)
	s.call("PUT", path+"/pin", object{"pinned": true}, g.Token, 403)
	s.call("PUT", "hosts/cloud/note", memo, "", 400)
	s.call("PUT", "hosts/missing/pin", object{"pinned": true}, "", 404)
	s.call("PUT", path+"/pin", object{}, "", 400)
	s.call("PUT", path+"/note", object{"note": "no revision"}, "", 400)
	for _, bad := range []object{
		{"tags": []string{"#"}}, {"tags": []string{strings.Repeat("运", 25)}},
		{"note": strings.Repeat("a", 2001)}, {"note": "abc\x00def"},
		{"tags": strings.Fields("a b c d e f g h i j k l m")},
		{"note": "token=demo-only", "shareNote": true},
	} {
		bad["baseRevision"] = ""
		s.call("PUT", path+"/note", bad, "", 400)
	}

	first := put("note", memo)
	pinned := put("pin", object{"pinned": true})
	if first.Memo == nil || first.Memo.Note != "维护前请核对备份\n/srv/one" ||
		!slices.Equal(first.Memo.Tags, []string{"生产", "Docker"}) || first.ShareNote ||
		first.NoteRevision == "" || pinned.NoteRevision != first.NoteRevision || !pinned.Pinned ||
		pinned.Revision != host.Revision || pinned.Memo.Note != first.Memo.Note {
		t.Fatal("normalization, privacy default or independent revisions changed")
	}
	if again := put("note", memo); again.NoteRevision != first.NoteRevision || !again.Pinned {
		t.Fatal("retry lost pin or repeated the write")
	}
	// Capture the raw response: decoding into Host alone could hide leaked metadata.
	private := s.call("GET", "hosts", nil, g.Token, 200)
	for _, text := range []string{"memo", "生产", "/srv/one", "pinned", "shareNote", "Revision"} {
		if bytes.Contains(private, []byte(text)) {
			t.Fatalf("unexpected token field %s", text)
		}
	}
	var sealed, public []byte
	must(t, s.db.QueryRow("SELECT note,public FROM host_preferences JOIN hosts ON id=host_id WHERE id=?", host.ID).Scan(&sealed, &public))
	if len(sealed) == 0 || bytes.Contains(sealed, []byte("/srv/one")) || bytes.Contains(public, []byte("生产")) {
		t.Fatal("note must be encrypted separately from connection metadata")
	}
	memo["shareNote"] = true
	s.call("PUT", path+"/note", memo, "", 409)
	memo["baseRevision"] = first.NoteRevision
	shared := put("note", memo)
	if !shared.ShareNote || !shared.Pinned || shared.NoteRevision == first.NoteRevision || calls.Load() != 1 {
		t.Fatal("preference edit changed SSH connection or pin")
	}
	var tokenHosts []Host
	must(t, json.Unmarshal(s.call("GET", "hosts", nil, g.Token, 200), &tokenHosts))
	if len(tokenHosts) != 1 || tokenHosts[0].Memo == nil || tokenHosts[0].Memo.Note != shared.Memo.Note {
		t.Fatal("authorized token missing shared note")
	}
	unknown, err := s.hosts(t.Context(), Actor{Hosts: []string{"other"}})
	must(t, err)
	if len(unknown) != 0 {
		t.Fatal("sharing changed target access")
	}
	if rows := s.call("GET", "events?kind=host", nil, "", 200); bytes.Contains(rows, []byte("生产")) ||
		bytes.Contains(rows, []byte("/srv/one")) || bytes.Count(rows, []byte("更新主机备注")) != 2 {
		t.Fatal("audit duplicated or exposed memo")
	}
	// A rename and a stale note editor cannot publish a new value.
	shared.Name, shared.Group = "renamed", "other"
	shared.Memo.Note = "ignored"
	var renamed hostRecord
	must(t, json.Unmarshal(s.call("POST", "hosts", shared, "", 200), &renamed))
	if !renamed.Pinned || renamed.Memo.Note != first.Memo.Note || renamed.NoteRevision != shared.NoteRevision {
		t.Fatal("rename changed independent preferences")
	}
	s.call("PUT", path+"/note", object{"baseRevision": first.NoteRevision, "note": "stale"}, "", 409)
	cleared := put("note", object{"baseRevision": shared.NoteRevision, "note": "", "shareNote": true})
	if cleared.Memo != nil || cleared.ShareNote || !cleared.Pinned || cleared.NoteRevision == shared.NoteRevision {
		t.Fatal("clearing a note must revoke sharing without unpinning")
	}
	if bytes.Contains(s.call("GET", "hosts", nil, g.Token, 200), []byte("memo")) {
		t.Fatal("cleared memo still shared")
	}
	s.call("DELETE", path, object{"revokeGrants": true}, "", 200)
	var n int
	must(t, s.db.QueryRow("SELECT count(*) FROM host_preferences").Scan(&n))
	if n != 0 {
		t.Fatal("deleted host left private preferences behind")
	}
	s.call("PUT", path+"/note", memo, "", 404)
}

func TestGlobalCommandFavorites(t *testing.T) {
	s := testServer(t)
	s.setup()
	a := Host{ID: "cloud", Name: "CloudShell"}
	s.cloud = &a
	b := Host{ID: "old-id", Name: "原主机"}
	g := s.grant(a.ID, false)
	human := Actor{ID: "admin", Admin: true, Name: "管理员", Source: "Web"}
	agent := Actor{ID: g.ID, Name: "Codex", Source: "MCP"}
	record := func(actor Actor, host Host, kind, detail, state string) int64 {
		t.Helper()
		id, err := s.event(actor, kind, host, detail, state, 0)
		must(t, err)
		return id
	}
	star := func(id int64, on bool, token string, status int) {
		t.Helper()
		s.call("PUT", fmt.Sprintf("events/%d/favorite", id), object{"favorite": on}, token, status)
	}
	task := record(agent, a, "task", "echo task-test", "success")
	star(task, true, g.Token, 403)
	star(task, true, "", 200)
	star(task, true, "", 200)
	star(10000, true, "", 404)
	star(record(human, b, "ssh", "not a command", "success"), true, "", 404)
	star(record(human, b, "command", "token=sample", "success"), true, "", 400)
	star(record(human, b, "command", omittedCommand, "failed"), true, "", 400)
	star(record(agent, a, "task", "pending", "pending"), true, "", 404)
	star(record(agent, a, "task", "rejected", "rejected"), true, "", 404)
	s.call("GET", "events?favorites=0", nil, "", 400)
	s.call("GET", "events?favorites=1&favorites=1", nil, "", 400)
	var latest int64
	for n := range 53 {
		latest = record(human, b, "command", fmt.Sprintf("echo 测试-%02d", n), "success")
		star(latest, true, "", 200)
	}
	for range 55 {
		record(human, a, "command", "echo unrelated", "success")
	}
	read := func(query string) []Event {
		t.Helper()
		var list []Event
		must(t, json.Unmarshal(s.call("GET", "events?kind=commands&favorites=1"+query, nil, "", 200), &list))
		for _, v := range list {
			if !v.Favorite || v.Output != "" {
				t.Fatal("favorite page contained unrelated data")
			}
		}
		return list
	}
	first := read("")
	if len(first) != 50 || first[0].ID != latest {
		t.Fatal("favorites were filtered after pagination")
	}
	// A notification carries only the event ID. Recheck that one summary
	// against the same filters even if it is outside the first page.
	single := fmt.Sprintf("&id=%d", task)
	for _, filter := range []string{"", "&target=cloud&q=TASK-test&initiator=ai"} {
		if got := read(single + filter); len(got) != 1 || got[0].ID != task {
			t.Fatalf("matching favorite not found %q", filter)
		}
	}
	for _, filter := range []string{"&q=测试", "&initiator=human", "&target=old-id", "&state=failed"} {
		if len(read(single+filter)) != 0 {
			t.Fatalf("single favorite ignored filters %q", filter)
		}
	}
	for _, invalid := range []string{"", "0", "-1", "abc", "1&id=2"} {
		s.call("GET", "events?favorites=1&id="+invalid, nil, "", 400)
	}
	next := read(fmt.Sprintf("&before=%d", first[49].ID))
	if len(next) != 4 || next[3].ID != task || len(read("&q=测试-02&target=old-id")) != 1 ||
		len(read("&initiator=ai")) != 1 || len(read("&q=原主机")) != 50 {
		t.Fatal("cross-target history or continuation incorrect")
	}
	if got := historyExportIDs(s, "?favorites=1&kind=commands&target=old-id"); len(got) != 53 {
		t.Fatal("export must match favorite filter")
	}
	if !bytes.Contains(s.call("GET", fmt.Sprintf("events/%d", task), nil, "", 200), []byte(`"favorite":true`)) {
		t.Fatal("admin detail missing favorite state")
	}
	for _, path := range []string{"tasks?favorites=1", fmt.Sprintf("tasks/%d", task)} {
		got := s.call("GET", path, nil, g.Token, 200)
		if bytes.Contains(got, []byte("favorite")) || !bytes.Contains(got, []byte("task-test")) {
			t.Fatal("token task visibility changed")
		}
	}
	star(task, false, "", 200)
	star(task, false, "", 200)
	if len(read("&target=cloud")) != 0 || len(read(single)) != 0 {
		t.Fatal("removed command still starred")
	}
	var n int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE id=? AND detail='echo task-test'", task).Scan(&n))
	if n != 1 {
		t.Fatal("unfavorite removed its source")
	}
}

func TestQueuedFavoriteAfterRejection(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", true)
	id, err := s.event(Actor{ID: g.ID, Name: "demo", Source: "MCP"}, "task", *s.cloud, "echo example", "queued", 0)
	must(t, err)
	path := fmt.Sprintf("events/%d", id)
	s.call("PUT", path+"/favorite", object{"favorite": true}, "", 200)
	if got := historyExportIDs(s, "?favorites=1&kind=commands"); !slices.Equal(got, []int64{id}) {
		t.Fatalf("queued favorite missing before rejection: %v", got)
	}
	s.call("DELETE", "tokens/"+g.ID, nil, "", 200)
	var detail Event
	must(t, json.Unmarshal(s.call("GET", path, nil, "", 200), &detail))
	if detail.State != "rejected" || detail.Detail != "echo example" || detail.Favorite {
		t.Errorf("rejected task should remain only in history, state=%q favorite=%t", detail.State, detail.Favorite)
	}
	var rows []Event
	must(t, json.Unmarshal(s.call("GET", "events?kind=commands&favorites=1", nil, "", 200), &rows))
	exported := historyExportIDs(s, "?favorites=1&kind=commands")
	if len(rows) != 0 || len(exported) != 0 {
		t.Error("rejected task still included in favorites")
	}
	if got := historyExportIDs(s, "?kind=commands"); !slices.Equal(got, []int64{id}) {
		t.Fatalf("missing audit history after rejection: %v", got)
	}
	s.call("PUT", path+"/favorite", object{"favorite": true}, "", 404)
}

func TestPreferencesUpgradeAndRestart(t *testing.T) {
	s := testServer(t)
	h, _ := sshFixture(t)
	h.ID = "preference-fixture"
	u := Actor{ID: "admin", Admin: true}
	// Simulate the pre-upgrade database, including a pre-revision host.
	_, err := s.db.Exec("DROP TABLE host_preferences; DROP TABLE command_favorites")
	must(t, err)
	_, err = s.db.Exec("INSERT INTO hosts VALUES(?,?,?,?)", h.ID, h.Name, jsonBytes(h), s.seal("host:"+h.ID, jsonBytes(h.secret)))
	must(t, err)
	id, err := s.event(u, "command", h, "echo original", "success", 0)
	must(t, err)
	must(t, s.db.Close())

	updated := testAdminServer(t, s.dir, nil)
	updated.setup()
	updated.call("PUT", "hosts/"+h.ID+"/note", object{"note": "持久备注", "tags": []string{"标签"}, "baseRevision": ""}, "", 200)
	updated.call("PUT", "hosts/"+h.ID+"/pin", object{"pinned": true}, "", 200)
	updated.call("PUT", fmt.Sprintf("events/%d/favorite", id), object{"favorite": true}, "", 200)
	must(t, updated.db.Close())

	restarted := testAdminServer(t, s.dir, nil)
	hosts, err := restarted.hosts(t.Context(), u)
	must(t, err)
	if len(hosts) != 1 || !hosts[0].Pinned || hosts[0].Memo == nil || hosts[0].Memo.Note != "持久备注" ||
		!slices.Equal(hosts[0].Memo.Tags, []string{"标签"}) || hosts[0].ShareNote {
		t.Fatal("preferences lost or re-shared on restart")
	}
	list, err := restarted.listEvents(t.Context(), u, eventFilter{kind: "commands", favorites: true}, 0)
	must(t, err)
	if len(list) != 1 || list[0].ID != id || list[0].Detail != "echo original" {
		t.Fatal("favorite did not refer to the original audit event")
	}
}
