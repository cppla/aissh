package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/ssh"
)

// The SSH peer sends a fixed capture. No commands run on the test machine.
const inspectionContractCapture = `AISSH_INSPECT_V1
os	Ubuntu 24.04 LTS
arch	x86_64
uptime	86400.25
cores	4
cpu	100	0	50	800	45	2	3	0
memory	8388608	4194304
load	0.12	0.30	0.45
disk	/	104857600	26214400
disk	/data	209715200	52428800
cpu	110	0	60	860	45	2	3	0
end
`

const inspectionDiagnostic = "fixture-private-diagnostic"

func inspectionContractHost(t *testing.T, s *testApp, name string, success bool) (Host, *atomic.Int32) {
	t.Helper()
	h, logins := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, _ string) {
		var status uint32
		if success {
			io.WriteString(ch, inspectionContractCapture)
		} else {
			io.WriteString(ch.Stderr(), inspectionDiagnostic)
			status = 7
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{status}))
	})
	h.Group = "private-fixture-group"
	saved := enrollBatchHost(t, s, h, name)
	h.ID, h.Name = saved.ID, saved.Name
	return h, logins
}

func (s *testApp) inspectionContractGrant(ids ...string) grant {
	s.t.Helper()
	var g grant
	must(s.t, json.Unmarshal(s.call("POST", "tokens", object{
		"name": "observer", "days": 1, "hosts": ids, "inspect": true,
	}, "", 200), &g))
	if g.Token == "" || g.ID == "" {
		s.t.Fatal("missing inspection grant")
	}
	return g
}

func checkInspectionPrivacy(t *testing.T, data []byte, g grant, hosts ...Host) {
	t.Helper()
	for _, field := range []string{"address", "user", "auth", "fingerprint", "secret", "memo", "password"} {
		if bytes.Contains(data, []byte(`"`+field+`":`)) {
			t.Fatalf("unexpected host field %q in inspection data", field)
		}
	}
	for _, h := range hosts {
		for _, value := range []string{g.Token, h.secret.Secret, h.Fingerprint, h.Group, inspectionDiagnostic, "fixture-shared-note", "AISSH_INSPECT_V1"} {
			if value != "" && bytes.Contains(data, []byte(value)) {
				t.Fatal("credential, host metadata or raw SSH diagnostic in inspection response or audit")
			}
		}
	}
}

func checkInspectionHosts(t *testing.T, data []byte, h Host) {
	t.Helper()
	var list []object
	must(t, json.Unmarshal(data, &list))
	if len(list) != 1 || len(list[0]) != 2 || list[0]["id"] != h.ID || list[0]["name"] != h.Name {
		t.Fatal("inspection inventory must return only the authorized ID and name")
	}
}

func TestInspectionReadOnlyGrant(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, logins := inspectionContractHost(t, s, "east", true)
	other, outside := inspectionContractHost(t, s, "west", true)
	before, blocked := logins.Load(), outside.Load()
	s.call("PUT", "hosts/"+h.ID+"/note", object{"baseRevision": "", "note": "fixture-shared-note", "shareNote": true}, "", 200)
	s.call("POST", "tokens", object{"name": "mixed", "days": 1, "hosts": []string{h.ID}, "inspect": true, "auto": true}, "", 400)
	g := s.inspectionContractGrant(h.ID)
	var listed []struct {
		ID            string
		Inspect, Auto bool
	}
	raw := s.call("GET", "tokens", nil, "", 200)
	must(t, json.Unmarshal(raw, &listed))
	if len(listed) != 1 || listed[0].ID != g.ID || !listed[0].Inspect || listed[0].Auto || bytes.Contains(raw, []byte(g.Token)) {
		t.Fatal("wrong inspection grant mode or token listed in plaintext")
	}
	checkInspectionHosts(t, s.call("GET", "hosts", nil, g.Token, 200), h)
	var doctor agentStatus
	status := s.call("GET", "doctor", nil, g.Token, 200)
	checkInspectionPrivacy(t, status, g, h)
	must(t, json.Unmarshal(status, &doctor))
	if doctor.Targets != 1 {
		t.Fatal("doctor did not restrict the host count")
	}

	// A real pending task on an allowed host must still be off limits.
	spec := TaskSpec{Target: h.ID, Command: "fixture"}
	var pending Event
	must(t, json.Unmarshal(s.call("POST", "tasks", spec, s.grant(h.ID, false).Token, 200), &pending))
	if pending.ID == 0 || pending.State != "pending" {
		t.Fatal("missing pending control task")
	}
	path := fmt.Sprintf("tasks/%d", pending.ID)
	for _, route := range []string{"tasks", path, path + "?offset=0", path + "?tail=1", "events", "tokens", "terminal/" + h.ID} {
		s.call("GET", route, nil, g.Token, 403)
	}
	for _, action := range []string{"approve", "reject", "cancel"} {
		s.call("POST", path+"/"+action, object{}, g.Token, 403)
	}
	s.call("POST", "tasks", spec, g.Token, 403)
	s.call("POST", "tasks?wait=true", spec, g.Token, 403)
	s.call("POST", "inspect", object{"targets": []string{h.ID}, "command": "fixture"}, g.Token, 400)
	s.call("POST", "batches", object{}, g.Token, 403)
	s.call("POST", "inspect", InspectionRequest{Targets: []string{h.ID, other.ID}}, g.Token, 403)
	s.jobs.Wait()
	var tasks []Event
	must(t, json.Unmarshal(s.call("GET", "tasks", nil, "", 200), &tasks))
	if len(tasks) != 1 || tasks[0].ID != pending.ID || tasks[0].State != "pending" || logins.Load() != before || outside.Load() != blocked {
		t.Fatal("a denied request changed tasks or connected to an SSH host")
	}
}

