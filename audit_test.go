package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDurableAuditMirror(t *testing.T) {
	dir := t.TempDir()
	a, err := newApp(dir, "")
	must(t, err)
	actor := Actor{ID: "token-id", Name: "Codex", Source: "CLI", IP: "192.0.2.4"}
	h := Host{ID: "h1", Name: "dev", Address: "host.example", Port: 2202, User: "ops"}
	id, err := a.event(actor, "task", h, "env PASSWORD='one two' echo test", "queued", 0)
	must(t, err)
	_, err = a.db.Exec("UPDATE events SET state='running',updated=? WHERE id=?", now(), id)
	must(t, err)
	code := 0
	a.finish(id, "success", "", &code, []byte("not for the audit file"))
	// Block the mirror once, close the database and recover from its queue.
	logDir := filepath.Join(dir, "logs")
	if _, err = a.flushAudit(logDir); err == nil {
		t.Fatal("write to missing log directory succeeded")
	}
	must(t, a.db.Close())
	a, err = newApp(dir, "")
	must(t, err)
	defer a.db.Close()
	must(t, os.Mkdir(logDir, 0700))
	n, err := a.flushAudit(logDir)
	must(t, err)
	if n != 3 {
		t.Fatalf("expected three changes, got %d", n)
	}
	n, err = a.flushAudit(logDir)
	must(t, err)
	if n != 0 {
		t.Fatal("already committed lines were written twice")
	}
	files, err := filepath.Glob(filepath.Join(logDir, "audit-*.jsonl"))
	must(t, err)
	var lines []auditLine
	for _, path := range files {
		info, err := os.Stat(path)
		must(t, err)
		if info.Mode().Perm() != 0600 {
			t.Fatalf("log permissions: %v", info.Mode())
		}
		b, err := os.ReadFile(path)
		must(t, err)
		for _, raw := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
			if bytes.Contains(raw, []byte("one two")) || bytes.Contains(raw, []byte("not for the audit file")) {
				t.Fatal("audit leaked sensitive data")
			}
			var line auditLine
			must(t, json.Unmarshal(raw, &line))
			lines = append(lines, line)
		}
	}
	if len(lines) != 3 {
		t.Fatalf("got %d audit lines", len(lines))
	}
	for i, state := range []string{"queued", "running", "success"} {
		l := lines[i]
		if l.EventID != id || l.Sequence != int64(i+1) || l.State != state || l.Command != "env PASSWORD=•••••• echo test" ||
			l.IP != actor.IP || l.Host != "dev · ops@host.example:2202" || l.Target != "h1" || l.Actor != actor.Name || l.Source != "CLI" {
			t.Fatalf("incomplete audit line: %+v", l)
		}
		_, err = time.Parse(time.RFC3339Nano, l.Time)
		must(t, err)
	}
	if lines[2].Exit == nil || *lines[2].Exit != 0 {
		t.Fatal("missing successful exit code")
	}
}

func TestAuditShutdownFlushAndRecovery(t *testing.T) {
	s := testServer(t)
	dir := t.TempDir()
	for range 133 {
		must(t, s.record(Actor{ID: "admin"}, "login", Host{}, "登录工作台", "success", 0))
	}
	drain, err := s.auditWriter(dir)
	must(t, err)
	drain()
	var count int
	must(t, s.db.QueryRow("SELECT count(*) FROM audit_pending").Scan(&count))
	if count != 0 {
		t.Fatalf("failed to flush %d lines", count)
	}
	files, err := filepath.Glob(filepath.Join(dir, "audit-*.jsonl"))
	must(t, err)
	for _, path := range files {
		raw, err := os.ReadFile(path)
		must(t, err)
		count += bytes.Count(raw, []byte("\n"))
	}
	if count != 133 {
		t.Fatalf("got %d of 133 lines", count)
	}
}

func TestAuditRotationRetry(t *testing.T) {
	s := testServer(t)
	dir := t.TempDir()
	u := Actor{ID: "admin", Name: "test", Source: "Web", IP: "192.0.2.1"}
	h := Host{ID: "dev", Name: "demo", Address: "host.example", User: "ops", Port: 22}
	must(t, s.record(u, "login", Host{}, "登录工作台", "success", 0))
	must(t, s.record(u, "host", h, "添加主机", "success", 0))
	must(t, s.record(u, "command", h, "echo example", "success", 42))
	midnight := time.Date(2025, 2, 1, 0, 0, 0, 0, time.Local)
	_, err := s.db.Exec("UPDATE audit_pending SET ts=?+seq-3", midnight.UnixMilli())
	must(t, err)
	previous := filepath.Join(dir, "audit-2025-01-31.jsonl")
	next := filepath.Join(dir, "audit-2025-02-01.jsonl")
	must(t, os.Mkdir(next, 0700))
	for _, want := range []int{2, 0} {
		if n, err := s.flushAudit(dir); err == nil || n != want {
			t.Fatalf("blocked rotation committed %d records, want %d and an error, got %v", n, want, err)
		}
	}
	must(t, os.Remove(next))
	_, err = s.flushAudit(dir)
	must(t, err)
	before, err := os.ReadFile(previous)
	must(t, err)
	after, err := os.ReadFile(next)
	must(t, err)
	if bytes.Count(before, []byte("\n")) != 2 || bytes.Count(after, []byte("\n")) != 1 {
		t.Fatalf("unexpected records after retry: %s / %s", before, after)
	}
	for i, raw := range bytes.Split(bytes.TrimSpace(append(before, after...)), []byte("\n")) {
		var l auditLine
		must(t, json.Unmarshal(raw, &l))
		if l.Sequence != int64(i+1) || l.Kind != []string{"login", "host", "command"}[i] || l.IP != u.IP {
			t.Fatalf("incorrect record after rotation: %+v", l)
		}
		if i > 0 && (l.Host != h.label() || l.Target != h.ID) {
			t.Fatalf("missing host: %+v", l)
		}
		if i == 2 && (l.Command != "echo example" || l.Detail != "" || l.Parent != 42) {
			t.Fatalf("incorrect command: %+v", l)
		}
	}
}

