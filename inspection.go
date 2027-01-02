package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"
)

// A single request must fit two waves of five probes. The pool bounds actual
// SSH work globally; the request deadline also covers waiting for a slot.
const inspectionDeadline = 13 * time.Second

func (a *App) inspectHosts(w http.ResponseWriter, r *http.Request, u Actor) error {
	var req InspectionRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if r.URL.RawQuery != "" {
		return fail(400, "巡检不接受查询参数")
	}
	if err := checkInspectionInput(req); err != nil {
		return fail(400, err.Error())
	}
	ctx, cancel := context.WithTimeout(r.Context(), inspectionDeadline)
	defer cancel()
	if u.Session != nil {
		stop := context.AfterFunc(u.Session.ctx, cancel)
		defer stop()
	}
	targets, err := a.inspectionTargets(ctx, u, req.Targets)
	if err != nil {
		return err
	}
	var results []InspectionResult
	direct := u.Admin || u.Auto || u.Inspect
	if direct {
		results, err = a.runInspections(ctx, u, targets, 0)
	} else {
		// Even a warm cache is off limits until the user approves each task.
		results, err = a.queueInspections(ctx, u, targets, req.RequestID)
	}
	if err != nil {
		return err
	}
	// A fast host can change while a slower peer is still being sampled.
	// Compare the whole batch against one inventory snapshot. A successful
	// collection remains in the audit, but its stale metrics stay private.
	if direct && len(targets) > 1 {
		latest, err := a.inspectionInventory(r.Context(), req.Targets)
		if err != nil {
			return err
		}
		for i, h := range targets {
			current := latest[h.ID]
			if current.Workspace != nil || inspectionSnapshot(h) != inspectionSnapshot(current) {
				results[i] = InspectionResult{Target: h.ID, Name: h.Name}
				results[i].setFailure("host_changed")
			}
		}
	}
	// The caller may have lost access while another host was responding.
	if err = a.checkInspectionAccess(r.Context(), u, req.Targets); err != nil {
		return err
	}
	return reply(w, InspectionResponse{Results: results})
}

// Check the complete set before looking up *any* host. Do not distinguish a
// non-existent ID from another user's target when it is outside the grant.
func (a *App) checkInspectionAccess(ctx context.Context, u Actor, ids []string) error {
	if u.Admin {
		if u.Session == nil || u.Session.ctx.Err() != nil || !time.Now().Before(u.Session.expires) {
			return fail(401, "请重新登录")
		}
		return nil
	}
	current, err := a.tokenActor(ctx, "id", u.ID)
	if err != nil {
		return err
	}
	if current.Inspect != u.Inspect || current.Auto != u.Auto {
		return fail(403, "令牌权限已变化，请重新确认")
	}
	for _, id := range ids {
		if !current.allows(id) {
			return fail(403, "存在未授权的目标，整批巡检未获许可")
		}
	}
	return nil
}

func inspectionSnapshot(h hostRecord) batchTarget {
	return batchTarget{Target: h.ID, Name: h.Name, Revision: h.Revision}
}

// Only public metadata is needed to prepare a batch. Credentials are opened
// inside an admitted cache miss, not for a hit or a request awaiting approval.
func (a *App) inspectionTargets(ctx context.Context, u Actor, ids []string) ([]hostRecord, error) {
	if err := a.checkInspectionAccess(ctx, u, ids); err != nil {
		return nil, err
	}
	inventory, err := a.inspectionInventory(ctx, ids)
	if err != nil {
		return nil, err
	}
	targets := make([]hostRecord, len(ids))
	for i, id := range ids {
		h, ok := inventory[id]
		if !ok {
			return nil, fail(404, "主机不存在或已移除")
		}
		if !isSSHHostID(id) || h.ID != id || h.Workspace != nil || h.Fingerprint == "" {
			return nil, fail(400, "仅支持已核验指纹的 SSH 主机")
		}
		targets[i] = h
	}
	return targets, nil
}

