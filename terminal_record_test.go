package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTerminalCommandAuditSequence(t *testing.T) {
	s := testServer(t)
	u := Actor{ID: "admin", Admin: true, Source: "Web"}
	h := Host{ID: "fixture"}
	id, err := s.event(u, "terminal", h, "session", "running", 0)
	must(t, err)
	const prefix = "\x1b]777;fixture;"
	a := streamAudit{a: s.App, u: u, h: h, id: id, prefix: []byte(prefix)}
	start := func(line string) string {
		return prefix + "start;" + base64.StdEncoding.EncodeToString([]byte(line)) + "\a"
	}
	ready := prefix + "ready;bash\a"
	raw := ready + ready + prefix + "end;0\a" + start("    8  echo 一") +
		prefix + "end;invalid\a" + prefix + "start;!\a" + start("   9   ") +
		start("   10* echo token=fixture-value") + prefix + "end;23\a" + prefix + "end;0\a"
	out, err := a.feed([]byte(raw))
	must(t, err)
	if len(out) != 0 || !a.tracked || a.current != 0 {
		t.Fatalf("unexpected stream state: output %q, tracked %v, active %d", out, a.tracked, a.current)
	}
	session, err := s.getEvent(t.Context(), u, id, false)
	must(t, err)
	if strings.Count(session.Detail, "Bash") != 1 {
		t.Fatalf("duplicate or missing shell annotation: %q", session.Detail)
	}
	commands, err := s.events(t.Context(), u, "command", "", "", "", 0)
	must(t, err)
	if len(commands) != 2 {
		t.Fatalf("expected two commands, got %+v", commands)
	}
	for _, c := range commands {
		if c.Parent != id || c.Target != h.ID || c.Owner != u.ID {
			t.Fatalf("lost session metadata: %+v", c)
		}
	}
	if c := commands[1]; c.Detail != "echo 一" || c.State != "interrupted" || c.Code != nil {
		t.Fatalf("command missing its end marker: %+v", c)
	}
	if c := commands[0]; c.Detail != "echo token=••••••" || c.State != "failed" || c.Code == nil || *c.Code != 23 {
		t.Fatalf("unexpected completed command: %+v", c)
	}
}

func TestLongBashHistoryAcrossPackets(t *testing.T) {
	const prefix = "\x1b]777;long;"
	marker := func(cmd string) string {
		return prefix + "start;" + base64.StdEncoding.EncodeToString([]byte("  27  "+cmd)) + "\a"
	}
	for _, size := range []int{100 << 10, 256 << 10, 300 << 10} {
		for _, split := range []int{32768, 1 << 20} {
			s := testServer(t)
			u := Actor{ID: "admin", Admin: true}
			a := streamAudit{a: s.App, u: u, id: 42, prefix: []byte(prefix)}
			cmd := strings.Repeat("x", size)
			raw := []byte("ok" + marker(cmd) + "one" + prefix + "end;7\a" +
				marker("pwd") + "two" + prefix + "end;0\a")
			var live bytes.Buffer
			for len(raw) > 0 {
				n := min(len(raw), split)
				out, err := a.feed(raw[:n])
				must(t, err)
				live.Write(out)
				raw = raw[n:]
			}
			if live.String() != "okonetwo" || string(a.frame) != live.String() {
				t.Fatalf("marker appeared in terminal or replay, command %d, chunk %d, output %d", size, split, live.Len())
			}
			events, err := s.events(t.Context(), u, "command", "", "", "", 0)
			must(t, err)
			if len(events) != 2 || events[0].Detail != "pwd" || events[0].State != "success" ||
				events[1].Code == nil || *events[1].Code != 7 || events[1].Parent != 42 {
				t.Fatalf("lost command or status for %d bytes in chunks of %d", size, split)
			}
			if size <= 256<<10 && events[1].Detail != cmd || size > 256<<10 && !strings.Contains(events[1].Detail, "已省略") {
				t.Fatalf("wrong command detail for %d bytes in chunks of %d", size, split)
			}
		}
	}
}

func TestTerminalRecordingLimit(t *testing.T) {
	const limit = 8 << 20
	for _, tc := range []struct {
		name, first string
		truncated   bool
	}{
		{"exact", "abc", false},
		{"overflow", "abcd", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Model previously flushed frames, leaving three bytes for this one.
			a := streamAudit{prefix: []byte("\x1b]777;fixture;"), total: limit - 3}
			check := func(chunk string, truncated bool) {
				t.Helper()
				out, err := a.feed([]byte(chunk))
				must(t, err)
				if string(out) != chunk {
					t.Fatalf("live output %q, want %q", out, chunk)
				}
				if a.total != limit || string(a.frame) != "abc" || a.truncated != truncated {
					t.Fatalf("after %q: total %d, frame %q, truncated %v", chunk, a.total, a.frame, a.truncated)
				}
			}
			check(tc.first, tc.truncated)
			check("\xff", true)
			check("more", true)
		})
	}
}