func TestInspectionRejectsInvalidBatch(t *testing.T) {
	s, _ := workspaceServer(t)
	space := s.space("control", 0)
	h, logins := sshFixture(t)
	cloud := h
	cloud.ID, cloud.Name = "cloud", "CloudShell"
	s.cloud = &cloud
	var ids []string
	for i := 0; i <= 10; i++ {
		ids = append(ids, enrollBatchHost(t, s, h, fmt.Sprintf("host-%02d", i)).ID)
	}
	before := logins.Load()
	// The over-limit control contains eleven valid, distinct SSH inventory IDs.
	for _, tc := range []struct {
		name    string
		targets []string
	}{
		{"empty", []string{}}, {"duplicate", []string{ids[0], ids[0]}}, {"eleven", ids},
		{"cloud", []string{ids[0], cloud.ID}}, {"workspace", []string{ids[0], space.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := *s
			app.t = t
			app.call("POST", "inspect", InspectionRequest{Targets: tc.targets}, "", 400)
			app.jobs.Wait()
			if logins.Load() != before {
				t.Fatal("invalid batch contacted a host before checking the full request")
			}
		})
	}
}

func checkInspectionAudit(t *testing.T, s *testApp, g grant, h Host, source, state string) {
	t.Helper()
	raw := s.call("GET", "events?kind=inspect&target="+h.ID, nil, "", 200)
	checkInspectionPrivacy(t, raw, g, h)
	var events []Event
	must(t, json.Unmarshal(raw, &events))
	for _, e := range events {
		if e.Kind == "inspect" && e.Target == h.ID && e.Source == source && e.Owner == g.ID && e.State == state {
			return
		}
	}
	t.Fatalf("missing %s %s inspection audit for the authenticated grant", source, state)
}

func TestInspectionAPIContract(t *testing.T) {
	s := testServer(t)
	s.setup()
	good, a := inspectionContractHost(t, s, "zeta", true)
	bad, b := inspectionContractHost(t, s, "alpha", false)
	g := s.inspectionContractGrant(good.ID, bad.ID)
	startA, startB := a.Load(), b.Load()
	req := InspectionRequest{Targets: []string{good.ID, bad.ID}}
	start := now()
	raw := s.call("POST", "inspect", req, g.Token, 200)
	checkInspectionPrivacy(t, raw, g, good, bad)
	var v InspectionResponse
	must(t, json.Unmarshal(raw, &v))
	if len(v.Results) != 2 || v.Results[0].Target != good.ID || v.Results[1].Target != bad.ID {
		t.Fatal("inspection results must preserve request order")
	}
	ok, failed := v.Results[0], v.Results[1]
	if ok.State != "success" || ok.Info == nil || ok.Info.OS != "Ubuntu 24.04 LTS" || ok.CollectedAt < start || ok.CollectedAt > now() || ok.TaskID != 0 ||
		failed.State != "failed" || failed.Info != nil || a.Load() != startA+1 || b.Load() != startB+1 {
		t.Fatal("expected one successful inspection and one isolated SSH failure")
	}
	checkInspectionAudit(t, s, g, good, "API", "success")
	checkInspectionAudit(t, s, g, bad, "API", "failed")
	single := InspectionRequest{Targets: []string{good.ID}}
	var hit InspectionResponse
	cached := s.call("POST", "inspect", single, g.Token, 200)
	checkInspectionPrivacy(t, cached, g, good)
	must(t, json.Unmarshal(cached, &hit))
	if len(hit.Results) != 1 || !hit.Results[0].Cached || hit.Results[0].CollectedAt != ok.CollectedAt || a.Load() != startA+1 {
		t.Fatal("expected a cache hit before expiring the grant")
	}
	_, err := s.db.Exec("UPDATE tokens SET expires=1 WHERE id=?", g.ID)
	must(t, err)
	s.call("POST", "inspect", single, g.Token, 401)
	if a.Load() != startA+1 {
		t.Fatal("expired token contacted SSH")
	}
}

