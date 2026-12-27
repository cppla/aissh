package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// The queue and its source event are written by the same SQLite transaction.
// State changes keep their own sequence even if the file writer is offline.
const auditSchema = `
CREATE TABLE IF NOT EXISTS audit_pending (
 seq INTEGER PRIMARY KEY AUTOINCREMENT,
 event_id INTEGER NOT NULL, ts INTEGER NOT NULL, state TEXT NOT NULL, code INTEGER
);
CREATE TRIGGER IF NOT EXISTS audit_insert AFTER INSERT ON events BEGIN
 INSERT INTO audit_pending(event_id,ts,state,code) VALUES(NEW.id,NEW.updated,NEW.state,NEW.code);
END;
CREATE TRIGGER IF NOT EXISTS audit_change AFTER UPDATE OF state ON events
WHEN OLD.state != NEW.state BEGIN
 INSERT INTO audit_pending(event_id,ts,state,code) VALUES(NEW.id,NEW.updated,NEW.state,NEW.code);
END;
`

type auditLine struct {
	Sequence int64  `json:"seq"`
	Time     string `json:"time"`
	EventID  int64  `json:"id"`
	Kind     string `json:"kind"`
	Actor    string `json:"actor"`
	Owner    string `json:"owner,omitempty"`
	Source   string `json:"source"`
	IP       string `json:"ip,omitempty"`
	Target   string `json:"target,omitempty"`
	Host     string `json:"host,omitempty"`
	Command  string `json:"command,omitempty"`
	Detail   string `json:"detail,omitempty"`
	State    string `json:"state"`
	Parent   int64  `json:"parent,omitempty"`
	Exit     *int   `json:"exit_code,omitempty"`
}

func openLog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	stat, err := f.Stat()
	if err == nil && !stat.Mode().IsRegular() {
		err = errors.New("not a regular log file")
	}
	if err == nil && stat.Mode().Perm() != 0600 {
		err = f.Chmod(0600)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func serviceLog(dir, name string) (func(), error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := openLog(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	prev := log.Writer()
	log.SetOutput(io.MultiWriter(prev, f))
	return func() { log.SetOutput(prev); _ = f.Close() }, nil
}

// Keep the host mirror deliberately narrow. The encrypted result, recording
// frames, original unredacted task and sign-in credentials never enter it.
func (a *App) auditBatch() ([]auditLine, error) {
	rows, err := a.db.Query(`SELECT p.seq,p.ts,e.id,e.kind,e.actor,e.owner,e.source,e.ip,
 e.target,e.label,e.detail,p.state,e.parent,p.code
 FROM audit_pending p JOIN events e ON e.id=p.event_id ORDER BY p.seq LIMIT 128`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []auditLine
	for rows.Next() {
		var l auditLine
		var ts int64
		if err = rows.Scan(&l.Sequence, &ts, &l.EventID, &l.Kind, &l.Actor, &l.Owner, &l.Source,
			&l.IP, &l.Target, &l.Host, &l.Detail, &l.State, &l.Parent, &l.Exit); err != nil {
			return nil, err
		}
		l.Time = time.UnixMilli(ts).Format(time.RFC3339Nano)
		l.Detail = redact(l.Detail)
		l.Actor = redact(l.Actor)
		l.Host = redact(l.Host)
		if l.Kind == "command" || l.Kind == "task" {
			l.Command, l.Detail = l.Detail, ""
		}
		lines = append(lines, l)
	}
	return lines, rows.Err()
}

func (a *App) flushAudit(dir string) (int, error) {
	lines, err := a.auditBatch()
	if err != nil || len(lines) == 0 {
		return 0, err
	}
	for start := 0; start < len(lines); {
		day := lines[start].Time[:10]
		f, e := openLog(filepath.Join(dir, "audit-"+day+".jsonl"))
		if e != nil {
			return 0, e
		}
		enc := json.NewEncoder(f)
		for start < len(lines) && lines[start].Time[:10] == day {
			if e = enc.Encode(lines[start]); e != nil {
				f.Close()
				return 0, e
			}
			start++
		}
		e = f.Sync()
		if closeErr := f.Close(); e == nil {
			e = closeErr
		}
		if e != nil {
			return 0, e
		}
	}
	// In case of a crash between sync and delete the same sequence can
	// appear twice. Prefer a duplicate to losing the only filesystem copy.
	_, err = a.db.Exec("DELETE FROM audit_pending WHERE seq<=?", lines[len(lines)-1].Sequence)
	return len(lines), err
}

func (a *App) auditWriter(dir string) (func(), error) {
	f, err := openLog(filepath.Join(dir, "audit-"+time.Now().Format("2006-01-02")+".jsonl"))
	if err != nil {
		return nil, fmt.Errorf("无法写入审计目录: %w", err)
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		var warn time.Time
		for {
			n, e := a.flushAudit(dir)
			if e != nil && !errors.Is(e, sql.ErrConnDone) && time.Since(warn) > time.Minute {
				warn = time.Now()
				log.Printf("审计日志写入失败，记录保留在数据库中等待重试: %v", e)
			}
			if n == 128 && e == nil {
				continue
			}
			select {
			case <-ctx.Done():
				for {
					n, e := a.flushAudit(dir)
					if e != nil || n < 128 {
						return
					}
				}
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	return func() { cancel(); <-done }, nil
}
