package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCLIInspection(t *testing.T) {
	const id = "-234567890abcdef"
	p := cliServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ais_test" || r.Header.Get("X-AiSSH-Client") != "CLI" {
			t.Error("missing CLI identity")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/hosts":
			io.WriteString(w, `[{"id":"-234567890abcdef","name":"Primary"}]`)
		case "POST /api/inspect":
			var in InspectionRequest
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.RequestID != "test-key" || !slices.Equal(in.Targets, []string{id, "b"}) {
				t.Error("wrong inspection request")
			}
			io.WriteString(w, `{"results":[
				{"target":"-234567890abcdef","name":"Primary","state":"pending","task_id":17,"review_url":"https://wrong.example/"},
				{"target":"b","name":"Second","state":"success","task_id":18,"review_url":"https://wrong.example/"}
			]}`)
		default:
			t.Error("unexpected request; inspections must use exact IDs")
			http.NotFound(w, r)
		}
	})
	run := func(args string, out any) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeCommandArgs$")
		cmd.Env = []string{"GOMAXPROCS=2", "AISSH_TEST_NATIVE_CMD=" + args, "AISSH_URL=" + p.URL, "AISSH_TOKEN=" + p.Token}
		data, err := cmd.Output()
		must(t, err)
		must(t, json.NewDecoder(bytes.NewReader(data)).Decode(out))
	}
	var hosts []object
	run("hosts -q primary", &hosts)
	if len(hosts) != 1 || len(hosts[0]) != 2 || hosts[0]["id"] != id || hosts[0]["name"] != "Primary" {
		t.Fatal("hosts reintroduced connection fields")
	}
	var v InspectionResponse
	run("inspect -key test-key "+id+" b", &v)
	if len(v.Results) != 2 || v.Results[0].ReviewURL != p.URL+"/#tasks/17" || v.Results[1].ReviewURL != "" ||
		v.Results[1].TaskID != 18 || !strings.Contains(v.Results[1].Message, "aissh task 18") {
		t.Fatalf("wrong task receipt: %+v", v)
	}
}

func TestInspectionInvalidResponses(t *testing.T) {
	const key = "private-client-key"
	in := InspectionRequest{Targets: []string{"a", "b"}, RequestID: key}
	good := InspectionResult{Target: "a", Name: "A", State: "success", Info: &HostInfo{OS: "Linux"}}
	second := InspectionResult{Target: "b", Name: "B", State: "failed"}
	task := InspectionResult{Target: "a", Name: "A", State: "pending", TaskID: 1}
	metrics := func(info HostInfo) InspectionResult {
		return InspectionResult{Target: "b", Name: "B", State: "success", Info: &info}
	}
	for _, results := range [][]InspectionResult{
		nil, {good}, {good, second, second}, {second, good}, {good, good}, {task, second},
		{good, {Target: "b", State: "failed"}},
		{good, {Target: "b", Name: "B", State: "unknown"}},
		{good, {Target: "b", Name: "B", State: "pending"}},
		{good, {Target: "b", Name: "B", State: "success"}},
		{good, {Target: "b", Name: "B", State: "timeout", Info: good.Info}},
		{good, {Target: "b", Name: "B", State: "success", Cached: true, Info: good.Info}},
		{good, metrics(HostInfo{})},
		{good, metrics(HostInfo{CPUPercent: new(101.0)})},
		{good, metrics(HostInfo{LatencyMS: new(int64(-1))})},
		{good, metrics(HostInfo{UptimeSeconds: new(int64(-1))})},
		{good, metrics(HostInfo{Load: []float64{0, -0.01, 0}})},
		{good, metrics(HostInfo{MemoryTotal: 10, MemoryAvailable: new(int64(11))})},
		{good, metrics(HostInfo{OS: "Linux\nother output"})},
		{good, metrics(HostInfo{Disks: []DiskInfo{{Mount: "/", Total: 8, Used: 9}}})},
		{good, metrics(HostInfo{Disks: []DiskInfo{{Mount: "/", Total: 8}, {Mount: "log", Total: 9}}})},
		{good, metrics(HostInfo{Disks: []DiskInfo{{Mount: "/", Total: 8}, {Mount: "/", Total: 9}}})},
		{task, {Target: "b", Name: "B", State: "running", TaskID: 1}},
		{task, {Target: "b", Name: "B", State: "pending", TaskID: -1}},
		{task, {Target: "b", Name: "B", State: "success", TaskID: 2, Info: good.Info}},
		{task, {Target: "b", Name: "B", State: "unknown", TaskID: 2}},
	} {
		p := testMCPProfile(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = reply(w, InspectionResponse{Results: results})
		}), "ais_test")
		if out, err := p.inspect(t.Context(), in); err == nil || strings.Contains(err.Error(), key) || out.Results != nil {
			t.Fatalf("invalid batch was accepted, partially returned or leaked a key: %+v", results)
		}
	}
}

