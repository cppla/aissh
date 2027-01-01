package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAgentHostSearchBeforePaging(t *testing.T) {
	var hosts []Host
	for i := range 180 {
		group := "Dev"
		if i%2 == 0 {
			group = "Prod"
		}
		hosts = append(hosts, Host{ID: fmt.Sprintf("host-%03d", i), Name: fmt.Sprintf("新加坡-Web-%03d", i),
			User: "Deployer", Group: group, Address: fmt.Sprintf("node-%03d.example", i), Fingerprint: "SHA256:" + strings.Repeat("x", 43)})
	}
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/hosts" {
			t.Error("inventory search must not dispatch commands")
		}
		_ = reply(w, hosts)
	})
	in := hostQuery{Group: " prod ", Query: "新加坡-wEb"}
	n, pages := 0, 0
	for {
		result, err := p.mcpHosts(t.Context(), in)
		must(t, err)
		pages++
		if len(result.Hosts) == 0 || len(jsonBytes(result)) > 17<<10 {
			t.Fatal("empty or oversized page")
		}
		for _, h := range result.Hosts {
			if n*2 >= len(hosts) || h.ID != hosts[2*n].ID {
				t.Fatal("unstable filtering or offset")
			}
			n++
		}
		if result.NextOffset == 0 {
			break
		}
		if result.NextOffset != n {
			t.Fatal("offset was applied before filtering")
		}
		in.Offset = result.NextOffset
	}
	if n != 90 || pages < 2 {
		t.Fatalf("got %d matches in %d pages", n, pages)
	}
	for q, count := range map[string]int{"node-127.EXAMPLE": 1, "HOST-012": 1, "deployer": 180, "prod": 90, "missing": 0} {
		list, err := p.findHosts(t.Context(), hostQuery{Query: q})
		must(t, err)
		if list == nil || len(list) != count {
			t.Errorf("search %q returned %d hosts, want %d", q, len(list), count)
		}
	}
	if _, err := p.resolveTarget(t.Context(), "新加坡-Web"); err == nil {
		t.Fatal("partial search must not be used as an exact target")
	}
}

func TestAgentSharedTagSearch(t *testing.T) {
	hosts := []Host{
		{ID: "a", Name: "db", Group: "West", Memo: &hostMemo{Note: "primary", Tags: []string{"生产", "Postgres"}}},
		{ID: "b", Name: "copy#生产", Group: "West"},
		{ID: "c", Name: "staging", Group: "#生产", Memo: &hostMemo{Note: "#生产", Tags: []string{"Test"}}},
		{ID: "d", Name: "api", Group: "East", Memo: &hostMemo{Tags: []string{"生产"}}},
	}
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = reply(w, hosts)
	})
	for _, q := range []hostQuery{{Query: "#生产", Group: "west"}, {Query: " #pOsT "}} {
		hits, err := p.findHosts(t.Context(), q)
		must(t, err)
		if len(hits) != 1 || hits[0].ID != "a" || hits[0].Memo == nil || hits[0].Memo.Note != "primary" {
			t.Errorf("missing shared memo or incorrect tag and group filter for %+v", q)
		}
	}
	// Only shared tags count, even when a name, group or note contains the same literal text.
	page, err := p.mcpHosts(t.Context(), hostQuery{Query: "#生产", Offset: 1})
	must(t, err)
	if len(page.Hosts) != 1 || page.Hosts[0].ID != "d" || page.NextOffset != 0 {
		t.Error("MCP must filter tags before applying the offset")
	}
	if _, err := p.resolveTarget(t.Context(), "#生产"); err == nil {
		t.Error("a tag must not resolve to an execution target")
	}
}

func TestSearchDisplayedSSHAddress(t *testing.T) {
	hosts := []Host{
		{ID: "api", Name: "应用", Address: "app.example", User: "deploy", Port: 2222},
		{ID: "ops", Name: "运维", Address: "app.example", User: "root", Port: 22},
		{ID: "dns", Name: "解析", Address: "2001:db8::10", User: "deploy", Port: 2022},
	}
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = reply(w, hosts)
	})
	for q, id := range map[string]string{
		"Deploy@APP.Example:2222": "api",
		"root@app.example":        "ops",
		"[2001:db8::10]:2022":     "dns",
		"deploy@[2001:db8::10]":   "dns",
	} {
		hits, err := p.findHosts(t.Context(), hostQuery{Query: q})
		must(t, err)
		if len(hits) != 1 || hits[0].ID != id {
			t.Errorf("search %q should match only %s", q, id)
		}
	}
	hits, err := p.findHosts(t.Context(), hostQuery{Query: "22"})
	must(t, err)
	if len(hits) != 0 {
		t.Error("a plain numeric search should not include ports")
	}
	if _, err := p.resolveTarget(t.Context(), "root@app.example:22"); err == nil {
		t.Error("an address is not a target ID or name")
	}
}