func TestTerminalRecordingReadback(t *testing.T) {
	s := testServer(t)
	const path = "recordings/41"
	s.call("GET", path, nil, "", 401)
	s.call("GET", path+"?offset=1", nil, "", 401)
	s.setup()
	if got := bytes.TrimSpace(s.call("GET", path, nil, "", 200)); !bytes.Equal(got, []byte("[]")) {
		t.Fatalf("empty playback: %s", got)
	}
	// Cross the automatic flush threshold, then explicitly flush the tail.
	first := append(bytes.Repeat([]byte("x"), 32<<10), []byte("\x1b[32m中文\x00\xff")...)
	last := []byte("\x1b[0m\r\n")
	a := streamAudit{a: s.App, id: 41, start: time.Now().Add(-time.Second), prefix: []byte("\x1b]777;fixture;")}
	_, err := a.feed(first)
	must(t, err)
	other := streamAudit{a: s.App, id: 42, start: time.Now(), frame: []byte("other session")}
	must(t, other.flush())
	_, err = a.feed(last)
	must(t, err)
	must(t, a.flush())
	must(t, a.flush())
	var frames []struct {
		MS   int64  `json:"ms"`
		Data []byte `json:"data"`
	}
	must(t, json.Unmarshal(s.call("GET", path, nil, "", 200), &frames))
	if len(frames) != 2 {
		t.Fatalf("got %d playback frames, want 2", len(frames))
	}
	if !bytes.Equal(frames[0].Data, first) || !bytes.Equal(frames[1].Data, last) {
		t.Fatal("playback changed the order or contents of binary frames")
	}
	if frames[0].MS < 1000 || frames[1].MS < frames[0].MS {
		t.Fatalf("unexpected frame times: %d, %d", frames[0].MS, frames[1].MS)
	}
	// Offsets count frames in this session only, even when another session
	// wrote a frame between two flushes.
	lastMS := frames[1].MS
	must(t, json.Unmarshal(s.call("GET", path+"?offset=1", nil, "", 200), &frames))
	if len(frames) != 1 || frames[0].MS != lastMS || !bytes.Equal(frames[0].Data, last) {
		t.Fatal("the final read did not return just the new frame")
	}
	if got := bytes.TrimSpace(s.call("GET", path+"?offset=2", nil, "", 200)); !bytes.Equal(got, []byte("[]")) {
		t.Fatalf("unexpected data at the end of the recording: %s", got)
	}
	for _, query := range []string{"?offset=-1", "?offset=", "?offset=1&offset=2", "?offset=abc"} {
		s.call("GET", path+query, nil, "", 400)
	}
	// A misplaced frame must fail the whole response before any output is sent.
	_, err = s.db.Exec("UPDATE frames SET session=41 WHERE session=42")
	must(t, err)
	var failure struct{ Error string }
	must(t, json.Unmarshal(s.call("GET", path, nil, "", 500), &failure))
	if failure.Error == "" {
		t.Fatal("expected a recording read error")
	}
}

func TestAuditCompletionFailureStopsSession(t *testing.T) {
	s := testServer(t)
	h, logins := sshFixture(t)
	h.ID = "cloud"
	s.cloud = &h
	_, err := s.db.Exec(`CREATE TEMP TRIGGER no_completion BEFORE UPDATE OF state ON events WHEN NEW.state='success'
		BEGIN SELECT RAISE(ABORT,'storage offline'); END`)
	must(t, err)
	u := Actor{Admin: true, ID: "admin"}
	client, err := s.loginSSH(t.Context(), u, h, 0)
	if client != nil {
		client.Close()
		t.Fatal("handed out an SSH connection after failing to finish the audit entry")
	}
	if logins.Load() != 1 || err == nil {
		t.Fatal("expected successful authentication and failed audit write")
	}
	var audit streamAudit
	audit.a, audit.u, audit.h = s.App, u, h
	audit.current, err = s.event(u, "command", h, "printf test", "running", 0)
	must(t, err)
	if err = audit.mark([]byte("end;0")); err == nil || audit.current == 0 {
		t.Fatal("command finalization error was ignored")
	}
}
