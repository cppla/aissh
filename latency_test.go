package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

type heartbeatConn struct {
	ssh.Conn
	requests int
	reply    chan error
}

func (c *heartbeatConn) SendRequest(string, bool, []byte) (bool, []byte, error) {
	c.requests++
	return false, nil, <-c.reply
}

func TestSSHHeartbeatRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := &heartbeatConn{reply: make(chan error, 1)}
		defer close(conn.reply)
		client := &ssh.Client{Conn: conn}
		samples := make(chan latencySample, 4)
		var probe sshLatencyProbe
		start := func(id uint64) {
			probe.start(t.Context(), client, id, samples)
			synctest.Wait()
		}
		start(1)
		time.Sleep(5 * time.Second)
		start(2)
		if conn.requests != 1 || len(samples) != 1 || <-samples != (latencySample{probe: 1}) {
			t.Fatal("a stalled heartbeat must time out once without queuing another request")
		}
		conn.reply <- nil
		synctest.Wait()
		if len(samples) != 0 {
			t.Fatal("a late SSH reply published a stale sample")
		}

		time.Sleep(5 * time.Second)
		start(3)
		time.Sleep(37 * time.Millisecond)
		conn.reply <- nil
		synctest.Wait()
		if conn.requests != 2 || len(samples) != 1 {
			t.Fatal("heartbeat did not resume after the late reply")
		}
		if got := <-samples; got.probe != 3 || got.ms == nil || *got.ms != 37 {
			t.Fatal("measurement must cover only the new round trip")
		}
		time.Sleep(5 * time.Second)
		start(4)
		conn.reply <- io.EOF
		synctest.Wait()
		if len(samples) != 1 || <-samples != (latencySample{probe: 4}) {
			t.Fatal("an SSH transport error must not yield a round trip")
		}
	})
}

func TestTerminalLatency(t *testing.T) {
	for _, target := range []string{"accepted", "rejected", "no-reply", "cloud"} {
		t.Run(target, func(t *testing.T) {
			s := testServer(t)
			s.setup()
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()

			// Observe the global request stream separately for each SSH login.
			streams := make(chan (<-chan *ssh.Request), 2)
			h, logins := sshFixtureWithRequests(t, func(ch ssh.Channel, _ string) {
				if _, err := io.CopyN(ch, ch, 2); err == nil {
					ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
				}
			}, nil, nil, func(in <-chan *ssh.Request) {
				select {
				case streams <- in:
				case <-ctx.Done():
				}
			})
			stream := func() <-chan *ssh.Request {
				t.Helper()
				select {
				case in := <-streams:
					return in
				case <-ctx.Done():
					t.Fatal("missing SSH connection")
					return nil
				}
			}
			closed := func(in <-chan *ssh.Request) {
				t.Helper()
				select {
				case req, ok := <-in:
					if ok {
						t.Fatalf("unexpected global request %q", req.Type)
					}
				case <-ctx.Done():
					t.Fatal("SSH connection did not close")
				}
			}
			if target == "cloud" {
				h.ID = "cloud"
				s.cloud = &h
			} else {
				in := struct {
					Host
					Secret string
				}{h, h.secret.Secret}
				must(t, json.Unmarshal(s.call("POST", "hosts", in, "", 200), &h))
				closed(stream()) // Host enrollment has its own short-lived login.
			}
			before := logins.Load()
			web := httptest.NewServer(s.handler)
			defer web.Close()
			conn, _, err := websocket.Dial(ctx, web.URL+"/api/terminal/"+h.ID, &websocket.DialOptions{
				HTTPHeader: http.Header{"Origin": {web.URL}, "Cookie": {s.cookie.Name + "=" + s.cookie.Value}},
			})
			must(t, err)
			defer conn.CloseNow()
			read := func(want websocket.MessageType) []byte {
				t.Helper()
				kind, data, err := conn.Read(ctx)
				must(t, err)
				if kind != want {
					t.Fatalf("unexpected terminal frame %q", data)
				}
				return data
			}
			var opened struct{ State, Message string }
			must(t, json.Unmarshal(read(websocket.MessageText), &opened))
			if opened.State != "open" || opened.Message == "" {
				t.Fatalf("terminal did not open: %+v", opened)
			}
			requests := stream()
			probe := func() { must(t, conn.Write(ctx, websocket.MessageText, []byte(`{"latency":true,"probe":17}`))) }
			start := time.Now()
			for range 3 {
				probe()
			}
			var req *ssh.Request
			if target != "cloud" {
				select {
				case req = <-requests:
					if req == nil || req.Type != "keepalive@openssh.com" || !req.WantReply || len(req.Payload) != 0 {
						t.Fatal("expected an empty keepalive@openssh.com global request with WantReply")
					}
				case <-ctx.Done():
					t.Fatal("no SSH heartbeat on the terminal connection")
				}
			}

			// Withhold the SSH reply until the keystroke has made a full round trip.
			echo := func(key string) {
				t.Helper()
				must(t, conn.Write(ctx, websocket.MessageBinary, []byte(key)))
				if got := string(read(websocket.MessageBinary)); got != key {
					t.Fatalf("PTY echoed %q, want %q", got, key)
				}
			}
			echo("a")
			if req != nil {
				if target != "no-reply" {
					must(t, req.Reply(target == "accepted", nil))
				}
				var sample struct {
					State string
					Probe uint64
					MS    json.RawMessage
				}
				must(t, json.Unmarshal(read(websocket.MessageText), &sample))
				if sample.State != "latency" || sample.Probe != 17 {
					t.Fatalf("unexpected heartbeat response %+v", sample)
				}
				var ms *int64
				must(t, json.Unmarshal(sample.MS, &ms))
				if target == "no-reply" {
					if elapsed := time.Since(start); ms != nil || elapsed < 1500*time.Millisecond || elapsed > 4*time.Second {
						t.Fatalf("expected null after about two seconds, got %s after %v", sample.MS, elapsed)
					}
				} else if ms == nil || *ms < 0 {
					t.Fatalf("SSH reply must yield a nonnegative RTT, got %s", sample.MS)
				}
				probe() // A completed sample must not reset the rate limit.
			}
			echo("b")
			var end struct{ State string }
			must(t, json.Unmarshal(read(websocket.MessageText), &end))
			_, _, err = conn.Read(ctx)
			if end.State != "closed" || websocket.CloseStatus(err) != websocket.StatusNormalClosure {
				t.Fatalf("terminal did not close normally: %s, %v", end.State, err)
			}
			closed(requests)
			if got := logins.Load() - before; got != 1 {
				t.Fatalf("expected a single SSH login for the terminal, got %d", got)
			}
			var frames []struct{ Data []byte }
			must(t, json.Unmarshal(s.call("GET", "recordings/"+opened.Message, nil, "", 200), &frames))
			var replay strings.Builder
			for _, frame := range frames {
				replay.Write(frame.Data)
			}
			if replay.String() != "ab" {
				t.Fatalf("unexpected session recording: %q", replay.String())
			}
		})
	}
}
