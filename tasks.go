package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type TaskSpec struct {
	Target    string `json:"target" jsonschema:"Exact authorized ID from list_hosts. Only the default CloudShell uses cloud. Check workspace state and expiration first."`
	Command   string `json:"command" jsonschema:"Single shell invocation. No secrets. Runs in a new SSH session."`
	Timeout   int    `json:"timeout,omitempty" jsonschema:"Timeout in seconds (default 900, max 86400)."`
	RequestID string `json:"request_id,omitempty" jsonschema:"Reuse this unique key when retrying an identical submission."`
	NoWait    bool   `json:"no_wait,omitempty" jsonschema:"Return immediately for a known long-running command. Does not change the execution timeout."`
}

// A masked audit summary is not an idempotency key. Retain only an encrypted
// digest for such requests, so clearing the original command on completion
// does not turn two different inputs into the same retry.
func (a *App) sameCommand(v Event, cmd string) (bool, error) {
	if !strings.Contains(v.Detail, "••••••") {
		return v.Detail == cmd, nil
	}
	var sealed []byte
	err := a.db.QueryRow("SELECT sealed_digest FROM masked_requests WHERE event_id=?", v.ID).Scan(&sealed)
	if err == sql.ErrNoRows {
		// An older completed task has no verifiable original. Never submit
		// a second copy or falsely report a match.
		if v.State != "pending" && v.State != "queued" && v.State != "running" && v.State != "canceling" {
			return false, nil
		}
		previous, err := a.taskCommand(v.ID)
		return previous == cmd, err
	}
	if err != nil {
		return false, err
	}
	original, err := a.open(fmt.Sprint("retry:", v.ID), sealed)
	sum := sha256.Sum256([]byte(cmd))
	return bytes.Equal(original, sum[:]), err
}

// Reject invalid commands before the CLI or MCP adapter attempts an HTTP
// submission. In particular JSON must not silently change invalid UTF-8.
func (in *TaskSpec) validate() error {
	if strings.TrimSpace(in.Target) == "" || !utf8.ValidString(in.Target) {
		return fail(400, "请指定有效目标")
	}
	if !utf8.ValidString(in.Command) || strings.TrimSpace(in.Command) == "" || len(in.Command) > 16384 || strings.IndexFunc(in.Command, func(c rune) bool {
		return c != '\n' && c != '\t' && (unicode.IsControl(c) || unicode.Is(unicode.Cf, c))
	}) != -1 {
		return fail(400, "请输入有效命令（不含隐藏控制字符，最长 16 KiB）")
	}
	if in.Timeout == 0 {
		in.Timeout = 900
	}
	if in.Timeout < 1 || in.Timeout > 86400 || len(in.RequestID) > 100 || !utf8.ValidString(in.RequestID) {
		return fail(400, "超时范围 1 至 86400 秒，请求标识最长 100 字节")
	}
	return nil
}

func (a *App) submit(w http.ResponseWriter, r *http.Request, u Actor) error {
	var in TaskSpec
	if e := decode(w, r, &in); e != nil {
		return e
	}
	if err := in.validate(); err != nil {
		return err
	}
	unlock := lockUntilReply(&a.tasksMu)
	defer unlock()
	if !u.Admin {
		grant, e := a.tokenActor(r.Context(), "id", u.ID)
		if e != nil {
			return e
		}
		if grant.Inspect {
			return fail(403, "只读巡检令牌不能提交命令")
		}
		u.Hosts = grant.Hosts
	}
	if !u.allows(in.Target) {
		return fail(403, "令牌没有此目标的访问权限")
	}
	// Both new submissions and retries may wait for the same worker. Release
	// the lock first so it can finish and other requests can cancel or submit.
	respond := func(v Event) error {
		worker := a.running[v.ID]
		unlock()
		if v.State == "pending" || in.NoWait || r.URL.Query().Get("wait") != "true" {
			return reply(w, v)
		}
		return a.waitForTask(w, r, v, worker)
	}
	// A retry reads the original task even if the host is now unavailable.
	// Only a new submission needs a usable host.
	var nonce any
	if in.RequestID != "" {
		nonce = in.RequestID
		var id int64
		e := a.db.QueryRow("SELECT id FROM events WHERE owner=? AND nonce=?", u.ID, nonce).Scan(&id)
		if e == nil {
			v, err := a.getEvent(r.Context(), u, id, false)
			if err != nil {
				return err
			}
			same, err := a.sameCommand(v, in.Command)
			if err != nil {
				return err
			}
			if !same || v.Target != in.Target || v.Timeout != in.Timeout {
				return fail(409, "请求标识已用于其他任务")
			}
			return respond(v)
		}
		if e != sql.ErrNoRows {
			return e
		}
	}
	h, e := a.host(in.Target)
	if e != nil {
		return e
	}
	if err := a.checkQueue(u, 1); err != nil {
		return err
	}
	state := "pending"
	if u.Admin || u.Auto {
		state = "queued"
	}
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	v, e := a.insertTask(tx, u, h, in, state, nonce)
	if e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	if state == "queued" {
		a.startLocked(v)
	}
	if !u.Admin {
		v.IP = ""
	}
	return respond(v)
}

