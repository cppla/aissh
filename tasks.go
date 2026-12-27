package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
)

type TaskSpec struct {
	Target    string `json:"target" jsonschema:"Exact authorized ID from list_hosts. Only the default CloudShell uses cloud. Check workspace state and expiration first."`
	Command   string `json:"command" jsonschema:"Single shell invocation. No secrets. Runs in a new SSH session."`
	Timeout   int    `json:"timeout,omitempty" jsonschema:"Timeout in seconds (default 900, max 86400)."`
	RequestID string `json:"request_id,omitempty" jsonschema:"Reuse this unique key when retrying an identical submission."`
}

func (a *App) submit(w http.ResponseWriter, r *http.Request, u Actor) error {
	var in TaskSpec
	if e := decode(w, r, &in); e != nil {
		return e
	}
	if strings.TrimSpace(in.Command) == "" || len(in.Command) > 16384 || strings.IndexFunc(in.Command, func(c rune) bool {
		return c != '\n' && c != '\t' && (unicode.IsControl(c) || unicode.Is(unicode.Cf, c))
	}) != -1 {
		return fail(400, "请输入有效命令（不含隐藏控制字符，最长 16 KiB）")
	}
	if in.Timeout == 0 {
		in.Timeout = 900
	}
	if in.Timeout < 1 || in.Timeout > 86400 || len(in.RequestID) > 100 {
		return fail(400, "超时范围 1 至 86400 秒，请求标识最长 100 字节")
	}
	if !u.allows(in.Target) {
		return fail(403, "令牌没有此目标的访问权限")
	}
	a.tasksMu.Lock()
	defer a.tasksMu.Unlock()
	if !u.Admin {
		if _, e := a.tokenActor("id", u.ID); e != nil {
			return e
		}
	}
	h, e := a.host(in.Target)
	if e != nil {
		return e
	}
	var nonce any
	if in.RequestID != "" {
		nonce = in.RequestID
		var id int64
		e = a.db.QueryRow("SELECT id FROM events WHERE owner=? AND nonce=?", u.ID, nonce).Scan(&id)
		if e == nil {
			v, err := a.getEvent(u, id, false)
			if err != nil {
				return err
			}
			if v.Detail != redact(in.Command) || v.Target != h.ID || v.Timeout != in.Timeout {
				return fail(409, "请求标识已用于其他任务")
			}
			return reply(w, v)
		}
		if e != sql.ErrNoRows {
			return e
		}
	}
	var count int
	if e = a.db.QueryRow("SELECT count(*) FROM events WHERE kind='task' AND state IN ('pending','running','queued') AND owner=?", u.ID).Scan(&count); e != nil {
		return e
	}
	if count >= 100 || len(a.running) >= 200 {
		return fail(429, "等待中的任务过多，请稍后重试")
	}
	state := "pending"
	if u.Admin || u.Auto {
		state = "queued"
	}
	ts := now()
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	res, e := tx.Exec(`INSERT INTO events(at,updated,kind,actor,owner,source,ip,target,label,detail,state,timeout,nonce)
 VALUES(?,?,'task',?,?,?,?,?,?,?,?,?,?)`, ts, ts, u.Name, u.ID, u.Source, u.IP, h.ID, h.label(), redact(in.Command), state, in.Timeout, nonce)
	if e != nil {
		return e
	}
	id, e := res.LastInsertId()
	if e != nil {
		return e
	}
	if _, e = tx.Exec("UPDATE events SET secret=? WHERE id=?", a.seal(fmt.Sprint("task:", id), []byte(in.Command)), id); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	v, e := a.getEvent(u, id, false)
	if e != nil {
		return e
	}
	if state == "queued" {
		a.startLocked(v)
	}
	return reply(w, v)
}
func (a *App) taskCommand(id int64) (string, error) {
	var b []byte
	if err := a.db.QueryRow("SELECT secret FROM events WHERE id=?", id).Scan(&b); err != nil {
		return "", err
	}
	cmd, e := a.open(fmt.Sprint("task:", id), b)
	return string(cmd), e
}
func (a *App) taskAction(w http.ResponseWriter, r *http.Request, u Actor) error {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.tasksMu.Lock()
	defer a.tasksMu.Unlock()
	v, e := a.getEvent(u, id, false)
	if e != nil {
		return e
	}
	if v.Kind != "task" {
		return fail(404, "找不到任务")
	}
	action := r.PathValue("action")
	if action != "cancel" && !u.Admin {
		return fail(403, "需要管理员审批")
	}
	h := Host{ID: v.Target, Name: v.Label}
	switch action {
	case "approve":
		if len(a.running) >= 200 {
			return fail(429, "任务队列已满，请稍后再批准")
		}
		if v.State != "pending" {
			return fail(409, "此任务已处理")
		}
		agent, err := a.tokenActor("id", v.Owner)
		if err != nil || !agent.allows(v.Target) {
			return fail(409, "原令牌已失效，请拒绝该任务")
		}
		if _, e = a.host(v.Target); e != nil {
			return e
		}
		if e = a.record(u, "access", h, fmt.Sprintf("批准任务 #%d", id), "success", id); e != nil {
			return e
		}
		if _, e = a.db.Exec("UPDATE events SET state='queued',updated=? WHERE id=?", now(), id); e != nil {
			return e
		}
		a.startLocked(v)
	case "reject", "cancel":
		if v.State == "pending" {
			state := "rejected"
			if action == "cancel" {
				state = "canceled"
			}
			a.finish(id, state, "", nil, nil)
		} else if stop, ok := a.running[id]; action == "cancel" && ok && (v.State == "running" || v.State == "queued") {
			if _, e = a.db.Exec("UPDATE events SET state='canceling',updated=? WHERE id=?", now(), id); e != nil {
				return e
			}
			stop()
		} else {
			return fail(409, "此任务无法再取消或拒绝")
		}
		if e = a.record(u, "access", h, fmt.Sprintf("终止任务 #%d · %s", id, action), "success", id); e != nil {
			return e
		}
	default:
		return fail(404, "操作不存在")
	}
	v, e = a.getEvent(u, id, false)
	if e != nil {
		return e
	}
	return reply(w, v)
}

