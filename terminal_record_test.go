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
	session, err := s.getEvent(u, id, false)
	must(t, err)
	if strings.Count(session.Detail, "Bash") != 1 {
		t.Fatalf("duplicate or missing shell annotation: %q", session.Detail)
	}
	commands, err := s.events(u, "command", "", "", "", 0)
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