// Call under tasksMu. A batch must fit in full before any worker starts.
func (a *App) checkQueue(u Actor, n int) error {
	var count int
	if e := a.db.QueryRow("SELECT count(*) FROM events WHERE kind='task' AND state IN ('pending','running','queued') AND owner=?", u.ID).Scan(&count); e != nil {
		return e
	}
	if count+n > 100 || len(a.running)+n > 200 {
		return fail(429, "等待中的任务过多，请稍后重试")
	}
	return nil
}

func (a *App) insertTask(tx *sql.Tx, u Actor, h Host, in TaskSpec, state string, nonce any) (Event, error) {
	ts := now()
	detail := redact(in.Command)
	res, e := tx.Exec(`INSERT INTO events(at,updated,kind,actor,owner,source,ip,target,label,detail,state,timeout,nonce)
 VALUES(?,?,'task',?,?,?,?,?,?,?,?,?,?)`, ts, ts, u.Name, u.ID, u.Source, u.IP, h.ID, h.label(), detail, state, in.Timeout, nonce)
	if e != nil {
		return Event{}, e
	}
	id, e := res.LastInsertId()
	if e != nil {
		return Event{}, e
	}
	if _, e = tx.Exec("UPDATE events SET secret=? WHERE id=?", a.seal(fmt.Sprint("task:", id), []byte(in.Command)), id); e != nil {
		return Event{}, e
	}
	if nonce != nil && strings.Contains(detail, "••••••") {
		sum := sha256.Sum256([]byte(in.Command))
		sealed := a.seal(fmt.Sprint("retry:", id), sum[:])
		if _, e = tx.Exec("INSERT INTO masked_requests(event_id,sealed_digest) VALUES(?,?)", id, sealed); e != nil {
			return Event{}, e
		}
	}
	// Capture the complete event before committing. A failed read must
	// not leave a queued job with no worker. Only the response omits IP.
	return readEvent(tx.QueryRow("SELECT "+fields+" FROM events WHERE id=?", id))
}

func (a *App) waitForTask(w http.ResponseWriter, r *http.Request, v Event, worker *taskWorker) error {
	// Leave a small part of the three-second budget for rechecking access
	// and fetching the result. Neither read should wait indefinitely for SQLite.
	const budget = 3 * time.Second
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()
	if worker != nil {
		select {
		case <-worker.done:
		case <-time.After(budget - 100*time.Millisecond):
		case <-r.Context().Done():
			return r.Context().Err()
		}
	}
	// An accepted task outlives both the request and a revoked grant.
	// Recheck access before returning any newly available output.
	receipt := func() error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		return reply(w, Event{ID: v.ID, Kind: v.Kind, Target: v.Target, State: v.State,
			Msg: "已提交，暂时无法读取最新状态。请按编号查询，无需重新提交。"})
	}
	u, err := a.authenticate(r.WithContext(ctx))
	if errors.Is(err, context.DeadlineExceeded) {
		return receipt()
	}
	if err != nil || u.Inspect || !u.allows(v.Target) {
		return fail(403, fmt.Sprintf("任务 #%d 已提交，当前无法读取结果，请在工作台核对", v.ID))
	}
	latest, err := a.getEvent(ctx, u, v.ID, true)
	if err != nil {
		return receipt()
	}
	if latest.State == "queued" || latest.State == "running" || latest.State == "canceling" {
		latest.Output = ""
	}
	// Bound the first result on the wire as well as in the AI context.
	if len(latest.Output) > outputBudget || len(jsonBytes(latest.Output))-2 > outputBudget {
		page, err := tailPage(latest, 50, 0)
		if err != nil {
			return err
		}
		return reply(w, page)
	}
	return reply(w, latest)
}

func (a *App) taskCommand(id int64) (string, error) {
	var b []byte
	if err := a.db.QueryRow("SELECT secret FROM events WHERE id=?", id).Scan(&b); err != nil {
		return "", err
	}
	cmd, e := a.open(fmt.Sprint("task:", id), b)
	return string(cmd), e
}