func TestAgentTaskSearchBeforePaging(t *testing.T) {
	s, _ := workspaceServer(t)
	a, b := s.space("新加坡", 0), s.space("测试", 0)
	var g grant
	must(t, json.Unmarshal(s.call("POST", "tokens", object{"name": "Codex", "days": 1, "hosts": []string{a.ID, b.ID}}, "", 200), &g))
	u, err := s.tokenActor(t.Context(), "id", g.ID)
	must(t, err)
	u.Source = "MCP"
	other := s.grant(a.ID, false)
	peer, err := s.tokenActor(t.Context(), "id", other.ID)
	must(t, err)
	tx, err := s.db.Begin()
	must(t, err)
	defer tx.Rollback()
	const detail = "printf 'build + 7 & #5'"
	id, err := insertEvent(tx, u, "task", a, detail, "failed", 0)
	must(t, err)
	for i := range 199 {
		h, state := a, "success"
		if i%2 == 0 {
			h, state = b, "failed"
		}
		_, err = insertEvent(tx, u, "task", h, detail, state, 0)
		must(t, err)
	}
	_, err = insertEvent(tx, peer, "task", a, detail, "failed", 0)
	must(t, err)
	must(t, tx.Commit())
	var calls atomic.Int32
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" {
			t.Error("unexpected mutation")
		}
		s.handler.ServeHTTP(w, r)
	})
	p := testMCPProfile(api, g.Token)
	in := taskQuery{State: "failed", Target: a.ID, Query: "build + 7 & #5"}
	page, err := p.mcpTasks(t.Context(), in)
	must(t, err)
	if calls.Load() != 1 || len(page.Tasks) != 1 || page.Tasks[0].ID != id || page.NextBefore != 0 {
		t.Fatal("the only match must be returned in one call")
	}
	in.Query = fmt.Sprintf("#%d", id)
	in.State = "失败"
	list, err := p.tasks(t.Context(), in)
	must(t, err)
	if len(list) != 1 || list[0].ID != id {
		t.Fatal("exact ID filter failed")
	}
	in.Before = id
	list, err = p.tasks(t.Context(), in)
	must(t, err)
	if list == nil || len(list) != 0 {
		t.Fatal("before must exclude the specified ID")
	}
	cli := cliServer(t, api)
	cli.Token = g.Token
	list, err = cli.tasks(t.Context(), taskQuery{Target: a.Name, State: "FAILED"})
	must(t, err)
	if len(list) != 1 || list[0].ID != id {
		t.Fatal("CLI failed to resolve workspace name")
	}
	var count int
	in = taskQuery{Target: b.ID, State: "failed"}
	for {
		page, err = p.mcpTasks(t.Context(), in)
		must(t, err)
		for _, v := range page.Tasks {
			if v.Target != b.ID || v.State != "failed" || in.Before != 0 && v.ID >= in.Before {
				t.Fatal("page lost filters or order")
			}
			count++
		}
		if page.NextBefore == 0 {
			break
		}
		if page.NextBefore != page.Tasks[len(page.Tasks)-1].ID {
			t.Fatal("incorrect cursor")
		}
		in.Before = page.NextBefore
	}
	if count != 100 {
		t.Fatalf("missing results: %d", count)
	}
}

func TestAgentFilterValidation(t *testing.T) {
	var calls atomic.Int32
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = reply(w, []Event{{ID: 1, Kind: "task", Target: "other", State: "success"}})
	})
	cliServer(t, api)
	for _, args := range [][]string{{"tasks", "-state", "error"}, {"hosts", "-group", "  "}, {"tasks", "-q", strings.Repeat("大", 257)}, {"hosts", "-q", string([]byte{0xff})}, {"doctor", "extra"}, {"version", "extra"}} {
		if err := command(args); err == nil {
			t.Errorf("expected rejection for %s", args[0])
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid search performed an HTTP request")
	}
	p := testMCPProfile(api, "ais_test")
	for _, in := range []taskQuery{{State: "pending"}, {Target: "cloud"}} {
		if _, err := p.mcpTasks(t.Context(), in); err == nil {
			t.Fatal("ignored filter was reported as a correct result")
		}
	}
}

