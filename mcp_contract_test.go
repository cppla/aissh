package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPContract(t *testing.T) {
	s, _ := workspaceServer(t)
	space := s.space("Codex", 60)
	cloud, logins := sshFixture(t)
	cloud.ID = "cloud"
	s.cloud = &cloud
	var g grant
	must(t, json.Unmarshal(s.call("POST", "tokens", object{
		"name": "MCP test", "days": 1, "hosts": []string{cloud.ID, space.ID},
	}, "", 200), &g))
	// Interrupt the API reply after the write succeeds, keeping the outer
	// MCP transport intact so the client can read the recovery instructions.
	var loseNext atomic.Bool
	wrappedAPI := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && loseNext.Swap(false) {
			rec := httptest.NewRecorder()
			s.handler.ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Errorf("expected successful %s before dropping reply, got HTTP %d", r.URL.Path, rec.Code)
			}
			fmt.Fprint(w, `{"id":`)
			return
		}
		s.handler.ServeHTTP(w, r)
	})
	handler := s.mcpHandler(wrappedAPI)
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if s.authorizeMCP(w, r, "http://"+r.Host) {
			handler.ServeHTTP(mcpResponseWriter{w}, r)
		}
	})
	api := httptest.NewServer(mux)
	defer api.Close()
	transport := remoteMCPTransport(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+g.Token)
		return api.Client().Transport.RoundTrip(r)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "contract-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: api.URL + "/mcp", HTTPClient: &http.Client{Transport: transport},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	must(t, err)
	defer func() { must(t, session.Close()) }()

	if info := session.InitializeResult().ServerInfo; info == nil || info.Version != appVersion || info.Name != "aissh" {
		t.Fatal("MCP server identity must match the CLI")
	}
	tools, err := session.ListTools(ctx, nil)
	must(t, err)
	checkMCPToolSchemas(t, tools.Tools)

	// A nil output means the caller expects a readable tool error.
	call := func(name string, args object, out any) string {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		must(t, err)
		if len(res.Content) == 0 {
			t.Fatalf("%s missing text result", name)
		}
		text, ok := res.Content[0].(*mcp.TextContent)
		if !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatalf("%s missing readable text", name)
		}
		if out == nil {
			if !res.IsError {
				t.Fatalf("%s expected tool error", name)
			}
			return text.Text
		}
		if res.IsError || res.StructuredContent == nil {
			t.Fatalf("%s: %s", name, text.Text)
		}
		must(t, json.Unmarshal(jsonBytes(res.StructuredContent), out))
		return text.Text
	}

	var hosts struct{ Hosts []Host }
	call("list_hosts", object{}, &hosts)
	if len(hosts.Hosts) != 2 || hosts.Hosts[0].ID != cloud.ID || hosts.Hosts[1].ID != space.ID ||
		hosts.Hosts[1].Workspace == nil || hosts.Hosts[1].Workspace.Expires != space.Workspace.Expires ||
		hosts.Hosts[1].Workspace.State != "running" {
		t.Fatalf("missing workspace metadata: %+v", hosts.Hosts)
	}
	call("list_hosts", object{"offset": 1}, &hosts)
	if len(hosts.Hosts) != 1 || hosts.Hosts[0].ID != space.ID {
		t.Fatal("incorrect host offset")
	}
	call("list_hosts", object{"offset": -1}, nil)
	call("list_hosts", object{"query": "coDeX"}, &hosts)
	if len(hosts.Hosts) != 1 || hosts.Hosts[0].ID != space.ID {
		t.Fatal("search did not find just the requested workspace")
	}
	var list struct{ Tasks []Event }
	call("list_tasks", object{}, &list)
	if list.Tasks == nil || len(list.Tasks) != 0 {
		t.Fatalf("expected an empty task array, got %+v", list)
	}
	call("run_command", object{"target": space.ID}, nil)
	call("get_task", object{"id": 0}, nil)
	args := object{"target": space.ID, "command": "pwd", "timeout": 37, "request_id": "repeat"}
	var pending, retry, canceled Event
	call("run_command", args, &pending)
	call("run_command", args, &retry)
	if pending.ID <= 0 || pending.ID != retry.ID || pending.State != "pending" ||
		pending.Source != "MCP" || pending.Target != space.ID || pending.Timeout != 37 {
		t.Fatalf("expected one pending task: %+v, %+v", pending, retry)
	}
	link := api.URL + "/#tasks/" + strconv.FormatInt(pending.ID, 10)
	var review Event
	call("get_task", object{"id": pending.ID}, &review)
	call("list_tasks", object{}, &list)
	if pending.ReviewURL != link || retry.ReviewURL != link || review.ReviewURL != link || len(list.Tasks) != 1 || list.Tasks[0].ReviewURL != link {
		t.Fatal("missing direct approval URL")
	}
	call("list_tasks", object{"target": space.ID, "state": "pending", "query": "pwd"}, &list)
	if len(list.Tasks) != 1 || list.Tasks[0].ID != pending.ID || list.Tasks[0].ReviewURL != link {
		t.Fatal("filtered results lost the task or approval link")
	}
	call("list_tasks", object{"state": "failed"}, &list)
	if list.Tasks == nil || len(list.Tasks) != 0 {
		t.Fatal("nonmatching task filter must return an empty list")
	}
	call("list_tasks", object{"state": "unknown"}, nil)
	args["command"] = "date"
	var conflict struct{ Error string }
	must(t, json.Unmarshal(s.call("POST", "tasks", args, g.Token, 409), &conflict))
	if msg := call("run_command", args, nil); conflict.Error == "" || !strings.Contains(msg, conflict.Error) {
		t.Fatalf("missing API conflict detail: %s", msg)
	}
	loseNext.Store(true)
	msg := call("cancel_task", object{"id": pending.ID}, nil)
	if !strings.Contains(msg, fmt.Sprintf(`get_task({"id":%d})`, pending.ID)) {
		t.Fatalf("missing cancellation recovery instructions: %s", msg)
	}
	var observed Event
	call("get_task", object{"id": pending.ID}, &observed)
	if observed.ID != pending.ID || observed.State != "canceled" || observed.ReviewURL != "" {
		t.Fatal("cancellation was not visible before retry")
	}
	call("cancel_task", object{"id": pending.ID}, &canceled)
	if canceled.ID != pending.ID || canceled.State != "canceled" || canceled.ReviewURL != "" {
		t.Fatalf("unexpected cancellation: %+v", canceled)
	}
	var job, result Event
	loseNext.Store(true)
	args = object{"target": cloud.ID, "command": "fixture"}
	hint := call("run_command", args, nil)
	var key string
	var acceptedID int64
	must(t, s.db.QueryRow("SELECT id, nonce FROM events WHERE target=? AND kind='task'", cloud.ID).Scan(&acceptedID, &key))
	if key == "" || !strings.Contains(hint, "request_id="+strconv.Quote(key)) || !strings.Contains(hint, "list_tasks") {
		t.Fatalf("missing MCP recovery instructions: %q", hint)
	}
	args["request_id"] = key
	call("run_command", args, &job)
	if job.ID != acceptedID || job.State != "pending" || job.Timeout != 900 || logins.Load() != 0 {
		t.Fatalf("expected approval before execution: %+v", job)
	}
	s.call("POST", "tasks/"+strconv.FormatInt(job.ID, 10)+"/approve", object{}, "", 200)
	s.jobs.Wait()
	call("get_task", object{"id": job.ID}, &result)
	if result.ID != job.ID || result.State != "failed" || result.Code == nil || *result.Code != 7 ||
		result.Output != "fixture-output\n" || logins.Load() != 1 {
		t.Fatalf("remote exit status and output should be task data: %+v", result)
	}
	call("list_tasks", object{}, &list)
	if len(list.Tasks) != 2 || list.Tasks[0].ID != job.ID || list.Tasks[1].ID != pending.ID {
		t.Fatalf("unexpected task history: %+v", list)
	}
	call("list_tasks", object{"before": job.ID}, &list)
	if len(list.Tasks) != 1 || list.Tasks[0].ID != pending.ID {
		t.Fatal("incorrect task cursor")
	}
	call("list_tasks", object{"before": -1}, nil)
	call("get_task", object{"id": job.ID, "offset": -1}, nil)

	// Use a large recorded result to exercise the wire contract without
	// submitting another remote job. A client must be able to follow the
	// continuation across multibyte characters in both MCP representations.
	expected := strings.Repeat("数据🙂&\n", 4501)
	_, err = s.db.Exec("UPDATE events SET result=? WHERE id=?", s.seal(fmt.Sprint("result:", job.ID), []byte(expected)), job.ID)
	must(t, err)
	var inline, earlier taskPage
	text := call("run_command", args, &inline)
	if inline.ID != job.ID || inline.ReviewURL != "" || len(text) > 16<<10 || inline.Output != strings.Repeat("数据🙂&\n", 50) || inline.OutputBytes != len(expected) || inline.Offset != len(expected)-len(inline.Output) {
		t.Fatal("retry did not return the saved tail of the same task")
	}
	call("get_task", object{"id": job.ID, "tail": 2, "before": inline.Offset}, &earlier)
	if earlier.Output != strings.Repeat("数据🙂&\n", 2) || earlier.Offset+len(earlier.Output) != inline.Offset {
		t.Fatal("incorrect previous output page")
	}
	for _, opts := range []object{
		{"tail": 0}, {"before": 0}, {"tail": 1, "before": 0}, {"tail": 1, "offset": 0},
	} {
		opts["id"] = job.ID
		call("get_task", opts, nil)
	}
	call("get_task", object{"id": job.ID, "tail": -1}, nil)
	call("get_task", object{"id": job.ID, "before": 1}, nil)
	call("get_task", object{"id": job.ID, "tail": 2, "offset": 3}, nil)
	var got strings.Builder
	for {
		var page taskPage
		text := call("get_task", object{"id": job.ID, "offset": got.Len()}, &page)
		var readable taskPage
		must(t, json.Unmarshal([]byte(text), &readable))
		if len(text) > 16<<10 || page.ID != job.ID || page.Offset != got.Len() || page.Output == "" || page.OutputBytes != len(expected) ||
			readable.Output != page.Output || readable.NextOffset != page.NextOffset || page.Code == nil || *page.Code != 7 {
			t.Fatalf("incorrect MCP result at %d", got.Len())
		}
		got.WriteString(page.Output)
		if page.NextOffset == 0 {
			break
		}
		if page.NextOffset != got.Len() {
			t.Fatal("MCP cursor did not advance")
		}
	}
	if got.String() != expected || logins.Load() != 1 {
		t.Fatal("output was lost or job was repeated")
	}
}

