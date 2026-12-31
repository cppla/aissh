package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

func TestBashAuditStartup(t *testing.T) {
	if err := exec.Command("bash", "-c", "(( BASH_VERSINFO[0] > 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] >= 4) ))").Run(); err != nil {
		t.Skip("requires a Bash with PS0, also tested in the Debian image")
	}
	for _, tc := range []struct {
		name, rc string
		tracked  bool
	}{
		{"default", "", true},
		{"nounset", "unset PS0 PROMPT_COMMAND; set -u", true},
		{"prompt-array", "PROMPT_COMMAND=('true' 'true')", true},
		{"empty-history", "HISTSIZE=0", false},
		{"zero-padded-history", "HISTSIZE=00", false},
		{"readonly-command", "readonly PROMPT_COMMAND=true", false},
		{"readonly-ps0", "readonly PS0=''", false},
		{"readonly-controls", "readonly HISTCONTROL=ignoreboth", false},
		{"history-off", "set +o history", false},
		{"literal-prompt", "shopt -u promptvars", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			must(t, os.WriteFile(filepath.Join(home, ".bashrc"), []byte("unset HISTFILE\n"+tc.rc+"\n"), 0600))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "bash", "-c", bashCommand("fixture", true))
			cmd.Env = []string{"HOME=" + home, "SHELL=/bin/bash", "TERM=dumb", "PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
			cmd.Stdin = strings.NewReader("printf '%s%s' ready ok\nfalse\nexit 0\n")
			out, err := cmd.CombinedOutput()
			must(t, err)
			data := string(out)
			const prefix = "\x1b]777;fixture;"
			ready := strings.Contains(data, prefix+"ready;bash\a")
			if !strings.Contains(data, "readyok") || strings.Contains(data, "unbound variable") || strings.Contains(data, "readonly variable") {
				t.Fatalf("shell startup failed: %q", data)
			}
			if !tc.tracked {
				if strings.Contains(data, prefix) {
					t.Fatalf("output-only shell emitted audit markers: %q", data)
				}
				return
			}
			markers := regexp.MustCompile(regexp.QuoteMeta(prefix)+"start;([^\a]*)\a").FindAllStringSubmatch(data, -1)
			if !ready || len(markers) != 3 || !strings.Contains(data, prefix+"end;1\a") {
				t.Fatalf("missing audit status, commands or exit code: %q", data)
			}
			for i, want := range []string{"printf '%s%s' ready ok", "false", "exit 0"} {
				line, err := base64.StdEncoding.DecodeString(markers[i][1])
				must(t, err)
				if got := historyLine.ReplaceAllString(string(line), ""); got != want {
					t.Errorf("command %d: got %q, want %q", i, got, want)
				}
			}
		})
	}
}

func TestCloudShellPromptBoundary(t *testing.T) {
	s := testServer(t)
	prefix := "\x1b]777;test;"
	start := prefix + "start;" + base64.StdEncoding.EncodeToString([]byte("  1  printf test")) + "\a"
	end := prefix + "end;0\a"
	color := "\x1b[31m中文\x1b[0m"
	screen := "\x1b[?1049h\x1b[Htop\x1b[?1049l\x1b[23;0;0t\x1b[?1l\x1b>"
	title := "\x1b]0;title\a\x1b]2;title\x1b\\"
	for _, tc := range []struct {
		host         Host
		output, want string
	}{
		{Host{ID: "cloud"}, "中文", "中文\r\n"},
		{Host{Workspace: &workspace{}}, "test", "test\r\n"},
		{Host{ID: "cloud"}, "ok\r\n", "ok\r\n"},
		{Host{ID: "cloud"}, "", ""},
		{Host{ID: "cloud"}, "\x1b[0m", "\x1b[0m"},
		{Host{ID: "cloud"}, "ok\r\n\x1b(B\x1b[m", "ok\r\n\x1b(B\x1b[m"},
		{Host{ID: "cloud"}, title, title},
		{Host{ID: "cloud"}, color, color + "\r\n"},
		{Host{ID: "cloud"}, screen, screen},
		{Host{ID: "cloud"}, color + screen, color + screen + "\r\n"},
		{Host{Workspace: &workspace{}}, screen + color, screen + color + "\r\n"},
		{Host{ID: "external"}, "test", "test"},
		{Host{ID: "external"}, color, color},
	} {
		for _, split := range []bool{true, false} {
			stream := streamAudit{a: s.App, h: tc.host, start: time.Now(), prefix: []byte(prefix)}
			raw := []byte(start + tc.output + end + "$ " + start + end + "$ ")
			var got []byte
			for len(raw) > 0 {
				n := len(raw)
				if split {
					n = 1
				}
				out, err := stream.feed(raw[:n])
				must(t, err)
				got = append(got, out...)
				raw = raw[n:]
			}
			if string(got) != tc.want+"$ $ " || string(stream.frame) != string(got) {
				t.Fatalf("host %s split=%t: live %q, recording %q", tc.host.ID, split, got, stream.frame)
			}
		}
	}
}