// Queue and cancellation are owned by the server, never the originating HTTP request.
func (a *App) startLocked(v Event) {
	ctx, cancel := context.WithCancel(context.Background())
	a.running[v.ID] = cancel
	a.jobs.Add(1)
	go func() {
		defer a.jobs.Done()
		defer cancel()
		defer func() { a.tasksMu.Lock(); delete(a.running, v.ID); a.tasksMu.Unlock() }()
		select {
		case a.workers <- struct{}{}:
			defer func() { <-a.workers }()
		case <-ctx.Done():
			a.finish(v.ID, "canceled", "已取消排队", nil, nil)
			return
		}
		a.run(ctx, v)
	}()
}

type limitedOutput struct {
	mu       sync.Mutex
	b        bytes.Buffer
	overflow bool
}

func (o *limitedOutput) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := min(len(b), 1024*1024-o.b.Len())
	if n < len(b) {
		o.overflow = true
	}
	o.b.Write(b[:n])
	return len(b), nil
}
func (o *limitedOutput) bytes() []byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.b.String()
	if o.overflow {
		s += "\n[仅保留前 1 MiB 输出]"
	}
	return []byte(redact(s))
}
func (a *App) run(parent context.Context, v Event) {
	ctx, cancel := context.WithTimeout(parent, time.Duration(v.Timeout)*time.Second)
	defer cancel()
	output := &limitedOutput{}
	result := func(e error) {
		state := "success"
		msg := ""
		var code *int
		if ctx.Err() != nil {
			state = "canceled"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				state = "timeout"
			}
			msg = "已停止等待并请求中断。已派生的远端进程可能继续运行，请核实。"
		} else if e != nil {
			state = "failed"
			msg = message(e)
			var exit *ssh.ExitError
			if errors.As(e, &exit) {
				c := exit.ExitStatus()
				code = &c
				msg = fmt.Sprintf("退出码 %d", c)
			} else if msg == "服务内部错误" {
				msg = "执行中断，远端结果未知"
			}
		} else {
			c := 0
			code = &c
		}
		a.tasksMu.Lock()
		defer a.tasksMu.Unlock()
		a.finish(v.ID, state, msg, code, output.bytes())
	}
	u := Actor{ID: v.Owner, Name: v.Actor, Source: v.Source, IP: v.IP, Admin: v.Owner == "admin"}
	if !u.Admin {
		token, e := a.tokenActor("id", u.ID)
		if e != nil || !token.allows(v.Target) {
			result(fail(403, "授权失效"))
			return
		}
	}
	h, e := a.host(v.Target)
	if e != nil {
		result(e)
		return
	}
	if h.Workspace != nil && h.Workspace.Expires > 0 {
		var end context.CancelFunc
		ctx, end = context.WithDeadline(ctx, time.UnixMilli(h.Workspace.Expires))
		defer end()
	}
	cmd, e := a.taskCommand(v.ID)
	if e != nil {
		result(e)
		return
	}
	r, e := a.db.Exec("UPDATE events SET state='running',updated=? WHERE id=? AND state='queued'", now(), v.ID)
	if e != nil {
		result(e)
		return
	}
	if n, _ := r.RowsAffected(); n != 1 {
		result(context.Canceled)
		return
	}
	client, e := a.loginSSH(ctx, u, h, v.ID)
	if e != nil {
		result(e)
		return
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	s, e := client.NewSession()
	if e != nil {
		result(e)
		return
	}
	defer s.Close()
	s.Stdout = output
	s.Stderr = output
	if ctx.Err() != nil {
		result(ctx.Err())
		return
	}
	// Recheck after dialing: a grant can be revoked while connecting.
	if !u.Admin {
		token, err := a.tokenActor("id", u.ID)
		if err != nil || !token.allows(v.Target) {
			result(fail(403, "授权已失效"))
			return
		}
	}
	if e = s.Start(cmd); e != nil {
		result(e)
		return
	}
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	last := 0
	for {
		select {
		case err := <-done:
			result(err)
			return
		case <-ctx.Done():
			result(ctx.Err())
			return
		case <-tick.C:
			output.mu.Lock()
			n := output.b.Len()
			output.mu.Unlock()
			if n == last {
				continue
			}
			last = n
			data := a.seal(fmt.Sprint("result:", v.ID), output.bytes())
			if _, e = a.db.Exec("UPDATE events SET updated=?,result=? WHERE id=?", now(), data, v.ID); e != nil {
				result(e)
				return
			}
		}
	}
}
