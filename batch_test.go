package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

func TestBatchEndpoint(t *testing.T) {
	for _, pair := range [][2]string{
		{"db.Example.NET.", "db.example.net"},
		{"2001:db8::1", "2001:0DB8:0000:0000:0000:0000:0000:0001"},
		{"::ffff:192.0.2.1", "192.0.2.1"},
	} {
		a := Host{Address: pair[0], User: "ops", Port: 22}
		b := Host{Address: pair[1], User: "ops", Port: 22}
		if batchEndpoint(a) != batchEndpoint(b) {
			t.Fatalf("duplicate destination across %q", pair)
		}
		b.Port++
		if batchEndpoint(a) == batchEndpoint(b) {
			t.Fatal("different ports considered identical")
		}
	}
}

func TestBatchProbeInvalidation(t *testing.T) {
	for _, event := range []string{"timeout", "typed", "new prompt", "canceled"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				login := &session{ctx: ctx}
				login.terminals.Store(int64(7), connectedTerminal{"db", "conn", ctx})
				var gate shellGate
				gate.prompt()
				req := terminalSend{
					batchTarget: batchTarget{Connection: "conn", Target: "db", Terminal: 7},
					Prompt:      gate.current(), Command: "pwd",
				}
				var input bytes.Buffer
				results := make(chan string, 1)
				go func() {
					msg, err := (&App{}).sendTerminalLine(ctx, login, &gate, &input, "test", 7, req)
					if err != nil {
						t.Error(err)
					}
					results <- msg
				}()
				synctest.Wait()
				switch event {
				case "typed":
					gate.reset()
				case "new prompt":
					gate.prompt()
				case "canceled":
					cancel()
				}
				if msg := <-results; msg == "" {
					t.Fatal("missing refusal for an unconfirmed prompt")
				}
				gate.answer(true) // late response cannot revive a consumed ticket
				if input.String() != "\x1b[777;test~" || gate.begin(req.Prompt) != nil {
					t.Fatal("a stale ticket allowed command bytes or a retry")
				}
				if event == "new prompt" && gate.current() == "" {
					t.Fatal("cleanup discarded a fresh prompt")
				}
			})
		})
	}
}

func enrollBatchHost(t *testing.T, s *testApp, host Host, name string) hostRecord {
	t.Helper()
	host.Name = name
	var saved hostRecord
	must(t, json.Unmarshal(s.call("POST", "hosts", struct {
		Host
		Secret string
	}{host, host.secret.Secret}, "", 200), &saved))
	return saved
}