func TestTerminalUnfinishedMarkerAtEOF(t *testing.T) {
	const prefix = "\x1b]777;test;"
	stream := streamAudit{prefix: []byte(prefix)}
	out, err := stream.feed([]byte("ok" + prefix + "start;unfinished"))
	must(t, err)
	tail, err := stream.feed(nil)
	must(t, err)
	if string(out) != "ok" || len(tail) != 0 || string(stream.frame) != "ok" || len(stream.carry) != 0 {
		t.Fatalf("unfinished marker leaked: live %q, tail %q, recording %q", out, tail, stream.frame)
	}
}

func TestTerminalSSHExitAudit(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		code        int
		tail        string
	}{
		{"clean", "success", 0, ""},
		{"nonzero", "failed", 7, ""},
		{"no-status", "interrupted", -1, ""},
		{"trailing-escape", "success", 0, "\x1b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			s.setup()
			h, _ := sshFixtureWithPTY(t, func(ch ssh.Channel, cmd string) {
				// Model the final Bash command: no prompt marker follows it.
				tag := regexp.MustCompile("777;([A-Za-z0-9_-]+);ready;bash").FindStringSubmatch(cmd)
				if len(tag) != 2 {
					return
				}
				mark := "\x1b]777;" + tag[1] + ";"
				contents := base64.StdEncoding.EncodeToString([]byte("    1  exit"))
				fmt.Fprint(ch, mark+"ready;bash\a"+mark+"start;"+contents+"\aexit\r\n"+tc.tail)
				if tc.code >= 0 {
					ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{uint32(tc.code)}))
				}
			})
			h.ID = "cloud"
			s.cloud = &h
			web := httptest.NewServer(s.handler)
			defer web.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(web.URL, "http")+"/api/terminal/cloud", &websocket.DialOptions{
				HTTPHeader: http.Header{"Origin": {web.URL}, "Cookie": {s.cookie.Name + "=" + s.cookie.Value}},
			})
			must(t, err)
			defer conn.CloseNow()
			var output string
			for {
				kind, b, err := conn.Read(ctx)
				if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
					break
				}
				must(t, err)
				if kind == websocket.MessageBinary {
					output += string(b)
				}
			}
			if output != "exit\r\n"+tc.tail {
				t.Fatalf("unexpected PTY content %q", output)
			}
			for _, kind := range []string{"command", "terminal"} {
				events, err := s.events(t.Context(), Actor{Admin: true}, kind, "", "", "", 0)
				must(t, err)
				if len(events) != 1 {
					t.Fatalf("expected one %s event, got %d", kind, len(events))
				}
				v := events[0]
				if kind == "terminal" {
					var frames []struct{ Data []byte }
					must(t, json.Unmarshal(s.call("GET", fmt.Sprintf("recordings/%d", v.ID), nil, "", 200), &frames))
					var replay string
					for _, frame := range frames {
						replay += string(frame.Data)
					}
					if replay != output {
						t.Fatalf("recording %q, live %q", replay, output)
					}
				}
				if v.State != tc.state || (tc.code < 0) != (v.Code == nil) || v.Code != nil && *v.Code != tc.code {
					t.Fatalf("wrong %s exit result: %+v", kind, v)
				}
			}
		})
	}
}

