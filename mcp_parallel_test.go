package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type parallelMCPTransport struct {
	http.RoundTripper
	token string
}

func (tr parallelMCPTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+tr.token)
	return tr.RoundTripper.RoundTrip(r)
}

func TestMCPParallelReaders(t *testing.T) {
	s := testServer(t)
	s.setup()
	s.cloud = &Host{ID: "cloud", Name: "Shared"}
	api := httptest.NewServer(s.handler)
	defer api.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	// Same display name and shared task target, but different owners and
	// private hosts. Seed completed rows only, without dispatching any work.
	type reader struct {
		session *mcp.ClientSession
		host    string
		task    int64
	}
	var readers []reader
	for _, id := range []string{"node-a", "node-b"} {
		h := Host{ID: id, Name: id}
		_, err := s.db.Exec("INSERT INTO hosts(id,name,public,secret) VALUES(?,?,?,?)",
			id, id, jsonBytes(h), s.seal("host:"+id, jsonBytes(credential{})))
		must(t, err)
		var g grant
		must(t, json.Unmarshal(s.call("POST", "tokens", object{
			"name": "reader", "days": 1, "hosts": []string{"cloud", id},
		}, "", 200), &g))
		task, err := s.event(Actor{ID: g.ID, Name: "reader", Source: "MCP"}, "task", *s.cloud, "echo "+id, "success", 0)
		must(t, err)

		client := mcp.NewClient(&mcp.Implementation{Name: "reader", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:             api.URL + "/mcp",
			HTTPClient:           &http.Client{Transport: parallelMCPTransport{api.Client().Transport, g.Token}},
			DisableStandaloneSSE: true,
		}, nil)
		must(t, err)
		defer func() { must(t, session.Close()) }()
		if session.ID() != "" {
			t.Fatal("stateless endpoint assigned a session ID")
		}
		tools, err := session.ListTools(ctx, nil)
		must(t, err)
		checkMCPToolSchemas(t, tools.Tools)
		readers = append(readers, reader{session, id, task})
	}

	read := func(session *mcp.ClientSession, name string, out any) error {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: object{}})
		if err != nil {
			return err
		}
		if res.IsError || res.StructuredContent == nil {
			return errors.New("missing successful structured result")
		}
		return json.Unmarshal(jsonBytes(res.StructuredContent), out)
	}
	for round := range 4 {
		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, r := range readers {
			wg.Go(func() {
				<-start
				var hosts hostResult
				if err := read(r.session, "list_hosts", &hosts); err != nil {
					t.Errorf("%s round %d list_hosts: %v", r.host, round, err)
					return
				}
				var ids []string
				for _, h := range hosts.Hosts {
					ids = append(ids, h.ID)
				}
				slices.Sort(ids)
				if !slices.Equal(ids, []string{"cloud", r.host}) || hosts.NextOffset != 0 {
					t.Errorf("%s round %d: unexpected host scope %v", r.host, round, ids)
				}
				var tasks taskResult
				if err := read(r.session, "list_tasks", &tasks); err != nil {
					t.Errorf("%s round %d list_tasks: %v", r.host, round, err)
					return
				}
				if len(tasks.Tasks) != 1 || tasks.Tasks[0].ID != r.task || tasks.Tasks[0].Detail != "echo "+r.host ||
					tasks.Tasks[0].Target != "cloud" || tasks.NextBefore != 0 {
					t.Errorf("%s round %d: expected only own task %d on shared target", r.host, round, r.task)
				}
			})
		}
		close(start)
		wg.Wait()
	}
	if s.db.Stats().InUse != 0 || s.db.history.Stats().InUse != 0 {
		t.Error("MCP reads left database connections in use")
	}
}
