package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Existing store tests only need the original event filters.
func (a *App) events(ctx context.Context, u Actor, kind, q, state, target string, before int64) ([]Event, error) {
	return a.listEvents(ctx, u, eventFilter{kind: kind, text: q, state: state, target: target}, before)
}

func historyExportIDs(s *testApp, filter string) []int64 {
	s.t.Helper()
	var ids []int64
	for line := range bytes.Lines(s.call("GET", "export"+filter, nil, "", 200)) {
		var v Event
		must(s.t, json.Unmarshal(line, &v))
		ids = append(ids, v.ID)
	}
	return ids
}

func TestHostHistoryFollowsIDAcrossRenameAndRemoval(t *testing.T) {
	s := testServer(t)
	s.setup()
	original, calls := sshFixture(t)
	original.Name = "原名称"
	save := func(h Host) Host {
		var saved Host
		must(t, json.Unmarshal(s.call("POST", "hosts", hostFormFixture{h, h.secret}, "", 200), &saved))
		return saved
	}
	first := save(original)
	admin := Actor{ID: "admin", Name: "操作员", Source: "Web", Admin: true}
	cmd, err := s.event(admin, "command", first, "pwd", "success", 0)
	must(t, err)
	renamed := first
	renamed.Name = "新名称"
	renamed = save(renamed)
	job, err := s.event(admin, "task", renamed, "date", "success", 0)
	must(t, err)
	check := func() {
		t.Helper()
		var rows []Event
		must(t, json.Unmarshal(s.call("GET", "events?target="+first.ID+"&kind=commands&initiator=human", nil, "", 200), &rows))
		if len(rows) != 2 || rows[0].ID != job || rows[0].Label != renamed.label() || rows[1].ID != cmd || rows[1].Label != first.label() {
			t.Fatalf("expected both historical host labels for target %s, got %+v", first.ID, rows)
		}
	}
	check()
	s.call("DELETE", "hosts/"+first.ID, nil, "", 200)
	original.Name = renamed.Name
	other := save(original)
	if first.ID == other.ID {
		t.Fatal("reused old host ID")
	}
	must(t, s.record(admin, "command", other, "pwd", "success", 0))
	counts := func() (int, int, int32) {
		var events, queued int
		must(t, s.db.QueryRow("SELECT (SELECT count(*) FROM events), (SELECT count(*) FROM audit_pending)").Scan(&events, &queued))
		return events, queued, calls.Load()
	}
	n, queued, logins := counts()
	check()
	check()
	if n2, q2, l2 := counts(); n2 != n || q2 != queued || l2 != logins {
		t.Fatal("reading history wrote a new event or opened an SSH session")
	}
}