func TestBrowserDisconnectDuringSSHHandshake(t *testing.T) {
	for _, normal := range []bool{true, false} {
		t.Run(fmt.Sprintf("normal=%v", normal), func(t *testing.T) {
			s := testServer(t)
			s.setup()
			// The local fixture accepts TCP but does not send an SSH banner.
			l, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			must(t, err)
			defer l.Close()
			must(t, l.SetDeadline(time.Now().Add(5*time.Second)))
			s.cloud = &Host{ID: "cloud", Address: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port,
				User: "tester", Auth: "password", secret: credential{Secret: "fixture"}}
			web := httptest.NewServer(s.handler)
			defer web.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(web.URL, "http")+"/api/terminal/cloud", &websocket.DialOptions{
				HTTPHeader: http.Header{"Origin": {web.URL}, "Cookie": {s.cookie.Name + "=" + s.cookie.Value}},
			})
			must(t, err)
			defer ws.CloseNow()
			peer, err := l.Accept()
			must(t, err)
			defer peer.Close()
			must(t, peer.SetReadDeadline(time.Now().Add(2*time.Second)))
			reader := bufio.NewReader(peer)
			_, err = reader.ReadString('\n')
			must(t, err)
			closed := make(chan error, 1)
			go func() {
				if normal {
					closed <- ws.Close(websocket.StatusNormalClosure, "close tab")
				} else {
					closed <- ws.CloseNow()
				}
			}()
			if _, err := reader.ReadByte(); err != io.EOF {
				t.Fatalf("SSH connection outlived browser during handshake: %v", err)
			}
			must(t, <-closed)
			s.jobs.Wait()
			want := "interrupted"
			if normal {
				want = "canceled"
			}
			for _, kind := range []string{"ssh", "terminal"} {
				rows, err := s.events(t.Context(), Actor{Admin: true}, kind, "", "", "", 0)
				must(t, err)
				if len(rows) != 1 || rows[0].State != want || rows[0].Code != nil {
					t.Fatalf("%s during connect, want %s, got %+v", kind, want, rows)
				}
			}
		})
	}
}

func TestBrowserDisconnectAudit(t *testing.T) {
	for _, deliberate := range []bool{true, false} {
		t.Run(fmt.Sprintf("normal=%t", deliberate), func(t *testing.T) {
			s := testServer(t)
			s.setup()
			host, _ := sshFixtureWithPTY(t, func(ch ssh.Channel, cmd string) {
				var input [1]byte
				_, _ = ch.Read(input[:])
			})
			host.ID = "cloud"
			s.cloud = &host
			web := httptest.NewServer(s.handler)
			defer web.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(web.URL, "http")+"/api/terminal/cloud", &websocket.DialOptions{
				HTTPHeader: http.Header{"Origin": {web.URL}, "Cookie": {s.cookie.Name + "=" + s.cookie.Value}},
			})
			must(t, err)
			defer conn.CloseNow()
			_, body, err := conn.Read(ctx)
			must(t, err)
			var response struct{ State string }
			must(t, json.Unmarshal(body, &response))
			if response.State != "open" {
				t.Fatal("test shell did not open")
			}
			expected := "interrupted"
			if deliberate {
				expected = "success"
				must(t, conn.Close(websocket.StatusNormalClosure, "user closed tab"))
			} else {
				must(t, conn.CloseNow())
			}
			s.jobs.Wait()
			events, err := s.events(t.Context(), Actor{Admin: true}, "terminal", "", "", "", 0)
			must(t, err)
			if len(events) != 1 || events[0].State != expected {
				t.Fatalf("expected %s for normal=%t, got %+v", expected, deliberate, events)
			}
		})
	}
}