func TestBackgroundBatch(t *testing.T) {
	s := testServer(t)
	s.setup()
	login := s.sessions[digest(s.cookie.Value)]
	var runs atomic.Int32
	var targets []batchTarget
	for i, name := range []string{"west", "east"} {
		h, _ := sshFixtureWithHandlers(t, nil, func(ch ssh.Channel, cmd string) {
			runs.Add(1)
			fmt.Fprintln(ch, name)
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{uint32(i)}))
		})
		host := enrollBatchHost(t, s, h, name)
		target := batchTarget{randomID(18), host.ID, int64(i + 100), name, host.Revision}
		login.terminals.Store(target.Terminal, connectedTerminal{host.ID, target.Connection, login.ctx})
		targets = append(targets, target)
	}
	in := batchRequest{randomID(18), "echo token=fixture-value", 60, targets}
	url := "batches/" + in.RequestID
	token := s.grant(targets[0].Target, true).Token
	s.call("POST", "batches", in, token, 403)
	s.call("GET", url, nil, token, 403)
	s.call("GET", url, nil, "", 404)
	for _, change := range []func(*batchTarget){
		func(v *batchTarget) { v.Terminal++ },
		func(v *batchTarget) { v.Connection = randomID(18) },
		func(v *batchTarget) { v.Terminal = targets[0].Terminal },
		func(v *batchTarget) { v.Name = "changed" },
		func(v *batchTarget) { v.Revision = "" },
		func(v *batchTarget) { v.Target = "cloud" },
		func(v *batchTarget) { *v = targets[0] },
	} {
		modified := in
		modified.Targets = append([]batchTarget(nil), targets...)
		change(&modified.Targets[1])
		s.call("POST", "batches", modified, "", 409)
	}
	for _, cmd := range []string{"", "echo ••••••", "one\rdate", "a\u202eb", strings.Repeat("x", 16385)} {
		unsafe := in
		unsafe.Command = cmd
		s.call("POST", "batches", unsafe, "", 400)
	}
	empty := in
	empty.Targets = nil
	s.call("POST", "batches", empty, "", 400)
	empty.Targets = make([]batchTarget, 17)
	s.call("POST", "batches", empty, "", 400)
	s.call("GET", url, nil, "", 404)
	var n int
	must(t, s.db.QueryRow("SELECT count(*) FROM events WHERE kind='task'").Scan(&n))
	if n != 0 || runs.Load() != 0 {
		t.Fatal("invalid selection partially submitted")
	}

	// Losing the whole receipt is safe, even after workers finish, clear
	// their encrypted inputs, and the originating tabs disconnect.
	var first, second []Event
	must(t, json.Unmarshal(s.call("POST", "batches", in, "", 200), &first))
	s.jobs.Wait()
	login.terminals.Delete(targets[0].Terminal)
	got := s.call("GET", url, nil, "", 200)
	if !bytes.Equal(got, s.call("POST", "batches", in, "", 200)) || bytes.Contains(got, []byte("fixture-value")) {
		t.Fatal("receipt mismatch or unredacted data")
	}
	must(t, json.Unmarshal(got, &second))
	if len(first) != 2 || len(second) != 2 || runs.Load() != 2 {
		t.Fatal("missing task or repeated execution")
	}
	for i, t2 := range targets {
		v, err := s.getEvent(t.Context(), Actor{Admin: true}, first[i].ID, true)
		must(t, err)
		if first[i].ID != second[i].ID || v.State != []string{"success", "failed"}[i] ||
			v.Target != t2.Target || v.Kind != "task" || v.Owner != "admin" || v.Source != "Web" ||
			v.Output != t2.Name+"\n" || v.Code == nil || *v.Code != i || v.Detail != "echo token=••••••" {
			t.Fatal("wrong receipt, output or audit metadata")
		}
	}
	for _, change := range []func(*batchRequest){
		func(req *batchRequest) { req.Timeout++ },
		func(req *batchRequest) { req.Command = "echo token=other-value" },
		func(req *batchRequest) { req.Targets = targets[:1] },
		func(req *batchRequest) { req.Targets = []batchTarget{targets[1], targets[0]} },
	} {
		conflict := in
		change(&conflict)
		s.call("POST", "batches", conflict, "", 409)
	}
	s.call("GET", url, nil, token, 403)
	if runs.Load() != 2 {
		t.Fatal("retry submitted a new command")
	}
}