func checkMCPToolSchemas(t *testing.T, tools []*mcp.Tool) {
	t.Helper()
	if len(tools) != 6 {
		t.Fatalf("expected six tools, got %d", len(tools))
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	for name, required := range map[string][]string{
		"list_hosts": nil, "run_command": {"command", "target"}, "list_tasks": nil,
		"get_task": {"id"}, "cancel_task": {"id"}, "get_host_info": {"targets"},
	} {
		tool := byName[name]
		if tool == nil || tool.Description == "" || tool.OutputSchema == nil {
			t.Fatalf("missing tool or metadata for %s", name)
		}
		readOnly := name == "list_tasks" || name == "list_hosts" || name == "get_task"
		destructive := name == "run_command" || name == "cancel_task"
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint != readOnly ||
			!readOnly && (tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint != destructive) {
			t.Fatalf("incorrect tool annotations for %s", name)
		}
		if !readOnly && tool.Annotations.IdempotentHint != (name == "cancel_task") {
			t.Fatalf("incorrect retry hint for %s", name)
		}
		var schema struct {
			Type       string
			Required   []string
			Properties map[string]struct {
				Type               string
				MinItems, MaxItems int
				UniqueItems        bool
				Items              struct{ Type string }
			}
		}
		must(t, json.Unmarshal(jsonBytes(tool.InputSchema), &schema))
		slices.Sort(schema.Required)
		if schema.Type != "object" || !slices.Equal(schema.Required, required) {
			t.Fatalf("%s input schema: %v", name, tool.InputSchema)
		}
		fields := required
		switch name {
		case "get_host_info":
			targets := schema.Properties["targets"]
			if targets.Items.Type != "string" || targets.MinItems != 1 || targets.MaxItems != 10 || !targets.UniqueItems {
				t.Fatal("invalid inspection batch limits")
			}
			fields = append(fields, "request_id")
		case "run_command":
			fields = append(fields, "timeout", "request_id", "no_wait")
		case "list_tasks":
			fields = append(fields, "before", "state", "query", "target")
		case "get_task":
			fields = append(fields, "offset", "tail", "before")
		case "list_hosts":
			fields = append(fields, "offset", "query", "group")
		}
		for _, field := range fields {
			want := "string"
			switch field {
			case "id", "timeout", "offset", "before", "tail":
				want = "integer"
			case "targets":
				want = "array"
			case "no_wait":
				want = "boolean"
			}
			if schema.Properties[field].Type != want {
				t.Errorf("%s.%s should be %s", name, field, want)
			}
		}
	}
}
