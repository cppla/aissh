package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMCPOutputWithLegacyServer(t *testing.T) {
	// An older server accepts but ignores the offset. This must not
	// repeat the first page or expose an oversized result to the model.
	full := strings.Repeat("中🙂<&\n", 5011)
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/tasks/8" {
			t.Error("unexpected request")
		}
		_ = reply(w, Event{ID: 8, Kind: "task", State: "success", Target: "cloud", Detail: strings.Repeat("x", 16000), Output: full})
	})
	tail, err := p.mcpOutput(t.Context(), outputQuery{ID: 8, Tail: 10})
	must(t, err)
	earlier, err := p.mcpOutput(t.Context(), outputQuery{ID: 8, Tail: 10, Before: tail.Offset})
	must(t, err)
	if tail.Output != strings.Repeat("中🙂<&\n", 10) || earlier.Output != tail.Output || earlier.Offset+len(earlier.Output) != tail.Offset {
		t.Fatal("legacy server did not support reverse reading")
	}
	var result strings.Builder
	for {
		page, err := p.mcpOutput(t.Context(), outputQuery{ID: 8, Offset: result.Len()})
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
		t.Fatal("legacy server result changed")
	}
}

func TestMCPRejectInconsistentOutputPages(t *testing.T) {
	for _, v := range []taskPage{
		{Offset: 1, OutputBytes: 6, NextOffset: 4},
		{OutputBytes: 2},
		{OutputBytes: 6, NextOffset: 1},
		{OutputBytes: 6},
		{OutputBytes: 3, NextOffset: 3},
	} {
		v.Event = Event{ID: 8, Kind: "task", Target: "cloud", State: "success", Output: "abc"}
		p := cliServer(t, func(w http.ResponseWriter, _ *http.Request) { _ = reply(w, v) })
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
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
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
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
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

func TestMCPOutputBoundsEscapedPages(t *testing.T) {
	// Other server versions can page by unescaped UTF-8 length. Continue
	// with a byte cursor into the original text even when re-paging it.
	full := strings.Repeat("编译 <main> & output\n", 1100)
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		start, err := strconv.Atoi(r.URL.Query().Get("offset"))
		if err != nil || start < 0 || start >= len(full) || !utf8.RuneStart(full[start]) {
			t.Error("unexpected offset")
			http.Error(w, "offset", 400)
			return
		}
		end := min(len(full), start+outputBudget)
		for end < len(full) && !utf8.RuneStart(full[end]) {
			end--
		}
		v := taskPage{Event: Event{ID: 8, Kind: "task", Target: "cloud", State: "success", Output: full[start:end]}, Offset: start, OutputBytes: len(full)}
		if end < len(full) {
			v.NextOffset = end
		}
		_ = reply(w, v)
	})
	var got strings.Builder
	for {
		page, err := p.mcpOutput(t.Context(), outputQuery{ID: 8, Offset: got.Len()})
		must(t, err)
		if len(jsonBytes(page.Output))-2 > outputBudget || len(page.Output) == 0 || page.Offset != got.Len() {
			t.Fatalf("bad page at %d, encoded bytes %d", page.Offset, len(jsonBytes(page.Output))-2)
		}
		got.WriteString(page.Output)
		if page.NextOffset == 0 {
			break
		}
		if page.NextOffset != got.Len() {
			t.Fatal("incorrect next_offset")
		}
	}
	if got.String() != full {
		t.Fatal("lost or repeated output")
	}
}

func TestMCPTailBoundsEscapedPages(t *testing.T) {
	const start = 1200
	output := strings.Repeat("记录<>\n", 1200)
	end := start + len(output)
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		_ = reply(w, taskPage{Event: Event{ID: 9, Kind: "task", Target: "cloud", State: "success", Output: output},
			Offset: start, OutputBytes: end + 100, MiddleOmitted: true})
	})
	v, err := p.mcpOutput(t.Context(), outputQuery{ID: 9, Tail: 1200, Before: end})
	must(t, err)
	if v.Output == "" || len(jsonBytes(v.Output))-2 > outputBudget || !strings.HasSuffix(output, v.Output) ||
		v.Offset+len(v.Output) != end || v.OutputBytes != end+100 || !v.MiddleOmitted {
		t.Fatal("resizing a saved tail lost content or cursor metadata")
	}
}
