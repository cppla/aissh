package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// A workspace is also a host. Its immutable ID, not the display name, is
// used by the existing token grants, task queue and audit trail.
type workspace struct {
	resources
	Mode    string `json:"mode"`
	State   string `json:"state"`
	Created int64  `json:"created"`
}

type workspaceInput struct {
	Name    string  `json:"name"`
	Mode    string  `json:"mode"`
	TTL     int     `json:"ttlMinutes"`
	CPU     float64 `json:"cpu"`
	Memory  int     `json:"memory"`
	Network bool    `json:"network"`
}

func (in workspaceInput) host() (Host, error) {
	name := strings.TrimSpace(in.Name)
	if !validName(name) || len([]rune(name)) > 40 || strings.ContainsAny(name, `/\`) ||
		strings.IndexFunc(name, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) != -1 ||
		strings.EqualFold(name, "cloud") || strings.EqualFold(name, "cloudshell") || workspaceID.MatchString(name) {
		return Host{}, fail(400, "请输入 1 至 40 个字符的工作空间名称，不能使用保留名称或路径")
	}
	s := &workspace{Mode: in.Mode, State: "creating", Created: now(), resources: resources{CPU: in.CPU, Memory: in.Memory, Network: in.Network}}
	if s.CPU == 0 {
		s.CPU = 1
	}
	if s.Memory == 0 {
		s.Memory = 512
	}
	switch in.Mode {
	case "persistent":
		if in.TTL != 0 {
			return Host{}, fail(400, "持久空间不能设置到期时间")
		}
	case "temporary":
		if in.TTL < 1 || in.TTL > 7*24*60 {
			return Host{}, fail(400, "临时空间有效期为 1 分钟至 7 天")
		}
		s.Expires = s.Created + int64(in.TTL)*60000
	default:
		return Host{}, fail(400, "请选择持久空间或临时空间")
	}
	if !s.valid() {
		return Host{}, fail(400, "请选择支持的 CPU 和内存上限")
	}
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Host{}, err
	}
	id := "cs-" + hex.EncodeToString(random[:])
	return Host{ID: id, Name: name, Address: id, Port: 2222, User: "shell", Auth: "key", Workspace: s}, nil
}

func (h *Host) workspaceIdentity(root string) error {
	if !workspaceID.MatchString(h.ID) {
		return fail(400, "无效的工作空间 ID")
	}
	dir := filepath.Join(root, h.ID)
	h.socket = filepath.Join(dir, "ssh.sock")
	info, e := os.Lstat(h.socket)
	if e != nil || info.Mode()&os.ModeSocket == 0 {
		return fail(503, "CloudShell 尚未就绪，请稍后重试")
	}
	return h.readIdentity(dir)
}

func (a *App) workspaceHosts(ctx context.Context) ([]Host, error) {
	list := []Host{}
	rows, err := a.db.QueryContext(ctx, "SELECT public FROM hosts WHERE id GLOB 'cs-*' AND length(id)=27 ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b []byte
		var h Host
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, &h); err != nil {
			return nil, err
		}
		if h.Workspace == nil || !workspaceID.MatchString(h.ID) {
			return nil, errors.New("invalid workspace record")
		}
		list = append(list, h)
	}
	return list, rows.Err()
}
func (a *App) workspaceHost(id string) (Host, error) {
	var h Host
	if !workspaceID.MatchString(id) {
		return h, fail(404, "找不到工作空间")
	}
	var b []byte
	err := a.db.QueryRow("SELECT public FROM hosts WHERE id=?", id).Scan(&b)
	if err == sql.ErrNoRows {
		return h, fail(404, "找不到工作空间")
	}
	if err != nil {
		return h, err
	}
	if err = json.Unmarshal(b, &h); err != nil {
		return h, err
	}
	if h.ID != id || h.Workspace == nil {
		return Host{}, fail(404, "找不到工作空间")
	}
	return h, nil
}
func (a *App) state(h Host, state string) error {
	h.Workspace.State = state
	_, err := a.db.Exec("UPDATE hosts SET public=? WHERE id=?", jsonBytes(h), h.ID)
	return err
}

func (a *App) listWorkspaces(w http.ResponseWriter, r *http.Request, u Actor) error {
	list, err := a.workspaceHosts(r.Context())
	if err != nil {
		return err
	}
	return reply(w, object{"enabled": a.manager != nil, "standalone": a.standalone, "limit": maxWorkspaces, "items": list, "now": now()})
}

func (a *App) createWorkspace(w http.ResponseWriter, r *http.Request, u Actor) error {
	if a.manager == nil {
		return fail(503, "请启用 CloudShell 管理服务")
	}
	var in workspaceInput
	if err := decode(w, r, &in); err != nil {
		return err
	}
	unlock := lockUntilReply(&a.workspaceMu)
	defer unlock()
	if err := r.Context().Err(); err != nil {
		return err
	}
	list, err := a.workspaceHosts(r.Context())
	if err != nil {
		return err
	}
	// Waiting for another operation or for the DB must not consume the TTL.
	h, err := in.host()
	if err != nil {
		return err
	}
	if a.standalone && h.Workspace.CPU != float64(int(h.Workspace.CPU)) {
		return fail(400, "单容器模式支持 1、2 或 4 个逻辑核")
	}
	if len(list) >= maxWorkspaces {
		return fail(409, fmt.Sprintf("最多创建 %d 个工作空间，请先删除不再使用的空间", maxWorkspaces))
	}
	s := h.Workspace
	mode := "持久"
	if s.Mode == "temporary" {
		mode = fmt.Sprintf("临时 · %d 分钟", in.TTL)
	}
	net := "关闭网络"
	if s.Network {
		net = "允许联网"
	}
	detail := fmt.Sprintf("创建%s CloudShell · %g CPU · %d MiB · %s", mode, s.CPU, s.Memory, net)
	event, err := a.event(u, "workspace", h, detail, "running", 0)
	if err != nil {
		return err
	}
	// Save the intention first. If the service exits midway, the reconciler
	// can find the exact ID even when Docker has created only the home volume.
	if _, err = a.db.Exec("INSERT INTO hosts(id,name,public,secret) VALUES(?,?,?,X'')", h.ID, h.Name, jsonBytes(h)); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			err = fail(409, "该名称已用于主机或工作空间")
		}
		a.finish(event, "failed", message(err), nil, nil)
		return err
	}
	if err = a.changeWorkspace(&h, "create"); err != nil {
		a.finish(event, "failed", message(err), nil, nil)
		return err
	}
	a.finish(event, "success", "", nil, nil)
	unlock()
	return reply(w, h)
}

var workspaceActions = map[string]string{
	"start": "启动", "stop": "停止", "restart": "重启", "rebuild": "重建", "delete": "删除",
}

var errWorkspacePending = fail(409, "上次操作仍在处理中，请稍后查看工作空间状态")

// Under workspaceMu, bind the confirmation to its audit event before calling
// the manager. A zero event ID means the operation already succeeded.
func (a *App) beginWorkspaceAction(u Actor, h Host, action, key string) (int64, error) {
	if key != "" {
		var target, previous, state string
		err := a.db.QueryRow(`SELECT e.target,r.action,e.state FROM workspace_requests r
			JOIN events e ON e.id=r.event_id WHERE r.request_hash=?`, key).Scan(&target, &previous, &state)
		if err == nil {
			if target != h.ID || previous != action {
				return 0, fail(409, "该请求标识已用于其他工作空间操作")
			}
			switch state {
			case "success":
				if h.Workspace.State != "running" {
					return 0, fail(409, "上次操作已完成，但工作空间当前未运行")
				}
				return 0, nil
			case "running":
				return 0, errWorkspacePending
			case "failed":
				return 0, fail(409, "上次操作失败，未重复执行，请检查工作空间状态后重新确认")
			default:
				return 0, fail(409, "上次操作已中断，结果未知，未重复执行，请检查工作空间状态")
			}
		}
		if err != sql.ErrNoRows {
			return 0, err
		}
	}
	if action == "restart" && h.Workspace.State != "running" {
		return 0, errRestartNotRunning
	}
	detail := workspaceActions[action] + " CloudShell"
	if key == "" {
		return a.event(u, "workspace", h, detail, "running", 0)
	}
	tx, err := a.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := insertEvent(tx, u, "workspace", h, detail, "running", 0)
	if err != nil {
		return 0, err
	}
	if _, err = tx.Exec("INSERT INTO workspace_requests(request_hash,action,event_id) VALUES(?,?,?)", key, action, id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (a *App) workspaceAction(w http.ResponseWriter, r *http.Request, u Actor) error {
	if a.manager == nil {
		return fail(503, "未配置 CloudShell 管理服务")
	}
	action := r.PathValue("action")
	if r.Method == http.MethodDelete {
		action = "delete"
	} else if action == "delete" {
		return fail(405, "请使用删除接口并确认名称")
	}
	if _, ok := workspaceActions[action]; !ok {
		return fail(404, "未知工作空间操作")
	}
	var in struct {
		Confirm   string `json:"confirm"`
		RequestID string `json:"request_id"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	var key string
	var pending bool
	if in.RequestID != "" {
		if action != "restart" && action != "rebuild" {
			return fail(400, "仅重启和重建支持请求标识")
		}
		if len(in.RequestID) > 100 || strings.TrimSpace(in.RequestID) != in.RequestID {
			return fail(400, "请求标识最长 100 字节，首尾不能有空白")
		}
		key = digest(in.RequestID)
		// An accepted request can hold workspaceMu for the entire manager
		// timeout. Report it promptly; decisions to act still happen under lock.
		err := a.db.QueryRowContext(r.Context(), `SELECT EXISTS(
			SELECT 1 FROM workspace_requests r JOIN events e ON e.id=r.event_id
			WHERE r.request_hash=? AND r.action=? AND e.target=? AND e.state='running')`,
			key, action, r.PathValue("id")).Scan(&pending)
		if err != nil {
			return err
		}
	}
	// A pending retry only reads the current target. Its audit completion
	// may have been delayed past expiration or removal.
	var unlock func()
	if !pending {
		unlock = lockUntilReply(&a.workspaceMu)
		defer unlock()
	}
	if err := r.Context().Err(); err != nil {
		return err
	}
	h, err := a.workspaceHost(r.PathValue("id"))
	if err != nil {
		return err
	}
	if action == "delete" && in.Confirm != h.Name {
		return fail(400, "请输入完整的工作空间名称以确认永久删除")
	}
	if action != "delete" && (h.Workspace.expired() || h.Workspace.State == "deleting") {
		return fail(410, "工作空间已到期或正在删除")
	}
	if pending {
		return errWorkspacePending
	}
	event, err := a.beginWorkspaceAction(u, h, action, key)
	if err != nil {
		return err
	}
	if event == 0 {
		unlock()
		return reply(w, struct {
			Host
			Replayed bool `json:"replayed"`
		}{h, true})
	}
	// Serialize admissions with submit/approval, without holding the jobs lock
	// across any Docker request. Existing terminals close with the container.
	a.tasksMu.Lock()
	var busy int
	err = a.db.QueryRow("SELECT count(*) FROM events WHERE target=? AND kind='task' AND state IN ('running','pending','queued','canceling')", h.ID).Scan(&busy)
	if err == nil && busy > 0 {
		err = fail(409, "请先结束后台任务，并处理待审批的请求")
	}
	if err == nil {
		next := "updating"
		if action == "delete" {
			next = "deleting"
		}
		err = a.state(h, next)
	}
	a.tasksMu.Unlock()
	if err == nil {
		err = a.changeWorkspace(&h, action)
	}
	if err != nil {
		a.finish(event, "failed", message(err), nil, nil)
		return err
	}
	if err := a.finish(event, "success", "", nil, nil); err != nil && key != "" {
		return fail(503, "工作空间操作已执行，结果尚未保存，请用原请求确认")
	}
	unlock()
	if action == "delete" {
		return reply(w, object{"ok": true})
	}
	return reply(w, h)
}

// Complete accepted operations even if the browser tab is closed. "deleting"
// is durable and retried after a crash or a temporary manager outage.
func (a *App) changeWorkspace(h *Host, action string) error {
	req := managerRequest{ID: h.ID, Action: action}
	if action == "create" {
		req.Spec = &h.Workspace.resources
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	states, err := a.manager.call(ctx, req)
	if err != nil {
		if action == "create" {
			var ae apiError
			if errors.As(err, &ae) && (ae.status == 409 || ae.status == 400) {
				// Conflicts are never grounds for adopting or deleting existing resources.
				_, _ = a.db.Exec("DELETE FROM hosts WHERE id=?", h.ID)
			} else {
				if e := a.state(*h, "deleting"); e != nil {
					return e
				}
				if e := a.deleteWorkspace(ctx, *h, ""); e != nil {
					log.Printf("create rollback %s: %v", h.ID, e)
				}
			}
		} else if h.Workspace.expired() {
			// A 410 during restart or rebuild means the manager is reachable.
			// Try deletion now, but never repeat a failed delete here.
			managerErr := err
			var ae apiError
			if action != "delete" && errors.As(err, &ae) && ae.status == http.StatusGone {
				managerErr = nil
			}
			a.cleanupIfDue(ctx, *h, managerErr)
			if action != "delete" {
				return fail(410, "临时 CloudShell 已到期")
			}
		} else if action != "delete" {
			state := "error"
			if action == "restart" && errors.Is(err, errRestartNotRunning) {
				state = "stopped"
			}
			if e := a.state(*h, state); e != nil {
				return e
			}
		}
		return err
	}
	if action == "delete" {
		return a.forgetWorkspace(*h, "")
	}
	state := states[h.ID]
	// sshd and its Unix listener start after the Engine's start response.
	for deadline := time.Now().Add(8 * time.Second); state == "running" && !h.Workspace.expired(); {
		err = h.workspaceIdentity(a.channels)
		if err == nil || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if a.cleanupIfDue(ctx, *h, nil) {
		return fail(410, "临时 CloudShell 已到期")
	}
	if state != "running" && state != "stopped" {
		return fail(502, "未找到工作空间，请检查 CloudShell 管理服务")
	}
	if err == nil {
		return a.state(*h, state)
	}
	if e := a.state(*h, "error"); e != nil {
		return e
	}
	if errors.Is(err, os.ErrNotExist) {
		return fail(503, "连接身份缺失，请检查 CloudShell 日志")
	}
	return err
}

func workspaceSystem() Actor {
	return Actor{ID: "system", Name: "系统", Source: "CloudShell"}
}

func (a *App) deleteWorkspace(ctx context.Context, h Host, cleanupDetail string) error {
	if _, err := a.manager.call(ctx, managerRequest{Action: "delete", ID: h.ID}); err != nil {
		return err
	}
	return a.forgetWorkspace(h, cleanupDetail)
}

// Remove the exact grant, not other targets on the same token. The original
// actor and target IDs remain in events, even if the name is reused later.
func (a *App) forgetWorkspace(h Host, cleanupDetail string) error {
	a.tasksMu.Lock()
	defer a.tasksMu.Unlock()
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = removeTargetGrants(tx, h.ID); err != nil {
		return err
	}
	result, err := tx.Exec("DELETE FROM hosts WHERE id=?", h.ID)
	if err != nil {
		return err
	}
	// Explicit operations already have their own running event. Automatic
	// cleanup must retain the deleting row until its audit is durable too.
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 1 && cleanupDetail != "" {
		if _, err := insertEvent(tx, workspaceSystem(), "workspace", h, cleanupDetail, "success", 0); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (a *App) expireJobs(id string) error {
	a.tasksMu.Lock()
	defer a.tasksMu.Unlock()
	// Expiration is independent of the manager's ability to remove files.
	// Withdraw access and reject undispatched requests in one local transaction.
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = removeTargetGrants(tx, id); err != nil {
		return err
	}
	stop, err := a.collectTaskStops(tx.Query("SELECT id FROM events WHERE target=? AND state IN ('queued','running','canceling') AND kind='task'", id))
	if err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE events SET state='rejected',secret=NULL,updated=?,msg='临时 CloudShell 已到期' WHERE target=? AND state IN ('pending','queued') AND kind='task'", now(), id); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	stop()
	return nil
}
func (a *App) cleanupWorkspace(ctx context.Context, h Host, managerErr error) error {
	first := h.Workspace.State != "deleting"
	if h.Workspace.expired() {
		if err := a.expireJobs(h.ID); err != nil {
			return err
		}
	}
	if first {
		if err := a.state(h, "deleting"); err != nil {
			return err
		}
	}
	detail := "完成 CloudShell 清理"
	if h.Workspace.expired() {
		detail = "临时 CloudShell 到期，自动清理空间和文件"
	}
	// If the manager just failed, retire local access now and leave the
	// durable deletion for maintenance instead of blocking on it again.
	err := managerErr
	if err == nil {
		err = a.deleteWorkspace(ctx, h, detail)
	}
	if err != nil {
		if first {
			_ = a.record(workspaceSystem(), "workspace", h, detail+" · 等待重试", "failed", 0)
		}
		return err
	}
	return nil
}

// A manager call can outlast the remaining TTL. Never publish its stale
// response, even if cleanup has to be retried on the next maintenance pass.
func (a *App) cleanupIfDue(ctx context.Context, h Host, managerErr error) bool {
	if !h.Workspace.expired() && h.Workspace.State != "deleting" {
		return false
	}
	if err := a.cleanupWorkspace(ctx, h, managerErr); err != nil {
		log.Printf("workspace cleanup %s: %v", h.ID, err)
	}
	return true
}

func (a *App) reconcile(ctx context.Context) error {
	a.workspaceMu.Lock()
	defer a.workspaceMu.Unlock()
	list, err := a.workspaceHosts(ctx)
	if err != nil || len(list) == 0 {
		return err
	}
	var pending []Host
	for _, h := range list {
		if !a.cleanupIfDue(ctx, h, nil) {
			pending = append(pending, h)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	states, err := a.manager.call(ctx, managerRequest{Action: "list"})
	if err != nil {
		for _, h := range pending {
			a.cleanupIfDue(ctx, h, err)
		}
		return err
	}
	for _, h := range pending {
		state := states[h.ID]
		// Only the single-container supervisor checks for orphaned homes
		// before serving requests. Resume a saved intent that never obtained
		// an identity, without recreating a previously usable space.
		if a.standalone && state == "" && h.Workspace.State == "creating" && h.Fingerprint == "" {
			if a.cleanupIfDue(ctx, h, nil) {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			event, err := a.event(workspaceSystem(), "workspace", h, "恢复未完成的 CloudShell 创建", "running", 0)
			if err != nil {
				return err
			}
			if err = a.changeWorkspace(&h, "create"); err != nil {
				return errors.Join(err, a.finish(event, "failed", message(err), nil, nil))
			}
			if err = a.finish(event, "success", "", nil, nil); err != nil {
				return err
			}
			continue
		}
		if state == "" {
			state = "missing"
		}
		pin := h.Fingerprint
		if state == "running" && h.workspaceIdentity(a.channels) != nil {
			state = "error"
		}
		if a.cleanupIfDue(ctx, h, nil) {
			continue
		}
		if h.Workspace.State != state || pin != h.Fingerprint {
			if err = a.state(h, state); err != nil {
				return err
			}
		}
	}
	return nil
}
func (a *App) maintain(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		if err := a.expireApprovals(); err != nil && ctx.Err() == nil {
			log.Printf("清理失效审批请求失败: %v", err)
		}
		if a.manager != nil {
			if err := a.reconcile(ctx); err != nil && ctx.Err() == nil {
				log.Printf("CloudShell sync: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