func TestMCPInspectionReceipts(t *testing.T) {
	states := []string{"pending", "queued", "running", "success", "failed", "canceling", "canceled", "interrupted", "timeout", "rejected"}
	targets := make([]string, len(states))
	var results []InspectionResult
	for i, state := range states {
		targets[i] = fmt.Sprintf("host-%d", i)
		results = append(results, InspectionResult{Target: targets[i], Name: "Host", State: state, TaskID: int64(i + 1), ReviewURL: "https://wrong.example/"})
	}
	var calls atomic.Int32
	var key string
	p := testMCPProfile(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) > 20*time.Second || time.Until(deadline) < 10*time.Second {
			t.Error("missing bounded batch timeout")
		}
		var in InspectionRequest
		if json.NewDecoder(r.Body).Decode(&in) != nil || !slices.Equal(in.Targets, targets) || in.RequestID == "" {
			t.Error("incorrect inspection request")
		}
		if calls.Add(1) == 1 {
			key = in.RequestID
			io.WriteString(w, `{"results":`)
			return
		}
		if in.RequestID != key {
			t.Error("lost original key on retry")
		}
		_ = reply(w, InspectionResponse{Results: results})
	}), "ais_test")
	p.URL = "https://console.example:8443"
	c := bridgeSession(t, p.mcpServer())
	args := object{"targets": targets}
	call := func() *mcp.CallToolResult {
		t.Helper()
		res, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_host_info", Arguments: args})
		must(t, err)
		return res
	}
	first := call()
	if !first.IsError || calls.Load() != 1 || key == "" || !strings.Contains(first.Content[0].(*mcp.TextContent).Text, fmt.Sprintf("request_id=%q", key)) {
		t.Fatal("ambiguous submission must give the retry key without resubmitting")
	}
	args["request_id"] = key
	res := call()
	var out InspectionResponse
	must(t, json.Unmarshal(jsonBytes(res.StructuredContent), &out))
	if res.IsError || len(out.Results) != len(states) || calls.Load() != 2 {
		t.Fatal("missing inspection receipts")
	}
	for i, v := range out.Results {
		want := ""
		if states[i] == "pending" {
			want = p.URL + "/#tasks/1"
		}
		if v.Target != targets[i] || v.TaskID != int64(i+1) || v.State != states[i] || v.ReviewURL != want ||
			!strings.Contains(v.Message, fmt.Sprintf(`get_task({"id":%d})`, i+1)) {
			t.Fatalf("bad replayed receipt: %+v", v)
		}
	}
}