func TestAuditRestartAfterPartialWrite(t *testing.T) {
	dir, logs := t.TempDir(), t.TempDir()
	a, err := newApp(dir, "")
	must(t, err)
	u := Actor{ID: "admin", Name: "test", Source: "Web"}
	id, err := a.event(u, "command", Host{ID: "demo"}, "echo 示例", "running", 42)
	must(t, err)
	pending, err := a.auditBatch()
	must(t, err)
	if len(pending) != 1 || pending[0].State != "running" {
		t.Fatalf("expected one running command: %+v", pending)
	}
	raw, err := json.Marshal(pending[0])
	must(t, err)
	// Simulate a short write ending inside a multi-byte character.
	path := filepath.Join(logs, "audit-"+pending[0].Time[:10]+".jsonl")
	must(t, os.WriteFile(path, raw[:bytes.Index(raw, []byte("示"))+1], 0600))
	must(t, a.db.Close())

	a, err = newApp(dir, "")
	must(t, err)
	defer a.db.Close()
	drain, err := a.auditWriter(logs)
	must(t, err)
	drain()
	files, err := filepath.Glob(filepath.Join(logs, "audit-*.jsonl"))
	must(t, err)
	var all []byte
	for _, path := range files {
		b, err := os.ReadFile(path)
		must(t, err)
		all = append(all, b...)
	}
	lines := bytes.Split(bytes.TrimSuffix(all, []byte("\n")), []byte("\n"))
	if len(lines) != 2 || !bytes.Equal(lines[0], raw) {
		t.Fatalf("incorrect recovery: %s", all)
	}
	var last auditLine
	must(t, json.Unmarshal(lines[1], &last))
	if last.Sequence != 2 || last.EventID != id || last.State != "interrupted" || last.Command != "echo 示例" {
		t.Fatalf("missing interruption: %+v", last)
	}
}

func TestAuditAppendPreservesEarlierRecords(t *testing.T) {
	previous := `{"seq":1,"detail":"` + strings.Repeat("x", 1024) + `"}`
	rows := []auditLine{{Sequence: 2, Kind: "login"}, {Sequence: 3, Kind: "host"}}
	var pending bytes.Buffer
	must(t, encodeAudit(&pending, rows))
	want := previous + "\n" + pending.String()
	for _, prefix := range []string{
		previous,            // Existing unrelated record without its final LF.
		want[:len(want)-10], // One pending record and part of the next.
		want[:len(want)-1],  // Only the final LF is missing.
	} {
		path := filepath.Join(t.TempDir(), "audit.jsonl")
		must(t, os.WriteFile(path, []byte(prefix), 0600))
		f, err := openLogFile(path, os.O_RDWR)
		must(t, err)
		err = appendAudit(f, rows)
		must(t, f.Close())
		must(t, err)
		got, err := os.ReadFile(path)
		must(t, err)
		if string(got) != want {
			t.Errorf("unexpected content after recovery at byte %d: %s", len(prefix), got)
		}
	}
}

func TestAuditLogRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "link")
	must(t, os.Symlink(filepath.Join(dir, "other"), path))
	for _, access := range []int{os.O_WRONLY, os.O_RDWR} {
		if f, err := openLogFile(path, access); err == nil {
			f.Close()
			t.Fatal("log followed a symlink")
		}
	}
}

func TestRedactionForHostAudit(t *testing.T) {
	for _, input := range []string{
		"TOKEN='hide-me please' whoami",
		"PASSWORD=p,hide-me whoami",
		`curl -d '{"password":"quoted \" hide-me","token":"hide-me"}'`,
		"tool --passphrase 'hide-me'",
		"git clone https://me:hide-me@example.org/repo",
		"curl -H 'Authorization: Bearer hide-me' https://example.org",
		"docker login -p hide-me",
		"sshpass -p'hide-me' ssh target",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nhide-me\n-----END OPENSSH PRIVATE KEY-----",
		"-----BEGIN EC PRIVATE KEY-----\nhide-me\n",
	} {
		output := redact(input)
		if strings.Contains(output, "hide-me") || redact(output) != output {
			t.Errorf("redaction failed for %q", input)
		}
	}
}
