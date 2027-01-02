package main

import (
	"context"
	"time"
)

// A harmless description, never passed to a shell. Only a server-generated
// nonce can identify an inspection task. An ordinary command with the same
// text remains an ordinary command.
const inspectionDescription = "# AiSSH 只读巡检 · 系统、CPU、内存、负载、本地磁盘和 SSH 延迟"

// Submit all approvals atomically using the existing task queue. A retry
// with the same key sees the original decisions, including rejections.
func (a *App) queueInspections(ctx context.Context, u Actor, targets []hostRecord, key string) ([]InspectionResult, error) {
	if key == "" {
		key = randomID(18)
	}
	prefix := "inspect:" + digest(key) + ":"
	a.tasksMu.Lock()
	defer a.tasksMu.Unlock()
	ids := make([]string, len(targets))
	retry := batchRequest{Command: inspectionDescription, Timeout: int(inspectionTimeout / time.Second)}
	for i, h := range targets {
		ids[i] = h.ID
		retry.Targets = append(retry.Targets, inspectionSnapshot(h))
	}
	if err := a.checkInspectionAccess(ctx, u, ids); err != nil {
		return nil, err
	}
	events, err := a.batchEvents(ctx, u, prefix, &retry)
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		if err = a.checkQueue(u, len(targets)); err != nil {
			return nil, err
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		for i, h := range targets {
			snapshot := retry.Targets[i]
			if _, err = snapshot.host(ctx, tx); err != nil {
				return nil, err
			}
			spec := TaskSpec{Target: h.ID, Command: retry.Command, Timeout: retry.Timeout}
			v, err := a.insertTask(tx, u, h.Host, spec, "pending", batchNonce(prefix, i, snapshot))
			if err != nil {
				return nil, err
			}
			events = append(events, v)
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
	}
	conflict := fail(409, "此请求标识已用于其他巡检，请核对原任务")
	if len(events) != len(targets) {
		return nil, conflict
	}
	results := make([]InspectionResult, len(events))
	for i, v := range events {
		if !v.Inspection || v.Target != targets[i].ID {
			return nil, conflict
		}
		results[i] = InspectionResult{Target: v.Target, Name: targets[i].Name, TaskID: v.ID, State: v.State, Message: v.Msg}
	}
	return results, nil
}

// An approved inspection uses the same worker lifetime and encrypted result
// storage as other approved tasks. Never forward an approval description or
// any other user-supplied text to the collector.
func (a *App) runApprovedInspection(parent context.Context, v Event) {
	ctx, cancel := context.WithTimeout(parent, time.Duration(v.Timeout)*time.Second)
	defer cancel()
	u := Actor{ID: v.Owner, Name: v.Actor, IP: v.IP, Source: v.Source}
	state, msg := "failed", "无法完成主机巡检"
	var result []byte
	defer func() {
		a.tasksMu.Lock()
		defer a.tasksMu.Unlock()
		switch {
		case parent.Err() != nil:
			state, msg, result = "canceled", "已取消巡检", nil
		case ctx.Err() != nil:
			state, msg, result = "timeout", "巡检超时", nil
		case a.checkInspectionAccess(context.Background(), u, []string{v.Target}) != nil:
			state, msg, result = "rejected", "原授权已失效或无法核验", nil
		}
		delete(a.running, v.ID)
		a.finish(v.ID, state, msg, nil, result)
	}()
	targets, err := a.inspectionTargets(ctx, u, []string{v.Target})
	if err != nil {
		return
	}
	h := targets[0]
	// The suffix binds the original approval to its inventory revision.
	snapshot := inspectionSnapshot(h)
	res, err := a.db.ExecContext(ctx, `UPDATE events SET state='running',updated=?
        WHERE id=? AND state='queued' AND substr(nonce,-64)=?`, now(), v.ID, digest(string(jsonBytes(snapshot))))
	if err != nil {
		return
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		state, msg = "rejected", "主机已更改，请重新请求巡检"
		return
	}
	rows, err := a.runInspections(ctx, u, targets, v.ID)
	if err != nil {
		return
	}
	row := rows[0]
	state, msg = row.State, row.Message
	if row.State == "success" {
		result = jsonBytes(row)
	}
}
