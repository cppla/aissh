package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMCPOutputPages(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	g := s.grant("cloud", false)
	full := strings.Repeat("中🙂<&\n", 5011)
	id, err := s.event(Actor{ID: g.ID}, "task", *s.cloud, strings.Repeat("x", 16000), "running", 0)
	must(t, err)
	must(t, s.finish(id, "success", "", nil, []byte(full)))
	p := testMCPBridge(s.handler, g.Token)
	tail, err := p.mcpOutput(t.Context(), outputQuery{ID: id, Tail: 10})
	must(t, err)
	earlier, err := p.mcpOutput(t.Context(), outputQuery{ID: id, Tail: 10, Before: tail.Offset})
	must(t, err)
	if tail.Output != strings.Repeat("中🙂<&\n", 10) || earlier.Output != tail.Output || earlier.Offset+len(earlier.Output) != tail.Offset {
		t.Fatal("reverse pagination lost a line")
	}
	var result strings.Builder
	for {
		page, err := p.mcpOutput(t.Context(), outputQuery{ID: id, Offset: result.Len()})
		must(t, err)
		if page.Offset != result.Len() || page.OutputBytes != len(full) || len(jsonBytes(page)) > 16<<10 || !strings.HasSuffix(page.Detail, "[命令摘要已截断]") {
			t.Fatalf("unexpected page at %d", result.Len())
		}
		result.WriteString(page.Output)
		if page.NextOffset == 0 {
			break
		}
		if page.NextOffset != result.Len() || page.Output == "" {
			t.Fatal("page did not advance")
		}
	}
	if result.String() != full {
		t.Fatal("forward pagination changed the saved output")
	}
}

func TestMCPRejectInconsistentOutputPages(t *testing.T) {
	for _, v := range []taskPage{
		{},
		{Offset: 1, OutputBytes: 6, NextOffset: 4},
		{OutputBytes: 2},
		{OutputBytes: 6, NextOffset: 1},
		{OutputBytes: 6},
		{OutputBytes: 3, NextOffset: 3},
	} {
		v.Event = Event{ID: 8, Kind: "task", Target: "cloud", State: "success", Output: "abc"}
		p := stubMCPHandler(func(w http.ResponseWriter, _ *http.Request) { _ = reply(w, v) })
		if _, err := p.mcpOutput(t.Context(), outputQuery{ID: 8}); err == nil {
			t.Errorf("accepted inconsistent cursor: %+v", v)
		}
	}
}

func TestMCPInventoryAndTaskPagination(t *testing.T) {
	hosts := make([]Host, 200)
	tasks := make([]Event, 107)
	for i := range hosts {
		hosts[i] = Host{ID: fmt.Sprintf("h%d", i), Name: fmt.Sprintf("machine-%d", i), Address: "127.0.0.1", Group: strings.Repeat("生产", 23), Port: 22}
	}
	for i := range tasks {
		tasks[i] = Event{ID: int64(len(tasks) - i), Kind: "task", State: "success", Target: hosts[i].ID, Detail: strings.Repeat("工作🙂", 1199), Source: "MCP"}
	}
	p := stubMCPHandler(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected write")
		}
		switch r.URL.Path {
		case "/api/hosts":
			_ = reply(w, hosts)
		case "/api/tasks":
			start := 0
			if q := r.URL.Query().Get("before"); q != "" {
				n, err := strconv.Atoi(q)
				if err != nil || n < 1 || n > len(tasks) {
					t.Error("invalid cursor")
					return
				}
				start = len(tasks) - n + 1
			}
			_ = reply(w, tasks[start:min(len(tasks), start+50)])
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	var n int
	for {
		page, err := p.mcpHosts(t.Context(), hostQuery{Offset: n})
		must(t, err)
		if len(page.Hosts) == 0 || len(jsonBytes(page)) > 17<<10 {
			t.Fatal("unexpected host page size")
		}
		for _, h := range page.Hosts {
			if n >= len(hosts) || h.ID != hosts[n].ID {
				t.Fatal("wrong host order")
			}
			n++
		}
		if page.NextOffset == 0 {
			break
		}
		if page.NextOffset != n {
			t.Fatal("invalid host offset")
		}
	}
	if n != len(hosts) {
		t.Fatal("missing hosts")
	}
	n = 0
	var before int64
	for {
		page, err := p.mcpTasks(t.Context(), taskQuery{Before: before})
		must(t, err)
		if len(page.Tasks) == 0 || len(jsonBytes(page)) > 17<<10 {
			t.Fatal("unexpected task page size")
		}
		for _, v := range page.Tasks {
			if n >= len(tasks) || v.ID != tasks[n].ID || !utf8.ValidString(v.Detail) || !strings.HasSuffix(v.Detail, "[命令摘要已截断]") {
				t.Fatal("incorrect task order or preview")
			}
			n++
		}
		if page.NextBefore == 0 {
			break
		}
		before = page.NextBefore
		if before != tasks[n-1].ID {
			t.Fatal("incorrect task cursor")
		}
	}
	if n != len(tasks) {
		t.Fatal("missing tasks")
	}
}

func TestMCPStopOnInvalidLists(t *testing.T) {
	p := stubMCPHandler(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/hosts" {
			_ = reply(w, []Host{{ID: "1", Name: "a"}, {ID: "1", Name: "b"}})
			return
		}
		v := Event{ID: 4, Kind: "task", Target: "cloud", State: "pending"}
		_ = reply(w, []Event{v, v})
	})
	if _, err := p.tasks(t.Context(), taskQuery{}); err == nil {
		t.Fatal("duplicate task")
	}
	if _, err := p.tasks(t.Context(), taskQuery{Before: 3}); err == nil {
		t.Fatal("cursor moved backwards")
	}
	if _, err := p.hosts(t.Context()); err == nil {
		t.Fatal("duplicate target")
	}
}

func TestMCPOutputBudgetAndEmptyPages(t *testing.T) {
	for _, output := range []string{"", strings.Repeat("<", outputBudget/3), strings.Repeat("a", outputBudget+1)} {
		p := stubMCPHandler(func(w http.ResponseWriter, _ *http.Request) {
			_ = reply(w, taskPage{Event: Event{ID: 9, Kind: "task", Target: "cloud", State: "success", Output: output}, OutputBytes: len(output)})
		})
		for _, tail := range []int{0, 10} {
			page, err := p.mcpOutput(t.Context(), outputQuery{ID: 9, Tail: tail})
			if (err != nil) != (output != "") || page.Output != "" {
				t.Fatalf("unexpected result for %d bytes with tail=%d", len(output), tail)
			}
		}
	}
}