func TestBatchTerminalGate(t *testing.T) {
	s := testServer(t)
	s.setup()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Simulate the Bash markers on an actual SSH + WebSocket connection.
	// Capture every byte crossing the PTY. A rejected send may not enqueue
	// its command for the next prompt, even if that prompt arrives late.
	bytesSeen := make(chan string, 1)
	h, _ := sshFixtureWithPTY(t, func(ch ssh.Channel, setup string) {
		match := regexp.MustCompile("777;([A-Za-z0-9_-]+);ready;bash").FindStringSubmatch(setup)
		if len(match) != 2 {
			return
		}
		tag := match[1]
		mark := func(s string) { fmt.Fprint(ch, "\x1b]777;"+tag+";"+s+"\a") }
		var seen bytes.Buffer
		defer func() { bytesSeen <- seen.String() }()
		read := func(want string) bool {
			data := make([]byte, len(want))
			_, e := io.ReadFull(ch, data)
			seen.Write(data)
			return e == nil && string(data) == want
		}
		probe := "\x1b[777;" + tag + "~"
		mark("ready;bash")
		mark("prompt;bash")
		if !read(probe) {
			return
		}
		mark("check;busy")
		if !read("\r") {
			return
		}
		mark("end;0")
		mark("prompt;bash")
		if !read(probe) {
			return
		}
		mark("check;empty")
		if !read("pwd\r") {
			return
		}
		mark("start;" + base64.StdEncoding.EncodeToString([]byte("  1  pwd")))
		fmt.Fprint(ch, "/example\r\n")
		mark("end;0")
		mark("prompt;bash")
		if !read("z") {
			return
		}
		if !read("\r") {
			return
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
	})
	host := enrollBatchHost(t, s, h, "gate")
	server := httptest.NewServer(s.handler)
	defer server.Close()
	ws, _, err := websocket.Dial(ctx, server.URL+"/api/terminal/"+host.ID, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {server.URL}, "Cookie": {s.cookie.Name + "=" + s.cookie.Value}},
	})
	must(t, err)
	defer ws.CloseNow()
	var output bytes.Buffer
	var connection, earlyPrompt string
	receive := func(want string) string {
		t.Helper()
		if want == "prompt" && earlyPrompt != "" {
			ticket := earlyPrompt
			earlyPrompt = ""
			return ticket
		}
		for {
			kind, b, err := ws.Read(ctx)
			must(t, err)
			if kind == websocket.MessageBinary {
				output.Write(b)
				continue
			}
			var reply struct{ State, Message, Connection string }
			must(t, json.Unmarshal(b, &reply))
			if reply.State == "open" {
				connection = reply.Connection
			}
			// The SSH reader can publish the next prompt before the
			// input writer has acknowledged the preceding send.
			if reply.State == "prompt" && want != "prompt" {
				earlyPrompt = reply.Message
			}
			if reply.State == want && (want != "prompt" || reply.Message != "") {
				return reply.Message
			}
			if reply.State == "error" || reply.State == "closed" {
				t.Fatal("unexpected terminal close", reply.Message)
			}
		}
	}
	id, err := strconv.ParseInt(receive("open"), 10, 64)
	must(t, err)
	target := batchTarget{connection, host.ID, id, host.Name, host.Revision}
	first := receive("prompt")
	send := func(ticket, line string, allow bool) {
		t.Helper()
		msg := terminalSend{target, ticket, line}
		must(t, ws.Write(ctx, websocket.MessageText, jsonBytes(object{"batch": msg})))
		if success := receive("batch") == ""; success != allow {
			t.Fatalf("unexpected dispatch: success=%t", success)
		}
	}
	for _, line := range []string{"one\ntwo", "echo\tfoo", "!!", "echo \x1b", "••••••", "cat \u202e"} {
		send(first, line, false)
	}
	send("other", "whoami", false)
	send(first, "busy", false)
	send(first, "stale", false)
	must(t, ws.Write(ctx, websocket.MessageBinary, []byte("\r")))
	second := receive("prompt")
	if first == second {
		t.Fatal("ticket reused")
	}
	send(first, "stale", false)
	send(second, "pwd", true)
	third := receive("prompt")
	send(second, "pwd", false)
	must(t, ws.Write(ctx, websocket.MessageBinary, []byte("z")))
	send(third, "partial", false)
	must(t, ws.Write(ctx, websocket.MessageBinary, []byte("\r")))
	receive("closed")
	if seen := <-bytesSeen; !strings.HasSuffix(seen, "~pwd\rz\r") || strings.Count(seen, "\x1b[777;") != 2 || output.String() != "/example\r\n" {
		t.Fatalf("unexpected PTY stream %q or output %q", seen, output.String())
	}
	cmds, err := s.events(t.Context(), Actor{Admin: true}, "command", "", "", "", 0)
	must(t, err)
	if len(cmds) != 1 || cmds[0].Parent != id || cmds[0].Target != host.ID || cmds[0].Detail != "pwd" || cmds[0].State != "success" {
		t.Fatal("expected exactly one audited command in its own terminal")
	}
	s.call("POST", "batches", batchRequest{randomID(18), "id", 60, []batchTarget{target}}, "", 409)
}