// Call under tasksMu. Read only IDs selected by SQLite, so a task which
// already moved from queued to running is never stopped by a token change.
// The caller must wait for its transaction to commit before signaling.
func (a *App) collectTaskStops(rows *sql.Rows, err error) (func(), error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stops []func()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if worker := a.running[id]; worker != nil {
			stops = append(stops, worker.cancel)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return func() {
		for _, stop := range stops {
			stop()
		}
	}, nil
}

// Expired grants cannot be approved or dispatched. Do not wait for an
// execution slot before releasing their queued tasks and stored commands.
func (a *App) expireApprovals() error {
	a.tasksMu.Lock()
	defer a.tasksMu.Unlock()
	ts := now()
	stop, err := a.collectTaskStops(a.db.Query(`UPDATE events SET state='rejected',secret=NULL,updated=?,msg='原令牌已失效'
		WHERE kind='task' AND state IN ('pending','queued') AND owner!='admin'
		AND NOT EXISTS (SELECT 1 FROM tokens WHERE id=events.owner AND revoked=0 AND expires>?)
		RETURNING id`, ts, ts))
	if err != nil {
		return err
	}
	stop()
	return nil
}

func (a *App) taskAction(w http.ResponseWriter, r *http.Request, u Actor) error {
	id, err := eventID(r)
	if err != nil {
		return err
	}
	action := r.PathValue("action")
	unlock := lockUntilReply(&a.tasksMu)
	defer unlock()
	v, e := a.getEvent(r.Context(), u, id, false)
	if e != nil {
		return e
	}
	if v.Kind != "task" {
		return fail(404, "找不到任务")
	}
	if action != "cancel" && !u.Admin {
		return fail(403, "需要管理员审批")
	}
	// A retry after a lost response observes the original decision. Don't
	// signal the worker or record a second cancellation.
	if action == "cancel" && (v.State == "canceling" || v.State == "canceled") {
		unlock()
		return reply(w, v)
	}
	h := Host{ID: v.Target, Name: v.Label}
	var next, detail string
	var stop func()
	switch action {
	case "approve":
		if len(a.running) >= 200 {
			return fail(429, "任务队列已满，请稍后再批准")
		}
		if v.State != "pending" {
			return fail(409, "此任务已处理")
		}
		if err := a.checkTaskGrant(r.Context(), Actor{ID: v.Owner}, v.Target); err != nil {
			if errors.Is(err, errTaskGrant) {
				return fail(409, "原令牌已失效，请拒绝该任务")
			}
			return err
		}
		if _, e = a.host(v.Target); e != nil {
			return e
		}
		next, detail = "queued", fmt.Sprintf("批准任务 #%d", id)
	case "reject", "cancel":
		detail = fmt.Sprintf("终止任务 #%d · %s", id, action)
		if v.State == "pending" {
			next = "rejected"
			if action == "cancel" {
				next = "canceled"
			}
		} else if action == "cancel" && a.running[id] != nil && (v.State == "running" || v.State == "queued") {
			next, stop = "canceling", a.running[id].cancel
		} else {
			return fail(409, "此任务无法再取消或拒绝")
		}
	default:
		return fail(404, "操作不存在")
	}
	// A queued worker can acquire a slot while cancellation is in progress.
	// Allow that transition but never overwrite an already finished task.
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	result, e := tx.Exec(`UPDATE events SET state=?,updated=?,
		secret=CASE WHEN ? IN ('rejected','canceled') THEN NULL ELSE secret END
		WHERE id=? AND (state=? OR (?='canceling' AND state='running'))`,
		next, now(), next, id, v.State, next)
	if e != nil {
		return e
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fail(409, "任务状态已变化，请刷新后重试")
	}
	if _, e = insertEvent(tx, u, "access", h, detail, "success", id); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	// Dispatch and cancellation are irreversible. Only signal the worker
	// after both the decision and the audit event are durable.
	if next == "queued" {
		a.startLocked(v)
	} else if stop != nil {
		stop()
	}
	v, e = a.getEvent(r.Context(), u, id, false)
	if e != nil {
		return e
	}
	unlock()
	return reply(w, v)
}

type taskWorker struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Queue and cancellation are owned by the server, never the originating HTTP request.
func (a *App) startLocked(v Event) {
	ctx, cancel := context.WithCancel(context.Background())
	worker := &taskWorker{cancel: cancel, done: make(chan struct{})}
	a.running[v.ID] = worker
	a.jobs.Add(1)
	go func() {
		defer a.jobs.Done()
		defer close(worker.done)
		defer cancel()
		select {
		case a.workers <- struct{}{}:
			defer func() { <-a.workers }()
		case <-ctx.Done():
			a.tasksMu.Lock()
			defer a.tasksMu.Unlock()
			delete(a.running, v.ID)
			a.finish(v.ID, "canceled", "已取消排队", nil, nil)
			return
		}
		if v.Inspection {
			a.runApprovedInspection(ctx, v)
		} else {
			a.run(ctx, v)
		}
	}()
}

var errTaskGrant = errors.New("原令牌已失效")

// Approval and dispatch must distinguish confirmed withdrawal from a
// temporary failure to read the grant.
func (a *App) checkTaskGrant(ctx context.Context, u Actor, target string) error {
	if u.Admin {
		return nil
	}
	grant, err := a.tokenActor(ctx, "id", u.ID)
	var ae apiError
	if (errors.As(err, &ae) && ae.status == http.StatusUnauthorized) || (err == nil && (grant.Inspect || !grant.allows(target))) {
		return errTaskGrant
	}
	return err
}

func (a *App) run(parent context.Context, v Event) {
	ctx, cancel := context.WithTimeout(parent, time.Duration(v.Timeout)*time.Second)
	defer cancel()
	output := &limitedOutput{}
	var attempted, started bool
	finish := func(e, cause error, at int64) {
		data, _ := output.snapshot(-1)
		a.tasksMu.Lock()
		defer a.tasksMu.Unlock()
		// Honor a cancellation accepted before the final write. Keep the
		// execution deadline independent of output processing and lock waits.
		if err := parent.Err(); err != nil {
			cause, at = err, now()
		}
		state := "success"
		msg := ""
		var code *int
		var ae apiError
		if cause != nil {
			state = "canceled"
			if errors.Is(cause, context.DeadlineExceeded) {
				state = "timeout"
			}
			msg = "已停止等待并请求中断。已派生的远端进程可能继续运行，请核实。"
		} else if errors.Is(e, errTaskGrant) || (errors.As(e, &ae) && ae.status == http.StatusGone) {
			state, msg = "rejected", e.Error()
		} else if started {
			state, msg, code = sshExit(e)
		} else if attempted {
			state, msg = sshStartFailure(e)
		} else {
			state = "failed"
			msg = message(e)
			if msg == "服务内部错误" {
				msg = "SSH 任务启动失败"
			}
		}
		// A failed write queues the final result for retry. Do not accept
		// a late cancellation while the database still says "running".
		delete(a.running, v.ID)
		a.finishAt(v.ID, at, state, msg, code, data)
	}
	result := func(err error) { finish(err, ctx.Err(), now()) }
	u := Actor{ID: v.Owner, Name: v.Actor, Source: v.Source, IP: v.IP, Admin: v.Owner == "admin"}
	if err := a.checkTaskGrant(ctx, u, v.Target); err != nil {
		result(err)
		return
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
	if err := a.checkTaskGrant(ctx, u, v.Target); err != nil {
		result(err)
		return
	}
	attempted = true
	if e = s.Start(cmd); e != nil {
		result(e)
		return
	}
	started = true
	// Wait joins the output readers, including after a timeout closes the
	// connection. Capture its outcome before canceling any pending progress
	// write so SQLite delays cannot change the status or inflate the duration.
	type exit struct {
		err, cause error
		at         int64
	}
	done := make(chan exit, 1)
	go func() {
		err := s.Wait()
		done <- exit{err, ctx.Err(), now()}
		cancel()
	}()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	var last int64
	var warned time.Time
	for {
		select {
		case status := <-done:
			finish(status.err, status.cause, status.at)
			return
		case <-tick.C:
			snapshot, n := output.snapshot(last)
			if n == last {
				continue
			}
			// The command and SSH login were durably recorded before Start.
			// A failed progress snapshot must not interrupt or re-run the
			// command. Retry the latest bounded buffer even if it stays idle.
			data := a.seal(fmt.Sprint("result:", v.ID), snapshot)
			if _, err := a.db.ExecContext(ctx, "UPDATE events SET updated=?,result=? WHERE id=?", now(), data, v.ID); err != nil {
				if ctx.Err() == nil && time.Since(warned) >= time.Minute {
					warned = time.Now()
					log.Printf("任务 #%d 暂时无法保存进度，将重试写入: %v", v.ID, err)
				}
				continue
			}
			last = n
		}
	}
}