func TestAuditInitiatorUsesRecordedOwner(t *testing.T) {
	s := testServer(t)
	s.setup()
	h := Host{ID: "cloud", Name: "CloudShell"}
	s.cloud = &h
	g := s.grant(h.ID, false)
	var task Event
	must(t, json.Unmarshal(s.call("POST", "tasks", TaskSpec{Target: h.ID, Command: "pwd"}, g.Token, 200), &task))
	admin := Actor{ID: "admin", Name: "test", Source: "Web", Admin: true} // Same display name as the token.
	must(t, s.record(admin, "task", h, "manual", "success", 0))
	must(t, s.record(admin, "command", h, "interactive", "success", 0))
	var rows []Event
	// The extra audit controls must not affect the task endpoint or expand the caller's scope.
	for _, tc := range []struct {
		token string
		want  int
	}{{g.Token, 1}, {"", 2}} {
		must(t, json.Unmarshal(s.call("GET", "tasks?kind=commands&initiator=system", nil, tc.token, 200), &rows))
		if len(rows) != tc.want || rows[len(rows)-1].ID != task.ID {
			t.Fatalf("task scope changed: %+v", rows)
		}
	}
	s.call("POST", fmt.Sprintf("tasks/%d/reject", task.ID), object{}, "", 200)
	s.call("DELETE", "tokens/"+g.ID, nil, "", 200)
	must(t, s.record(workspaceSystem(), "workspace", h, "cleanup", "success", 0))
	must(t, s.record(Actor{Name: "unknown"}, "terminal", h, "legacy", "success", 0))
	for _, tc := range []struct {
		query string
		count int
		owner string
	}{
		{"", 6, ""},
		{"&initiator=", 6, ""},
		{"&initiator=ai", 1, g.ID},
		{"&initiator=human", 3, "admin"},
		{"&initiator=human&kind=commands", 2, "admin"},
		{"&initiator=human&kind=command", 1, "admin"},
		{"&initiator=system", 1, "system"},
		{"&kind=commands", 3, ""},
		{"&kind=task&initiator=ai&state=success", 0, ""},
	} {
		filter := "?target=cloud" + tc.query
		must(t, json.Unmarshal(s.call("GET", "events"+filter, nil, "", 200), &rows))
		if len(rows) != tc.count {
			t.Fatalf("%s returned %d events, want %d", tc.query, len(rows), tc.count)
		}
		var ids []int64
		for _, v := range rows {
			if tc.owner != "" && v.Owner != tc.owner {
				t.Fatalf("%s returned wrong owner %q", tc.query, v.Owner)
			}
			ids = append(ids, v.ID)
		}
		if got := historyExportIDs(s, filter); !slices.Equal(got, ids) {
			t.Fatalf("%s exported %v, want %v", tc.query, got, ids)
		}
	}
	for _, ep := range []string{"events", "export"} {
		s.call("GET", ep+"?initiator=other", nil, "", 400)
		s.call("GET", ep+"?initiator=ai&initiator=human", nil, "", 400)
	}
}

func TestHostHistoryFilteredPagesMatchExport(t *testing.T) {
	s := testServer(t)
	s.setup()
	h := Host{ID: "old-host", Name: "同名主机"}
	other := Host{ID: "new-host", Name: h.Name}
	tx, err := s.db.Begin()
	must(t, err)
	defer tx.Rollback()
	var want []int64
	for i := range 117 {
		token := Actor{ID: "historical-token", Source: []string{"CLI", "MCP", "API"}[i%3]}
		add := func(actor Actor, host Host, kind, detail, state string) int64 {
			id, e := insertEvent(tx, actor, kind, host, detail, state, 0)
			must(t, e)
			return id
		}
		want = append(want, add(token, h, "task", "发布", "success"))
		add(token, h, "ssh", "发布", "success")
		add(token, other, "task", "发布", "success")
		add(token, h, "task", "发布", "failed")
		add(token, h, "task", "other", "success")
		add(Actor{ID: "admin"}, h, "command", "发布", "success")
	}
	must(t, tx.Commit())
	slices.Reverse(want)
	const filter = "?kind=commands&initiator=ai&target=old-host&state=success&q=发布"
	var ids []int64
	for _, n := range []int{50, 50, 17} {
		uri := "events" + filter
		if len(ids) != 0 {
			uri += fmt.Sprintf("&before=%d", ids[len(ids)-1])
		}
		var rows []Event
		must(t, json.Unmarshal(s.call("GET", uri, nil, "", 200), &rows))
		if len(rows) != n {
			t.Fatalf("page %d: got %d events, want %d", len(ids)/50, len(rows), n)
		}
		for _, v := range rows {
			ids = append(ids, v.ID)
		}
	}
	if !slices.Equal(ids, want) {
		t.Fatal("page order or filters changed")
	}
	if !slices.Equal(historyExportIDs(s, filter), want) {
		t.Fatal("JSON Lines export differs from all matching pages")
	}
}

func TestHostHistoryReadsPreIndexEvents(t *testing.T) {
	s := testServer(t)
	_, err := s.db.Exec("DROP INDEX IF EXISTS by_target")
	must(t, err)
	actor := Actor{ID: "old-token", Source: "MCP"}
	id, err := s.event(actor, "task", Host{ID: "removed", Name: "旧名称"}, "date", "success", 0)
	must(t, err)
	must(t, s.db.Close())
	for range 2 {
		reopened := testAdminServer(t, s.dir, nil)
		filter := eventFilter{kind: "commands", target: "removed", initiator: "ai"}
		rows, err := reopened.listEvents(t.Context(), Actor{Admin: true}, filter, 0)
		must(t, err)
		if len(rows) != 1 || rows[0].ID != id || rows[0].Label != "旧名称" || rows[0].Detail != "date" {
			t.Fatalf("lost historical event after upgrade: %+v", rows)
		}
		var n int
		must(t, reopened.db.QueryRow("SELECT count(*) FROM events").Scan(&n))
		if n != 1 {
			t.Fatalf("upgrade changed event count to %d", n)
		}
		must(t, reopened.db.Close())
	}
}

