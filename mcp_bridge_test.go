package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testMCPProfile(api http.Handler, token string) profile {
	r := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return remoteMCPProfile(api, r, "http://localhost")
}

func bridgeSession(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	left, right := mcp.NewInMemoryTransports()
	session, err := server.Connect(t.Context(), left, nil)
	must(t, err)
	t.Cleanup(func() { session.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "bridge-test", Version: "1"}, nil)
	c, err := client.Connect(t.Context(), right, nil)
	must(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}

func TestMCPBridgeTools(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "CloudShell"}
	a, b := s.grant("cloud", false), s.grant("cloud", false)
	const origin = "http://[::1]:8022"
	outer := httptest.NewRequest("POST", "http://localhost/mcp", nil)
	outer.AddCookie(s.cookie)
	outer.Header.Set("X-Real-IP", "192.0.2.5")
	outer.Header.Set("Authorization", "Bearer "+a.Token)
	outer.RemoteAddr = "192.0.2.10:1234"
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "[::1]:8022" || r.Header.Get("X-AiSSH-Client") != "" || r.Header.Get("Content-Type") != "application/json" || len(r.Header) != 2 || r.Header.Get("Cookie") != "" || r.Header.Get("X-Real-IP") != "" {
			t.Error("unexpected host or forwarded header")
		}
		s.handler.ServeHTTP(w, r)
	})
	// Reusing the outer request in this fixture must not change the first server.
	t.Setenv("AISSH_TRUST_PROXY", "0")
	first := remoteMCPProfile(api, outer, origin).mcpServer()
	t.Setenv("AISSH_TRUST_PROXY", "1")
	outer.Header.Set("X-Real-IP", "2001:db8::11")
	outer.Header.Set("Authorization", "Bearer "+b.Token)
	outer.RemoteAddr = "192.0.2.11:1234"
	second := remoteMCPProfile(api, outer, origin).mcpServer()
	outer.Header.Del("Authorization")
	c, d := bridgeSession(t, first), bridgeSession(t, second)
	tools, err := c.ListTools(t.Context(), nil)
	must(t, err)
	checkMCPToolSchemas(t, tools.Tools)
	call := func(client *mcp.ClientSession, name string, in object, out any) {
		t.Helper()
		res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: in})
		must(t, err)
		if res.IsError != (out == nil) {
			t.Fatalf("%s unexpected error status", name)
		}
		if out != nil {
			must(t, json.Unmarshal(jsonBytes(res.StructuredContent), out))
		}
	}
	var hosts hostResult
	call(c, "list_hosts", object{}, &hosts)
	if len(hosts.Hosts) != 1 || hosts.Hosts[0].ID != "cloud" {
		t.Fatal("missing authorized host")
	}
	args := object{"target": "cloud", "command": "pwd", "request_id": "bridge-job"}
	var job, retry, peer, info Event
	call(c, "run_command", args, &job)
	call(c, "run_command", args, &retry)
	call(d, "run_command", args, &peer)
	link := fmt.Sprintf("%s/#tasks/%d", origin, job.ID)
	if job.ID <= 0 || job.ID != retry.ID || peer.ID == job.ID || job.State != "pending" || job.Source != "MCP" || job.ReviewURL != link || job.IP != "" {
		t.Fatal("incorrect approval, audit source or retry scope")
	}
	for i, v := range []Event{job, peer} {
		var owner, ip string
		must(t, s.db.QueryRow("SELECT owner,ip FROM events WHERE id=?", v.ID).Scan(&owner, &ip))
		if owner != []string{a.ID, b.ID}[i] || ip != []string{"192.0.2.10", "2001:db8::11"}[i] {
			t.Fatal("request identity was not isolated")
		}
	}
	var list taskResult
	call(c, "list_tasks", object{"state": "pending", "query": "pwd"}, &list)
	if len(list.Tasks) != 1 || list.Tasks[0].ID != job.ID || list.Tasks[0].ReviewURL != link {
		t.Fatal("unexpected task list")
	}
	ref := object{"id": job.ID}
	call(c, "get_task", ref, &info)
	if info.ReviewURL != link {
		t.Fatal("approval link was not preserved")
	}
	var canceled Event
	call(c, "cancel_task", ref, &canceled)
	if canceled.State != "canceled" || canceled.ReviewURL != "" {
		t.Fatal("cancellation did not use the task API")
	}
	s.call("DELETE", "tokens/"+a.ID, nil, "", 200)
	call(c, "list_hosts", object{}, nil)
	call(d, "list_hosts", object{}, &hosts)
}

func TestMCPBridgeContextAndRoutes(t *testing.T) {
	type toolKey struct{}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), toolKey{}, "fixture"))
	defer cancel()
	calls := 0
	b := &mcpBridge{authorization: "Bearer ais_fixture", api: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Context().Done() != ctx.Done() || r.Context().Value(toolKey{}) != "fixture" || r.Context().Value(mcpRequestKey{}) != true {
			t.Error("tool context lost")
		}
		cancel()
	})}
	p := profile{URL: "http://127.0.0.1:0", bridge: b}
	if err := p.request(ctx, "doctor", nil, &object{}); err == nil || calls != 0 {
		t.Fatal("unexpected API route")
	}
	if _, err := p.hosts(ctx); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal("missing in-flight cancellation")
	}
	if _, err := p.hosts(ctx); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal("canceled request reached handler")
	}
}

func TestMCPBridgeDisconnect(t *testing.T) {
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	req := httptest.NewRequestWithContext(ctx, "POST", "http://localhost/mcp", nil)
	req.Header.Set("Authorization", "Bearer ais_fixture")
	var calls atomic.Int32
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		disconnect()
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
			t.Error("HTTP disconnect did not stop the API request")
		}
	})
	client := bridgeSession(t, remoteMCPProfile(api, req, "http://localhost").mcpServer())
	for range 2 {
		res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_hosts", Arguments: object{}})
		must(t, err)
		if !res.IsError {
			t.Fatal("disconnected request succeeded")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("disconnected request re-entered the API")
	}
}