func TestInspectionApprovalBoundary(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, logins := inspectionContractHost(t, s, "east", true)
	req := InspectionRequest{Targets: []string{h.ID}}
	for _, token := range []string{"", s.grant(h.ID, true).Token} {
		var direct InspectionResponse
		must(t, json.Unmarshal(s.call("POST", "inspect", req, token, 200), &direct))
		if len(direct.Results) != 1 || direct.Results[0].State != "success" || direct.Results[0].TaskID != 0 || direct.Results[0].Info == nil {
			t.Fatal("Web and automatic grants should inspect directly")
		}
	}
	// Prior successful inspections must not bypass a different grant's approval.
	manual := s.grant(h.ID, false)
	before := logins.Load()
	req.RequestID = "approval-retry"
	var id int64
	for range 2 {
		var response InspectionResponse
		must(t, json.Unmarshal(s.call("POST", "inspect", req, manual.Token, 200), &response))
		if len(response.Results) != 1 {
			t.Fatal("expected one approval request")
		}
		item := response.Results[0]
		if item.State != "pending" || item.Info != nil || item.TaskID <= 0 || id != 0 && item.TaskID != id || logins.Load() != before {
			t.Fatal("manual inspection must wait for approval and reuse the pending task")
		}
		id = item.TaskID
	}
	path := fmt.Sprintf("tasks/%d", id)
	s.call("POST", path+"/approve", object{}, "", 200)
	s.jobs.Wait()
	var task Event
	must(t, json.Unmarshal(s.call("GET", path, nil, manual.Token, 200), &task))
	if task.ID != id || task.State != "success" || task.Output == "" {
		t.Fatal("approved inspection result not accessible in task detail")
	}
}

func TestInspectionMCPContract(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, logins := inspectionContractHost(t, s, "east", true)
	other, blocked := inspectionContractHost(t, s, "west", true)
	g := s.inspectionContractGrant(h.ID)
	before, outside := logins.Load(), blocked.Load()
	api := httptest.NewServer(s.handler)
	defer api.Close()
	var status atomic.Int32
	transport := remoteMCPTransport(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+g.Token)
		resp, err := api.Client().Transport.RoundTrip(r)
		if err == nil {
			status.Store(int32(resp.StatusCode))
		}
		return resp, err
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "inspection-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: api.URL + "/mcp", HTTPClient: &http.Client{Transport: transport}, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	must(t, err)
	defer func() { must(t, session.Close()) }()
	tools, err := session.ListTools(ctx, nil)
	must(t, err)
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if tools.NextCursor != "" || !slices.Equal(names, []string{"get_host_info", "list_hosts"}) {
		t.Fatalf("inspection tools: %v", names)
	}
	call := func(name string, args object, out any) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		must(t, err)
		checkInspectionPrivacy(t, jsonBytes(result), g, h, other)
		if result.IsError != (out == nil) || len(result.Content) == 0 {
			t.Fatalf("unexpected %s result", name)
		}
		if out != nil {
			must(t, json.Unmarshal(jsonBytes(result.StructuredContent), out))
		}
	}
	var inventory struct{ Hosts json.RawMessage }
	call("list_hosts", object{}, &inventory)
	checkInspectionHosts(t, inventory.Hosts, h)
	call("get_host_info", object{"targets": []string{h.ID, other.ID}}, nil)
	denied, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "run_command", Arguments: object{"target": h.ID, "command": "fixture"}})
	if err == nil && !denied.IsError {
		t.Fatal("unlisted command tool was accessible")
	}
	if logins.Load() != before || blocked.Load() != outside {
		t.Fatal("denied MCP call contacted SSH")
	}
	args := object{"targets": []string{h.ID}}
	for _, cached := range []bool{false, true} {
		var res InspectionResponse
		call("get_host_info", args, &res)
		if len(res.Results) != 1 || res.Results[0].Target != h.ID || res.Results[0].State != "success" || res.Results[0].Info == nil || res.Results[0].Cached != cached {
			t.Fatal("unexpected MCP inspection or cache state")
		}
	}
	checkInspectionAudit(t, s, g, h, "MCP", "success")
	s.call("DELETE", "tokens/"+g.ID, object{}, "", 200)
	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "get_host_info", Arguments: args})
	if err == nil || status.Load() != 401 || logins.Load() != before+1 || blocked.Load() != outside {
		t.Fatal("revoked MCP grant was not rejected before serving a cached result")
	}
}

