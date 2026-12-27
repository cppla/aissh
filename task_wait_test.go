package main

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestCommandWaitAndRetry(t *testing.T) {
	s := testServer(t)
	s.setup()
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	h, calls := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, command string) {
		if command == "slow" {
			close(started)
			<-release
		}
		io.WriteString(ch, command+" result\n")
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
	})
	h.ID = "cloud"
	s.cloud = &h
	api := httptest.NewServer(s.handler)
	defer api.Close()
	defer unblock()
	p := profile{URL: api.URL, Token: s.grant(h.ID, true).Token, via: "CLI"}
	spec := TaskSpec{Target: h.ID, Command: "slow", RequestID: "one"}
	var slow taskPage
	var runErr error
	begin := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		slow, runErr = p.run(t.Context(), spec)
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not start")
	}
	// Neither a retry nor another command should queue behind the waiter.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	retry := spec
	retry.NoWait = true
	ack, err := p.run(ctx, retry)
	must(t, err)
	if ack.State != "running" || ack.ID <= 0 || ack.Output != "" {
		t.Fatalf("no-wait retry: %+v", ack)
	}
	quick, err := p.run(ctx, TaskSpec{Target: h.ID, Command: "short"})
	must(t, err)
	if quick.ID == ack.ID || quick.State != "success" || quick.Code == nil || *quick.Code != 0 || quick.Output != "short result\n" || quick.IP != "" {
		t.Fatalf("missing inline result: %+v", quick)
	}
	<-done
	must(t, runErr)
	if time.Since(begin) < 2800*time.Millisecond || slow.ID != ack.ID || slow.State != "running" || slow.Code != nil {
		t.Fatalf("incorrect fallback: %+v", slow)
	}
	unblock()
	s.jobs.Wait()
	final, err := p.run(t.Context(), spec)
	must(t, err)
	if final.ID != ack.ID || final.State != "success" || final.Output != "slow result\n" || calls.Load() != 2 {
		t.Fatal("waiting timed out, canceled, or repeated a command")
	}
}

func TestWaitingCommandRetainsServerOwnership(t *testing.T) {
	for _, action := range []string{"disconnect", "revoke"} {
		t.Run(action, func(t *testing.T) {
			s := testServer(t)
			s.setup()
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			h, calls := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, _ string) {
				close(started)
				<-release
				io.WriteString(ch, "completed")
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
			})
			h.ID = "cloud"
			s.cloud = &h
			api := httptest.NewServer(s.handler)
			defer api.Close()
			defer unblock()
			g := s.grant(h.ID, true)
			p := profile{URL: api.URL, Token: g.Token, via: "MCP"}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			spec := TaskSpec{Target: h.ID, Command: "fixture", RequestID: "original"}
			var got taskPage
			var err error
			done := make(chan struct{})
			go func() {
				defer close(done)
				got, err = p.run(ctx, spec)
			}()
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("worker did not start")
			}
			if action == "revoke" {
				s.call("DELETE", "tokens/"+g.ID, object{}, "", 200)
				unblock()
			} else {
				cancel()
			}
			<-done
			if err == nil || got.Output != "" || strings.Contains(err.Error(), "completed") {
				t.Fatal("lost access but received a result")
			}
			unblock()
			s.jobs.Wait()
			var state string
			must(t, s.db.QueryRow("SELECT state FROM events WHERE nonce=?", spec.RequestID).Scan(&state))
			if state != "success" || calls.Load() != 1 {
				t.Fatalf("server job did not complete exactly once: %s", state)
			}
		})
	}
}
