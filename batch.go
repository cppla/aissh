package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
)

// A terminal event is unique even if the same tab reconnects. Only confirmed
// SSH connections in this web login are eligible, never CloudShell or grants.
type connectedTerminal struct {
	target, connection string
	ctx                context.Context
}

type batchTarget struct {
	Connection string `json:"connection"`
	Target     string `json:"target"`
	Terminal   int64  `json:"terminal"`
	Name       string `json:"name"`
	Revision   string `json:"revision"`
}

func (t batchTarget) connected(s *session) bool {
	if s == nil || s.ctx.Err() != nil || t.Terminal <= 0 || t.Target == "" || t.Target == "cloud" {
		return false
	}
	entry, ok := s.terminals.Load(t.Terminal)
	if !ok {
		return false
	}
	live := entry.(connectedTerminal)
	return t.Connection != "" && live.connection == t.Connection && live.target == t.Target && live.ctx.Err() == nil
}

type batchQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Read only the public host snapshot. Addresses, accounts and fingerprints
// are immutable for an ID. Renames and credential edits rotate the revision.
func (t batchTarget) host(ctx context.Context, db batchQuery) (Host, error) {
	var record hostRecord
	var data []byte
	err := db.QueryRowContext(ctx, "SELECT public FROM hosts WHERE id=?", t.Target).Scan(&data)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Host{}, err
	}
	if err != nil || json.Unmarshal(data, &record) != nil || record.ID != t.Target ||
		record.Workspace != nil || record.Name != t.Name || record.Revision != t.Revision {
		return Host{}, fail(409, "主机信息已变化，未执行。请重新选择目标。")
	}
	return record.Host, nil
}

type batchRequest struct {
	RequestID string        `json:"request_id"`
	Command   string        `json:"command"`
	Timeout   int           `json:"timeout"`
	Targets   []batchTarget `json:"targets"`
}

// Match the literal SSH destination, without resolving DNS aliases.
func batchEndpoint(h Host) string {
	h.Address = strings.TrimSuffix(strings.ToLower(h.Address), ".")
	if ip := net.ParseIP(h.Address); ip != nil {
		h.Address = ip.String()
	}
	return h.User + "@" + h.addr()
}

var batchKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,64}$`)

// Use the indexed task nonces as the receipt. Each is longer than the public
// 100-byte request ID limit. Never store a plaintext hash of the command.
func batchPrefix(key string) string { return "batch:" + digest(key) + ":" }

func batchNonce(prefix string, i int, t batchTarget) string {
	return fmt.Sprintf("%s%02d:%s", prefix, i, digest(string(jsonBytes(t))))
}

func (a *App) batchEvents(ctx context.Context, u Actor, prefix string, retry *batchRequest) ([]Event, error) {
	rows, err := a.db.QueryContext(ctx, "SELECT "+fields+`,nonce FROM events
		WHERE owner=? AND kind='task' AND nonce GLOB ? AND length(nonce)>100 ORDER BY nonce`, u.ID, prefix+"*")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []Event
	conflict := fail(409, "批量请求标识已使用，请在任务页核对原记录。")
	for rows.Next() {
		var nonce string
		v, err := readEvent(rows, &nonce)
		if err != nil {
			return nil, err
		}
		i := len(events)
		if retry != nil && (i >= len(retry.Targets) || nonce != batchNonce(prefix, i, retry.Targets[i]) || v.Timeout != retry.Timeout) {
			return nil, conflict
		}
		events = append(events, v)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if retry != nil && len(events) > 0 {
		if len(events) != len(retry.Targets) {
			return nil, conflict
		}
		// Rows exhausted before sameCommand reads an encrypted digest.
		for _, v := range events {
			same, err := a.sameCommand(v, retry.Command)
			if err != nil {
				return nil, err
			}
			if !same {
				return nil, conflict
			}
		}
	}
	return events, nil
}

// Only fetch output when the user expands a result, through /api/tasks/{id}.
func batchReply(w http.ResponseWriter, rows []Event) error {
	results := make([]object, 0, len(rows))
	for _, v := range rows {
		results = append(results, object{"id": v.ID, "target": v.Target, "state": v.State,
			"at": v.At, "updated": v.Updated, "code": v.Code, "message": v.Msg})
	}
	return reply(w, results)
}

func (a *App) batchStatus(w http.ResponseWriter, r *http.Request, u Actor) error {
	key := r.PathValue("request")
	if !batchKey.MatchString(key) {
		return fail(400, "批量请求标识无效")
	}
	rows, err := a.batchEvents(r.Context(), u, batchPrefix(key), nil)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return fail(404, "尚未查到这批任务，请稍后再核对。")
	}
	return batchReply(w, rows)
}

func (a *App) submitBatch(w http.ResponseWriter, r *http.Request, u Actor) error {
	var in batchRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if len(in.Targets) < 1 || len(in.Targets) > 16 || !batchKey.MatchString(in.RequestID) {
		return fail(400, "请选择 1 至 16 台已连接的主机并提供批量请求标识")
	}
	spec := TaskSpec{Target: in.Targets[0].Target, Command: in.Command, Timeout: in.Timeout}
	if err := spec.validate(); err != nil {
		return err
	}
	if strings.Contains(in.Command, "••••••") || strings.ContainsAny(in.Command, "\u2028\u2029") {
		return fail(400, "命令含脱敏占位符或特殊换行符，请检查原文。")
	}
	in.Timeout = spec.Timeout
	prefix := batchPrefix(in.RequestID)
	unlock := lockUntilReply(&a.tasksMu)
	defer unlock()
	previous, err := a.batchEvents(r.Context(), u, prefix, &in)
	if err != nil {
		return err
	}
	if len(previous) != 0 {
		unlock()
		return batchReply(w, previous)
	}
	if err = a.checkQueue(u, len(in.Targets)); err != nil {
		return err
	}
	// Admit the entire selection together. After commit these are ordinary
	// independent tasks; a failure on one host never retries another.
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	seen := make(map[string]bool)
	var rows []Event
	for i, t := range in.Targets {
		h, err := t.host(r.Context(), tx)
		if err != nil {
			return err
		}
		endpoint := batchEndpoint(h)
		if seen[endpoint] {
			return fail(409, "同一 SSH 账号和地址只能选择一次，请取消重复的主机。")
		}
		seen[endpoint] = true
		spec.Target = h.ID
		v, err := a.insertTask(tx, u, h, spec, "queued", batchNonce(prefix, i, t))
		if err != nil {
			return err
		}
		rows = append(rows, v)
	}
	for _, t := range in.Targets {
		if !t.connected(u.Session) {
			return fail(409, "所选连接已变化，整批未提交。请重新选择目标。")
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, v := range rows {
		a.startLocked(v)
	}
	unlock()
	return batchReply(w, rows)
}