// Early servers interpreted "#123" as literal text in a command. They can
// still return a single authorized task by ID.
func TestExactTaskSearch(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tasks":
			_ = reply(w, []Event{{ID: 56, Kind: "task", Target: "cloud", State: "success", Detail: "echo '#42'"}})
		case "/api/tasks/42":
			_ = reply(w, Event{ID: 42, Kind: "task", Target: "cloud", State: "success", Output: "not part of a list"})
		default:
			writeError(w, fail(404, "找不到任务"))
		}
	})
	p := testMCPProfile(api, "ais_test")
	result, err := p.mcpTasks(t.Context(), taskQuery{Query: "#42"})
	must(t, err)
	if len(result.Tasks) != 1 || result.Tasks[0].ID != 42 || result.Tasks[0].Output != "" {
		t.Fatal("exact lookup included the wrong task or its output")
	}
	for _, in := range []taskQuery{
		{Query: "#43"}, {Query: "#42", Before: 42}, {Query: "#42", Target: "other"}, {Query: "#42", State: "failed"},
	} {
		result, err := p.mcpTasks(t.Context(), in)
		must(t, err)
		if result.Tasks == nil || len(result.Tasks) != 0 || result.NextBefore != 0 {
			t.Fatal("exact task did not satisfy the other filters")
		}
	}
}

func TestHistorySearchWithinFields(t *testing.T) {
	s := testServer(t)
	s.setup()
	h := Host{ID: "cloud", Name: "München-Web İZMİR Kilo"}
	s.cloud = &h
	g := s.grant(h.ID, false)
	actor := Actor{ID: g.ID, Name: "root", Source: "MCP"}
	first, err := s.event(actor, "task", h, "id", "success", 0)
	must(t, err)
	second, err := s.event(actor, "task", h, "id root 100%_done Straße ẞ İST K 测试", "success", 0)
	must(t, err)
	p := testMCPProfile(s.handler, g.Token)
	both := []int64{second, first}
	for _, tc := range []struct {
		q    string
		want []int64
	}{
		{"id root", []int64{second}},
		{"ROOT München", nil},
		{"MCP cloud", nil},
		{"web izmir kilo", both},
		{"kilo mcp", nil},
		{"mcp", both},
		{"web", both},
		{"测试", []int64{second}},
		{"straße ß ist k", []int64{second}},
		{"ist k", []int64{second}},
		{"id\x00root", nil},
		{"MÜNCHEN-WEB", both},
		{"100%_", []int64{second}},
		{"100%done", nil},
		{fmt.Sprintf("#%d", first), []int64{first}},
	} {
		t.Run(tc.q, func(t *testing.T) {
			filter := "?kind=task&target=cloud&q=" + url.QueryEscape(tc.q)
			var events []Event
			must(t, json.Unmarshal(s.call("GET", "events"+filter, nil, "", 200), &events))
			page, e := p.mcpTasks(t.Context(), taskQuery{Query: tc.q, Target: h.ID})
			must(t, e)
			for source, rows := range map[string][]Event{"audit": events, "tasks": page.Tasks} {
				var ids []int64
				for _, v := range rows {
					ids = append(ids, v.ID)
				}
				if !slices.Equal(ids, tc.want) {
					t.Errorf("%s got %v, want %v", source, ids, tc.want)
				}
			}
			if ids := historyExportIDs(s, filter); !slices.Equal(ids, tc.want) {
				t.Errorf("export got %v, want %v", ids, tc.want)
			}
		})
	}
}

func TestCLIRetainedTaskHistory(t *testing.T) {
	s := testServer(t)
	s.setup()
	h := Host{ID: "oldTargetA", Name: "former"}
	_, err := s.db.Exec("INSERT INTO hosts(id,name,public,secret) VALUES(?,?,?,?)", h.ID, h.Name, jsonBytes(h), s.seal("host:"+h.ID, jsonBytes(credential{})))
	must(t, err)
	g := s.grant(h.ID, false)
	id, err := s.event(Actor{ID: g.ID}, "task", h, "hostname", "failed", 0)
	must(t, err)
	p := cliServer(t, s.handler.ServeHTTP)
	p.Token = g.Token
	// Earlier clients removed the host but retained access to task history.
	s.call("DELETE", "hosts/"+h.ID, nil, "", 200)
	for _, q := range []string{"hostname", fmt.Sprintf("#%d", id)} {
		rows, err := p.tasks(t.Context(), taskQuery{Target: h.ID, Query: q, State: "失败"})
		must(t, err)
		if len(rows) != 1 || rows[0].ID != id {
			t.Fatal("missing retained task")
		}
	}
	if _, err := p.resolveTarget(t.Context(), h.ID); err == nil {
		t.Fatal("a removed host is not an execution target")
	}
}