func TestMCPInspectionOnlyTools(t *testing.T) {
	var calls atomic.Int32
	p := testMCPProfile(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer ais_inspect" || r.Context().Value(mcpRequestKey{}) != true {
			t.Error("inspection lost the bearer or MCP audit source")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/hosts":
			_ = reply(w, []Host{{ID: "a", Name: "Alpha", Address: "hidden.example", User: "z-user"}, {ID: "b", Name: "Beta"}})
		case "POST /api/inspect":
			var in InspectionRequest
			if json.NewDecoder(r.Body).Decode(&in) != nil || !slices.Equal(in.Targets, []string{"a", "b", "c"}) || in.RequestID != "direct" {
				t.Error("wrong direct inspection body")
			}
			io.WriteString(w, `{"results":[
				{"target":"a","name":"Alpha","state":"success","cached":true,"collected_at":1800000000123,
				"info":{"cpu_percent":0,"latency_ms":0,"memory_total":8589934592,"disks":[{"mount":"/","total":50,"used":9}]}},
				{"target":"b","name":"Beta","state":"failed","reason":"host_key_mismatch","message":"raw failure","review_url":"https://wrong.example/"},
				{"target":"c","name":"Gamma","state":"timeout","message":"raw timeout"}
			]}`)
		default:
			t.Error("unexpected API route for inspection grant")
			http.NotFound(w, r)
		}
	}), "ais_inspect")
	p.bridge.inspectOnly = true
	c := bridgeSession(t, p.mcpServer())
	tools, err := c.ListTools(t.Context(), nil)
	must(t, err)
	if len(tools.Tools) != 2 || strings.Contains(c.InitializeResult().Instructions, "review_url") {
		t.Fatal("inspection-only discovery included task operations")
	}
	for _, tool := range tools.Tools {
		if (tool.Name != "list_hosts" && tool.Name != "get_host_info") || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Fatalf("unexpected inspection tool: %s", tool.Name)
		}
		if tool.Name == "list_hosts" && (bytes.Contains(jsonBytes(tool.OutputSchema), []byte("address")) || bytes.Contains(jsonBytes(tool.InputSchema), []byte("group"))) {
			t.Fatal("inspection-only discovery includes connection fields")
		}
	}
	for _, name := range []string{"run_command", "list_tasks", "get_task", "cancel_task"} {
		res, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: object{}})
		if err == nil && !res.IsError {
			t.Fatalf("inspection-only grant called %s", name)
		}
	}
	if err := p.request(t.Context(), "tasks", nil, &object{}); err == nil || calls.Load() != 0 {
		t.Fatal("task request reached the bridge")
	}
	call := func(name string, args object, out any) {
		t.Helper()
		res, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		must(t, err)
		if res.IsError {
			t.Fatalf("%s: %s", name, res.Content[0].(*mcp.TextContent).Text)
		}
		must(t, json.Unmarshal(jsonBytes(res.StructuredContent), out))
	}
	var list struct{ Hosts []object }
	call("list_hosts", object{"query": "ALPHA"}, &list)
	if len(list.Hosts) != 1 || len(list.Hosts[0]) != 2 || list.Hosts[0]["name"] != "Alpha" || list.Hosts[0]["id"] != "a" {
		t.Fatal("expected only one matching ID and name")
	}
	call("list_hosts", object{"query": "hidden.example"}, &list)
	if len(list.Hosts) != 0 {
		t.Fatal("private metadata affected search")
	}
	var out InspectionResponse
	call("get_host_info", object{"targets": []string{"a", "b", "c"}, "request_id": "direct"}, &out)
	if len(out.Results) != 3 || !out.Results[0].Cached || out.Results[0].CollectedAt != 1800000000123 || out.Results[1].State != "failed" ||
		out.Results[2].State != "timeout" || bytes.Contains(jsonBytes(out), []byte("raw ")) || out.Results[1].ReviewURL != "" ||
		out.Results[1].Reason != "host_key_mismatch" || !strings.Contains(out.Results[1].Message, "指纹不匹配") {
		t.Fatalf("incorrect direct collection results: %+v", out)
	}
	h := out.Results[0].Info
	if h == nil || h.CPUPercent == nil || *h.CPUPercent != 0 || h.LatencyMS == nil || *h.LatencyMS != 0 || h.MemoryTotal != 8589934592 || len(h.Disks) != 1 || h.Disks[0].Used != 9 {
		t.Fatal("zero-valued or large metrics were lost")
	}
	for _, args := range []object{{"targets": []string{"cloud"}}, {"targets": []string{"a", "a"}}, {"targets": []string{"a"}, "command": "pwd"}} {
		res, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_host_info", Arguments: args})
		if err == nil && !res.IsError {
			t.Fatal("invalid inspection request accepted")
		}
	}
	if calls.Load() != 3 {
		t.Fatal("invalid tool calls reached the API")
	}
}
