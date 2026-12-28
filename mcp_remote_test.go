package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type remoteMCPTransport func(*http.Request) (*http.Response, error)

func (f remoteMCPTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMCPRemoteContract(t *testing.T) {
	// Clients in use negotiate either initialize or server/discover.
	// Exercise the full grant lifecycle through both handshakes.
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) { testMCPRemoteContract(t, version) })
	}
}

func testMCPRemoteContract(t *testing.T, version string) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"} // Outside this grant.
	h, logins := sshFixture(t)
	var target Host
	must(t, json.Unmarshal(s.call("POST", "hosts", struct {
		Host
		credential
	}{h, h.secret}, "", 200), &target))
	enrollment := logins.Load()
	g, other := s.grant(target.ID, false), s.grant(target.ID, false)
	// The same target, display name and request ID under a different grant
	// must neither appear in this client's list nor consume its retry key.
	s.call("POST", "tasks", TaskSpec{Target: target.ID, Command: "other", RequestID: "demo"}, other.Token, 200)

	api := httptest.NewServer(s.handler)
	defer api.Close()
	var status atomic.Int32
	transport := remoteMCPTransport(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+g.Token)
		resp, err := api.Client().Transport.RoundTrip(r)
		if err != nil {
			return nil, err
		}
		status.Store(int32(resp.StatusCode))
		media, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
		if resp.StatusCode == http.StatusOK && media != "application/json" {
			t.Error("expected JSON responses over Streamable HTTP")
		}
		return resp, nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "remote-contract-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: api.URL + "/mcp", HTTPClient: &http.Client{Transport: transport},
		DisableStandaloneSSE: true, MaxRetries: -1,
	}, &mcp.ClientSessionOptions{ProtocolVersion: version})
	must(t, err)
	defer func() { must(t, session.Close()) }()
	init := session.InitializeResult()
	if init.ProtocolVersion != version || !strings.Contains(init.Instructions, "list_hosts") || !strings.Contains(init.Instructions, "review_url") {
		t.Fatal("missing negotiated version or tool guidance")
	}
	info := init.ServerInfo
	if info == nil || info.Name != "aissh" || info.Version != appVersion || session.ID() != "" {
		t.Fatal("expected a stateless AiSSH server matching the local MCP version")
	}
	tools, err := session.ListTools(ctx, nil)
	must(t, err)
	checkMCPToolSchemas(t, tools.Tools)

	call := func(name string, args object, out any) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		must(t, err)
		if result.IsError != (out == nil) || len(result.Content) == 0 {
			t.Fatalf("%s unexpected tool status or missing content", name)
		}
		if text, ok := result.Content[0].(*mcp.TextContent); !ok || strings.TrimSpace(text.Text) == "" {
			t.Fatalf("%s missing readable result", name)
		}
		if out != nil {
			must(t, json.Unmarshal(jsonBytes(result.StructuredContent), out))
		}
	}
	var hosts hostResult
	notePath := "hosts/" + target.ID + "/note"
	note := object{"baseRevision": "", "note": "fixture memo", "tags": []string{"TestTag"}}
	var memoHost hostRecord
	must(t, json.Unmarshal(s.call("PUT", notePath, note, "", 200), &memoHost))
	call("list_hosts", object{}, &hosts)
	if len(hosts.Hosts) != 1 || hosts.Hosts[0].ID != target.ID || hosts.Hosts[0].Memo != nil {
		t.Fatal("unexpected remote host scope")
	}
	note["baseRevision"], note["shareNote"] = memoHost.NoteRevision, true
	must(t, json.Unmarshal(s.call("PUT", notePath, note, "", 200), &memoHost))
	call("list_hosts", object{"query": "#testtag"}, &hosts)
	if len(hosts.Hosts) != 1 || hosts.Hosts[0].Memo == nil || hosts.Hosts[0].Memo.Note != "fixture memo" {
		t.Fatal("explicitly shared memo missing from tag search")
	}
	note["baseRevision"], note["shareNote"] = memoHost.NoteRevision, false
	s.call("PUT", notePath, note, "", 200)
	call("list_hosts", object{"query": "#testtag"}, &hosts)
	if len(hosts.Hosts) != 0 {
		t.Fatal("an active MCP client can still find a private tag")
	}
	args := object{"target": target.ID, "command": "fixture", "request_id": "demo"}
	var job, retry, detail Event
	call("run_command", args, &job)
	call("run_command", args, &retry)
	call("run_command", object{"target": target.ID, "command": "changed", "request_id": "demo"}, nil)
	ref := object{"id": job.ID}
	call("get_task", ref, &detail)
	var list taskResult
	call("list_tasks", object{}, &list)
	if job.ID <= 0 || len(list.Tasks) != 1 || logins.Load() != enrollment {
		t.Fatal("expected one visible task and no execution before approval")
	}
	path := fmt.Sprintf("tasks/%d", job.ID)
	for _, v := range []Event{job, retry, detail, list.Tasks[0]} {
		if v.ID != job.ID || v.State != "pending" || v.Source != "MCP" || v.Target != target.ID ||
			v.Detail != "fixture" || v.ReviewURL != api.URL+"/#"+path {
			t.Fatal("pending task identity or direct review link changed across tools")
		}
	}

	// Only a separate Web action releases the worker. A nonzero exit is task
	// data; even a late retry must report the same result without running again.
	s.call("POST", path+"/approve", object{}, "", 200)
	s.jobs.Wait()
	var result, replay Event
	call("get_task", ref, &result)
	call("run_command", args, &replay)
	for _, v := range []Event{result, replay} {
		if v.ID != job.ID || v.State != "failed" || v.Code == nil || *v.Code != 7 ||
			v.Output != "fixture-output\n" || v.ReviewURL != "" {
			t.Fatal("completed task lost its exit status or saved output")
		}
	}
	args["request_id"] = "cancel"
	var pending Event
	call("run_command", args, &pending)
	for range 2 {
		var stopped Event
		call("cancel_task", object{"id": pending.ID}, &stopped)
		if stopped.ID != pending.ID || stopped.State != "canceled" || stopped.ReviewURL != "" {
			t.Fatal("cancel did not settle on the original task")
		}
	}
	if logins.Load() != enrollment+1 {
		t.Fatal("expected exactly one approved SSH execution")
	}
	audit := func(id int64, kind, owner, source string) {
		t.Helper()
		var n int
		must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE (id=? OR parent=?) AND kind=? AND owner=? AND source=? AND ip<>''",
			id, id, kind, owner, source).Scan(&n))
		if n != 1 {
			t.Fatalf("expected one %s %s audit entry, got %d", source, kind, n)
		}
	}
	audit(job.ID, "task", g.ID, "MCP")
	audit(job.ID, "ssh", g.ID, "MCP")
	audit(job.ID, "access", "admin", "Web")
	audit(pending.ID, "access", g.ID, "MCP")

	s.call("DELETE", "tokens/"+g.ID, object{}, "", 200)
	_, err = session.ListTools(ctx, nil)
	if err == nil || status.Load() != http.StatusUnauthorized {
		t.Fatal("revocation did not take effect on the next SDK request")
	}
}