func (a *App) inspectionInventory(ctx context.Context, ids []string) (map[string]hostRecord, error) {
	rows, err := a.db.QueryContext(ctx, "SELECT id,public FROM hosts WHERE id IN (SELECT value FROM json_each(?))", string(jsonBytes(ids)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hosts := make(map[string]hostRecord, len(ids))
	for rows.Next() {
		var id string
		var data []byte
		var h hostRecord
		if err = rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(data, &h); err != nil {
			return nil, err
		}
		hosts[id] = h
	}
	return hosts, rows.Err()
}

func (a *App) runInspections(ctx context.Context, u Actor, targets []hostRecord, parent int64) ([]InspectionResult, error) {
	// Commit the whole audit admission before the first SSH connection.
	eventIDs, err := a.beginInspections(ctx, u, targets, parent)
	if err != nil {
		return nil, err
	}
	results := make([]InspectionResult, len(targets))
	errs := make([]error, len(targets))
	var group sync.WaitGroup
	for i, h := range targets {
		group.Go(func() {
			results[i], errs[i] = a.inspectOne(ctx, u, h, eventIDs[i])
		})
	}
	group.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return results, nil
}

func (a *App) beginInspections(ctx context.Context, u Actor, targets []hostRecord, parent int64) ([]int64, error) {
	a.tasksMu.Lock()
	defer a.tasksMu.Unlock()
	ids := make([]string, len(targets))
	for i, h := range targets {
		ids[i] = h.ID
	}
	if err := a.checkInspectionAccess(ctx, u, ids); err != nil {
		return nil, err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	events := make([]int64, len(targets))
	for i, h := range targets {
		expected := inspectionSnapshot(h)
		if _, err = expected.host(ctx, tx); err != nil {
			return nil, err
		}
		events[i], err = insertEvent(tx, u, "inspect", h.Host, "主机巡检", "running", parent)
		if err != nil {
			return nil, err
		}
	}
	return events, tx.Commit()
}

func (a *App) inspectOne(ctx context.Context, u Actor, h hostRecord, eventID int64) (InspectionResult, error) {
	v := InspectionResult{Target: h.ID, Name: h.Name}
	// No sharing across grants, host edits or credential rotations.
	key := string(jsonBytes([]string{u.ID, h.ID, h.Revision}))
	info, at, cached, err := a.inspections.get(ctx, key, func(probe context.Context) (*HostInfo, error) {
		if e := a.checkInspectionAccess(probe, u, []string{h.ID}); e != nil {
			return nil, e
		}
		current, _, e := a.hostSnapshot(h.ID)
		if e != nil {
			return nil, e
		}
		if current.Revision != h.Revision || current.ID != h.ID || current.Workspace != nil {
			return nil, fail(409, "主机已更改，请重新巡检")
		}
		client, e := a.loginSSH(probe, u, current.Host, eventID)
		if e != nil {
			return nil, e
		}
		defer client.Close()
		if e = a.checkInspectionAccess(probe, u, []string{h.ID}); e != nil {
			return nil, e
		}
		sample, e := collectHostInfo(probe, client)
		if e != nil {
			return nil, e
		}
		// Never place a result collected after revocation in the cache.
		if e = a.checkInspectionAccess(probe, u, []string{h.ID}); e != nil {
			return nil, e
		}
		return sample, nil
	})
	if err == nil && ctx.Err() == nil {
		expected := inspectionSnapshot(h)
		_, err = expected.host(ctx, a.db)
	}
	var ae apiError
	note := ""
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		v.State, v.Message = "timeout", "巡检超时，请稍后重试"
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		v.State, v.Message = "canceled", "巡检已取消"
	case errors.Is(err, errFingerprint):
		v.setFailure("host_key_mismatch")
	case errors.Is(err, errSSHUnreachable):
		v.setFailure("ssh_unreachable")
	case errors.Is(err, errSSHLogin):
		v.setFailure("ssh_login_failed")
	case errors.Is(err, errInspectionData):
		v.setFailure("metrics_unavailable")
	case errors.As(err, &ae) && (ae.status == 409 || ae.status == 404):
		v.setFailure("host_changed")
	case err != nil || info == nil:
		v.setFailure("")
	default:
		v.State, v.Info, v.CollectedAt, v.Cached = "success", info, at, cached
		if cached {
			note = "复用近期采集结果"
		}
	}
	if v.Message != "" {
		note = v.Message
	}
	// Raw output, addresses, credentials and metric history are not stored.
	if err := a.finish(eventID, v.State, note, nil, nil); err != nil {
		return InspectionResult{}, fail(500, "未能记录巡检结果")
	}
	return v, nil
}
