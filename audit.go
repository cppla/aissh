package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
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
CREATE INDEX IF NOT EXISTS pending_event ON audit_pending(event_id);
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

	Inspection bool `json:"inspection,omitempty"`
}

func openLog(path string) (*os.File, error) {
	return openLogFile(path, os.O_WRONLY)
}

func openLogFile(path string, access int) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|access|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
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

// Before accepting new writes, make sure a missing event ID cannot be
// reused for a different command. Older installations have no queue.
func checkAuditSources(reader *sql.DB) error {
	var queue, triggers bool
	err := reader.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='audit_pending'),
		EXISTS(SELECT 1 FROM sqlite_schema WHERE type='trigger' AND name IN ('audit_insert','audit_change'))`).Scan(&queue, &triggers)
	if err != nil {
		return err
	}
	if !queue {
		if triggers {
			return errors.New("已有审计触发器，但缺少待写记录表 audit_pending")
		}
		return nil
	}
	var seq, id int64
	err = reader.QueryRow(`SELECT p.seq,p.event_id FROM audit_pending p
		LEFT JOIN events e ON e.id=p.event_id WHERE e.id IS NULL LIMIT 1`).Scan(&seq, &id)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("待写记录 #%d 缺少来源事件 #%d", seq, id)
}

// Keep the host mirror deliberately narrow. The encrypted result, recording
// frames, original unredacted task and sign-in credentials never enter it.
func (a *App) auditBatch() ([]auditLine, error) {
	// Masking a batch of large commands can take longer than the query.
	// Leave the writer available for new events while we read this batch.
	// Keep missing sources visible. Skipping one would allow the range
	// acknowledgement in flushAudit to delete it without writing a line.
	rows, err := a.db.history.Query(`SELECT p.seq,p.ts,p.event_id,e.kind,e.actor,e.owner,e.source,e.ip,
 e.target,e.label,e.detail,p.state,e.parent,p.code,` + inspectionTaskSQL + `
 FROM audit_pending p LEFT JOIN events e ON e.id=p.event_id ORDER BY p.seq LIMIT 128`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []auditLine
	var textBytes int
	for rows.Next() {
		var l auditLine
		var ts int64
		if err = rows.Scan(&l.Sequence, &ts, &l.EventID, &l.Kind, &l.Actor, &l.Owner, &l.Source,
			&l.IP, &l.Target, &l.Host, &l.Detail, &l.State, &l.Parent, &l.Exit, &l.Inspection); err != nil {
			return nil, fmt.Errorf("待写记录 #%d 无法读取来源事件 #%d，请检查数据库和备份（%w）", l.Sequence, l.EventID, err)
		}
		l.Time = time.UnixMilli(ts).Format(time.RFC3339Nano)
		// The shell reports its capabilities after the terminal opens.
		// Keep the opening record stable even if the writer is retrying.
		if l.Kind == "terminal" && l.State == "running" {
			l.Detail = strings.TrimSuffix(l.Detail, bashReadySuffix)
		}
		l.Detail = redact(l.Detail)
		l.Actor = redact(l.Actor)
		l.Host = redact(l.Host)
		if l.Kind == "command" || (l.Kind == "task" && !l.Inspection) {
			l.Command, l.Detail = l.Detail, ""
		}
		lines = append(lines, l)
		// A backlog of large pasted commands must not cause the writer to
		// buffer hundreds of MiB of escaped JSON and matching file data.
		textBytes += len(l.Command) + len(l.Detail)
		if textBytes >= 512<<10 {
			break
		}
	}
	return lines, rows.Err()
}

func encodeAudit(w io.Writer, lines []auditLine) error {
	enc := json.NewEncoder(w)
	for i := range lines {
		if err := enc.Encode(lines[i]); err != nil {
			return err
		}
	}
	return nil
}

func appendAudit(f *os.File, lines []auditLine) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	end := info.Size()
	if end == 0 || len(lines) == 0 {
		return encodeAudit(f, lines)
	}

	// A crash can leave a partial line, complete lines or even the entire
	// batch on disk before SQLite acknowledges it. Compare only a bounded
	// tail, including the preceding LF to verify the first line boundary.
	var pending bytes.Buffer
	if err := encodeAudit(&pending, lines); err != nil {
		return err
	}
	offset := max(int64(0), end-int64(pending.Len())-1)
	tail := make([]byte, end-offset)
	if _, err := f.ReadAt(tail, offset); err != nil {
		return err
	}
	atLineStart := offset == 0
	for i, b := range tail {
		if atLineStart && bytes.HasPrefix(pending.Bytes(), tail[i:]) {
			pending.Next(len(tail) - i)
			_, err = pending.WriteTo(f)
			return err
		}
		atLineStart = b == '\n'
	}
	// An unrelated unterminated line must not consume the next record.
	if !atLineStart {
		if _, err := f.WriteString("\n"); err != nil {
			return err
		}
	}
	_, err = pending.WriteTo(f)
	return err
}

func (a *App) flushAudit(dir string) (int, error) {
	a.auditMu.Lock()
	defer a.auditMu.Unlock()
	lines, err := a.auditBatch()
	if err != nil || len(lines) == 0 {
		return 0, err
	}
	for start := 0; start < len(lines); {
		day := lines[start].Time[:10]
		end := start + 1
		for end < len(lines) && lines[end].Time[:10] == day {
			end++
		}
		f, e := openLogFile(filepath.Join(dir, "audit-"+day+".jsonl"), os.O_RDWR)
		if e != nil {
			return start, e
		}
		if e = appendAudit(f, lines[start:end]); e == nil {
			e = f.Sync()
		}
		if closeErr := f.Close(); e == nil {
			e = closeErr
		}
		if e != nil {
			return start, e
		}
		// The directory entry for a new day must be durable as well.
		if err = syncDir(dir); err != nil {
			return start, err
		}
		if _, err = a.db.Exec("DELETE FROM audit_pending WHERE seq<=?", lines[end-1].Sequence); err != nil {
			return start, err
		}
		start = end
	}
	return len(lines), nil
}

func (a *App) auditWriter(dir string) (func(), error) {
	f, err := openLogFile(filepath.Join(dir, "audit-"+time.Now().Format("2006-01-02")+".jsonl"), os.O_RDWR)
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
		var warn, warnEnds time.Time
		stopping := false
		for {
			if err := a.retryEnds(); err != nil && (stopping || time.Since(warnEnds) > time.Minute) {
				warnEnds = time.Now()
				log.Printf("仍有执行结果未保存到数据库: %v", err)
			}
			for {
				n, e := a.flushAudit(dir)
				if e != nil && !errors.Is(e, sql.ErrConnDone) && time.Since(warn) > time.Minute {
					warn = time.Now()
					log.Printf("审计日志写入失败，记录保留在数据库中等待重试: %v", e)
				}
				if e != nil || n == 0 {
					break
				}
			}
			if stopping {
				return
			}
			select {
			case <-ctx.Done():
				stopping = true
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	return func() { cancel(); <-done }, nil
}