func TestTokenHistoryAfterScopeShrinks(t *testing.T) {
	s := testServer(t)
	ctx := t.Context()
	grant := Actor{ID: "demo", Name: "demo", Source: "MCP", Hosts: []string{"quiet"}}
	other := Actor{ID: "other", Name: "demo", Source: "MCP", Hosts: []string{"quiet"}}
	tx, err := s.db.Begin()
	must(t, err)
	defer tx.Rollback()
	var want []int64
	for i := range 750 {
		h := Host{ID: "removed"}
		if i%10 == 0 {
			h.ID = "quiet"
		}
		id, err := insertEvent(tx, grant, "task", h, "uptime", "success", 0)
		must(t, err)
		if h.ID == "quiet" {
			want = append(want, id)
		}
	}
	_, err = insertEvent(tx, other, "task", Host{ID: "quiet"}, "uptime", "success", 0)
	must(t, err)
	must(t, tx.Commit())
	slices.Reverse(want)
	for _, tc := range []struct {
		actor  Actor
		filter eventFilter
		byHost bool
		count  int
	}{
		{grant, eventFilter{}, true, 75},
		{grant, eventFilter{target: "quiet"}, true, 75},
		{grant, eventFilter{target: "removed"}, false, 0},
		{other, eventFilter{}, false, 1},
	} {
		query, _ := tc.filter.query(ctx, s.db.history, tc.actor, 0, fields)
		if strings.Contains(query, "INDEXED BY by_target") != tc.byHost {
			t.Errorf("unexpected plan for %s and target %q", tc.actor.ID, tc.filter.target)
		}
		var ids []int64
		var cursor int64
		for {
			page, err := s.listEvents(ctx, tc.actor, tc.filter, cursor)
			must(t, err)
			for _, row := range page {
				if row.Owner != tc.actor.ID || row.Target != "quiet" || cursor != 0 && row.ID >= cursor {
					t.Fatal("owner, scope or order changed")
				}
				cursor = row.ID
				ids = append(ids, row.ID)
			}
			if len(page) < 50 {
				break
			}
		}
		if len(ids) != tc.count || tc.byHost && !slices.Equal(ids, want) {
			t.Fatalf("unexpected page contents for %s and target %q", tc.actor.ID, tc.filter.target)
		}
	}
}

func TestHostHistoryPlanPreservesRowsAsHostGrows(t *testing.T) {
	s := testServer(t)
	ctx := t.Context()
	u := Actor{ID: "admin", Admin: true, Source: "Web"}
	h := Host{ID: "growing-host", Name: "主机"}
	filter := eventFilter{kind: "task", target: h.ID, state: "success"}
	tx, err := s.db.Begin()
	must(t, err)
	defer tx.Rollback()
	var ids []int64
	for i := range 4096 {
		kind := "ssh"
		if i%32 == 0 {
			kind = "task"
		}
		id, err := insertEvent(tx, u, kind, h, "demo", "success", 0)
		must(t, err)
		if kind == "task" {
			ids = append(ids, id)
		}
	}
	must(t, tx.Commit())
	slices.Reverse(ids)
	for _, small := range []bool{true, false} {
		if !small {
			must(t, s.record(u, "ssh", h, "demo", "success", 0))
		}
		if filter.preferTarget(ctx, s.db.history, u) != small {
			t.Fatalf("unexpected target plan, small=%v", small)
		}
		rows, err := s.listEvents(ctx, u, filter, ids[49])
		must(t, err)
		var got []int64
		for _, row := range rows {
			got = append(got, row.ID)
		}
		if !slices.Equal(got, ids[50:100]) {
			t.Fatalf("wrong second page, small=%v, got %v", small, got)
		}
	}
}