// Use independent SSH peers to check that admission, scheduling and cache
// reuse agree with the real HTTP contract even at the batch limit.
func TestInspectionFullBatch(t *testing.T) {
	s := testServer(t)
	s.setup()
	var active, probes atomic.Int32
	ready := make(chan struct{})
	targets := make([]string, 10)
	for i := range targets {
		name := fmt.Sprintf("node-%02d", len(targets)-i)
		h, _ := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, cmd string) {
			if active.Add(1) > 5 || cmd != inspectionScript {
				t.Error("unexpected command or concurrency")
			}
			defer active.Add(-1)
			if probes.Add(1) == 5 {
				var n int
				if err := s.db.QueryRow("SELECT count(*) FROM events WHERE kind='inspect' AND state='running'").Scan(&n); err != nil || n != len(targets) {
					t.Error("started SSH before the entire batch was recorded")
				}
				close(ready)
			}
			select {
			case <-ready:
			case <-time.After(4 * time.Second):
				t.Error("five parallel inspections never started")
				return
			}
			data := bytes.Replace([]byte(inspectionContractCapture), []byte("Ubuntu 24.04 LTS"), []byte("Linux "+name), 1)
			ch.Write(data)
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
		})
		targets[i] = enrollBatchHost(t, s, h, name).ID
	}
	g := s.inspectionContractGrant(targets...)
	for _, cached := range []bool{false, true} {
		var out InspectionResponse
		must(t, json.Unmarshal(s.call("POST", "inspect", InspectionRequest{Targets: targets}, g.Token, 200), &out))
		if len(out.Results) != len(targets) || probes.Load() != int32(len(targets)) {
			t.Fatal("incorrect result or SSH execution count")
		}
		for i, v := range out.Results {
			if v.Target != targets[i] || v.State != "success" || v.Cached != cached || v.Info == nil || v.Info.OS != "Linux "+v.Name {
				t.Fatalf("wrong result at index %d, state=%s, cached=%t", i, v.State, v.Cached)
			}
		}
	}
}

// A changed host key must halt the SSH handshake before any password is
// offered. Clients need a distinct, safe explanation instead of "retry".
func TestInspectionHostKeyMismatch(t *testing.T) {
	s := testServer(t)
	s.setup()
	h, auth := inspectionContractHost(t, s, "pinned", true)
	g := s.inspectionContractGrant(h.ID)
	record, _, err := s.hostSnapshot(h.ID)
	must(t, err)
	record.Fingerprint = "fixture-different-host-key"
	_, err = s.db.Exec("UPDATE hosts SET public=? WHERE id=?", jsonBytes(record), h.ID)
	must(t, err)
	before := auth.Load()
	raw := s.call("POST", "inspect", InspectionRequest{Targets: []string{h.ID}}, g.Token, 200)
	checkInspectionPrivacy(t, raw, g, h)
	if auth.Load() != before || bytes.Contains(raw, []byte(record.Fingerprint)) {
		t.Fatal("key mismatch sent a credential or returned the fingerprint")
	}
	var out struct {
		Results []struct{ State, Reason, Message string }
	}
	must(t, json.Unmarshal(raw, &out))
	if len(out.Results) != 1 || out.Results[0].State != "failed" || out.Results[0].Reason != "host_key_mismatch" {
		t.Fatal("no distinct host key mismatch diagnostic")
	}
}

// An early successful read can become stale while a different host is
// still being sampled. Never attach it to a revised inventory entry.
func TestInspectionBatchRechecksFastHost(t *testing.T) {
	s := testServer(t)
	s.setup()
	fast, _ := inspectionContractHost(t, s, "fast", true)
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	h, _ := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, _ string) {
		<-release
		io.WriteString(ch, inspectionContractCapture)
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
	})
	slow := enrollBatchHost(t, s, h, "slow")
	batch := InspectionRequest{Targets: []string{fast.ID, slow.ID}}
	g := s.inspectionContractGrant(batch.Targets...)
	req := httptest.NewRequest("POST", "http://127.0.0.1:8022/api/inspect", bytes.NewReader(jsonBytes(batch)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+g.Token)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); s.handler.ServeHTTP(w, req) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var ready bool
		must(t, s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM events WHERE kind='inspect' AND target=? AND state='success')", fast.ID).Scan(&ready))
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first host did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.call("POST", "hosts", hostFormFixture{fast, fast.secret}, "", 200)
	resume()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("batch did not finish")
	}
	var out InspectionResponse
	must(t, json.Unmarshal(w.Body.Bytes(), &out))
	if w.Code != 200 || len(out.Results) != 2 || out.Results[1].State != "success" {
		t.Fatal("unaffected host lost its result")
	}
	v := out.Results[0]
	if v.State != "failed" || v.Reason != "host_changed" || v.Info != nil || v.CollectedAt != 0 || v.Cached {
		t.Fatalf("superseded revision returned %s, metrics present=%v", v.State, v.Info != nil)
	}
}
