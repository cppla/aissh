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

func TestAuditLogRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "link")
	must(t, os.Symlink(filepath.Join(dir, "other"), path))
	if f, err := openLog(path); err == nil {
		f.Close()
		t.Fatal("log followed a symlink")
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
