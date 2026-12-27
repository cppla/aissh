package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

func TestMatchesEcho(t *testing.T) {
	data := []byte("sample")
	for _, reply := range []icmp.Type{ipv4.ICMPTypeEchoReply, ipv6.ICMPTypeEchoReply} {
		msg := icmp.Message{Type: reply, Body: &icmp.Echo{ID: 42, Seq: 1, Data: data}}
		packet, err := msg.Marshal(nil)
		must(t, err)
		if !matchesEcho(reply, packet, data) || matchesEcho(reply, packet, []byte("stale")) ||
			matchesEcho(reply, packet[:3], data) {
			t.Fatalf("incorrect echo matching for %v", reply)
		}
		msg.Body = &icmp.Echo{ID: 42, Seq: 2, Data: data}
		packet, err = msg.Marshal(nil)
		must(t, err)
		if matchesEcho(reply, packet, data) {
			t.Fatalf("accepted a different echo sequence for %v", reply)
		}
	}
}

func TestTerminalLatency(t *testing.T) {
	for _, target := range []string{"remote", "cloud"} {
		t.Run(target, func(t *testing.T) {
			s := testServer(t)
			s.setup()
			h, _ := sshFixtureWithPTY(t, func(ch ssh.Channel, _ string) {
				// Echo two bytes, leaving the session open until the second byte.
				if _, err := io.CopyN(ch, ch, 2); err == nil {
					ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
				}
			})
			want := 1
			if target == "cloud" {
				h.ID = "cloud"
				s.cloud = &h
				want = 0
			} else {
				in := struct {
					Host
					Secret string
				}{h, h.secret.Secret}
				must(t, json.Unmarshal(s.call("POST", "hosts", in, "", 200), &h))
			}
			web := httptest.NewServer(s.handler)
			defer web.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, web.URL+"/api/terminal/"+h.ID, &websocket.DialOptions{
				HTTPHeader: http.Header{"Origin": {web.URL}, "Cookie": {s.cookie.Name + "=" + s.cookie.Value}},
			})
			must(t, err)
			defer conn.CloseNow()
			var id, output string
			samples := 0
			for {
				kind, b, err := conn.Read(ctx)
				if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
					break
				}
				must(t, err)
				if kind == websocket.MessageBinary {
					output += string(b)
				} else {
					var msg struct {
						State, Message string
						MS             json.RawMessage
					}
					must(t, json.Unmarshal(b, &msg))
					switch msg.State {
					case "open":
						id = msg.Message
						// A burst must not cause a burst of network requests.
						for range 3 {
							must(t, conn.Write(ctx, websocket.MessageText, []byte(`{"latency":true}`)))
						}
						must(t, conn.Write(ctx, websocket.MessageBinary, []byte("a")))
					case "latency":
						samples++
						// A restricted CI host can return null, never a fake zero.
						var ms *int64
						must(t, json.Unmarshal(msg.MS, &ms))
						if ms != nil && *ms < 0 {
							t.Fatalf("negative latency: %d", *ms)
						}
					case "closed":
					default:
						t.Fatalf("unexpected terminal message: %s", b)
					}
				}
				if samples == want && output == "a" {
					must(t, conn.Write(ctx, websocket.MessageBinary, []byte("b")))
				}
			}
			if samples != want || output != "ab" {
				t.Fatalf("got %d measurements and PTY output %q", samples, output)
			}
			var frames []struct{ Data []byte }
			must(t, json.Unmarshal(s.call("GET", "recordings/"+id, nil, "", 200), &frames))
			var replay strings.Builder
			for _, frame := range frames {
				replay.Write(frame.Data)
			}
			if replay.String() != output {
				t.Fatalf("latency leaked into session recording: %q", replay.String())
			}
		})
	}
}
