package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
)

type Host struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Address     string     `json:"address"`
	Port        int        `json:"port"`
	User        string     `json:"user"`
	Group       string     `json:"group"`
	Auth        string     `json:"auth"`
	Fingerprint string     `json:"fingerprint"`
	Workspace   *workspace `json:"workspace,omitempty"`
	Memo        *hostMemo  `json:"memo,omitempty"`
	secret      credential
	socket      string
}

// Keep web edit metadata out of the Host schema used by CLI and MCP.
type hostRecord struct {
	Host
	Revision     string `json:"revision,omitempty"`
	Pinned       bool   `json:"pinned,omitempty"`
	ShareNote    bool   `json:"shareNote,omitempty"`
	NoteRevision string `json:"noteRevision,omitempty"`
}

type credential struct {
	Secret     string `json:"secret"`
	Passphrase string `json:"passphrase"`
}

func (h Host) label() string {
	if h.Workspace != nil {
		return h.Name + " · " + h.ID
	}
	if h.ID == "cloud" && h.socket != "" {
		return h.Name + " · " + h.User
	}
	if h.Address == "" {
		return h.Name
	}
	return fmt.Sprintf("%s · %s@%s", h.Name, h.User, h.addr())
}
func (h Host) addr() string { return net.JoinHostPort(h.Address, strconv.Itoa(h.Port)) }
func validName(s string) bool {
	return strings.TrimSpace(s) != "" && len([]rune(s)) <= 64 && strings.IndexFunc(s, unicode.IsControl) == -1
}

var hostname = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,252}$`)
var sshuser = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_@.-]{0,95}$`)

func (h Host) valid() bool {
	return validName(h.Name) && !strings.EqualFold(h.Name, "cloud") && !strings.EqualFold(h.Name, "cloudshell") && (h.Group == "" || validName(h.Group)) && (hostname.MatchString(h.Address) || net.ParseIP(h.Address) != nil) && h.Port > 0 && h.Port <= 65535 && sshuser.MatchString(h.User) && (h.Auth == "password" || h.Auth == "key")
}
func (h Host) method() (ssh.AuthMethod, error) {
	if h.secret.Secret == "" {
		return nil, fail(400, "缺少登录凭据")
	}
	if h.Auth == "password" {
		return ssh.Password(h.secret.Secret), nil
	}
	var signer ssh.Signer
	var err error
	if h.secret.Passphrase == "" {
		signer, err = ssh.ParsePrivateKey([]byte(h.secret.Secret))
	} else {
		signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(h.secret.Secret), []byte(h.secret.Passphrase))
	}
	if err != nil {
		return nil, fail(400, "无法读取 SSH 私钥，请检查内容与私钥口令")
	}
	return ssh.PublicKeys(signer), nil
}

func (a *App) loadCloud(dir, addr string) error {
	if dir == "" {
		return nil
	}
	host, p, e := net.SplitHostPort(addr)
	if e != nil {
		return e
	}
	port, e := strconv.Atoi(p)
	if e != nil {
		return e
	}
	h := Host{ID: "cloud", Name: "CloudShell", Address: host, Port: port, User: "shell", Auth: "key"}
	if e = h.readIdentity(dir); e != nil {
		return e
	}
	a.cloud = &h
	return nil
}
func (h *Host) readIdentity(dir string) error {
	if filepath.Dir(dir) == standaloneChannels {
		user, err := os.ReadFile(filepath.Join(dir, "user"))
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(strings.TrimPrefix(string(user), "ws"))
		if err != nil || n < 0 || n > maxWorkspaces || string(user) != "ws"+strconv.Itoa(n) {
			return errors.New("CloudShell 用户信息无效")
		}
		h.User = string(user)
		h.socket = filepath.Join(dir, "ssh.sock")
	}
	pin, e := os.ReadFile(filepath.Join(dir, "host.pub"))
	if e != nil {
		return e
	}
	key, _, _, _, e := ssh.ParseAuthorizedKey(pin)
	if e != nil {
		return e
	}
	raw, e := os.ReadFile(filepath.Join(dir, "id"))
	if e != nil {
		return e
	}
	fingerprint := ssh.FingerprintSHA256(key)
	if h.Fingerprint != "" && h.Fingerprint != fingerprint {
		return fail(409, "CloudShell 主机指纹已变化，连接已中止")
	}
	h.Fingerprint = fingerprint
	h.secret = credential{Secret: string(raw)}
	if _, e = h.method(); e != nil {
		return e
	}
	return nil
}
func (a *App) host(id string) (Host, error) {
	h, _, err := a.hostSnapshot(id)
	return h.Host, err
}

// Each SSH host save seals the credential with a fresh nonce, even on a
// rename. The stored blob also identifies the exact revision we just read.
func (a *App) hostSnapshot(id string) (hostRecord, []byte, error) {
	if id == "cloud" && a.cloud != nil {
		return hostRecord{Host: *a.cloud}, nil, nil
	}
	var h hostRecord
	var data, sec []byte
	e := a.db.QueryRow("SELECT public,secret FROM hosts WHERE id=?", id).Scan(&data, &sec)
	if e == sql.ErrNoRows {
		return h, nil, fail(404, "目标不存在或未配置")
	}
	if e != nil {
		return h, nil, e
	}
	if e = json.Unmarshal(data, &h); e != nil {
		return h, nil, e
	}
	if h.Workspace != nil {
		if !workspaceID.MatchString(id) || id != h.ID || a.manager == nil {
			return h, nil, fail(503, "工作空间未配置")
		}
		if h.Workspace.expired() {
			return h, nil, fail(410, "临时 CloudShell 已到期")
		}
		if h.Workspace.State != "running" || h.Fingerprint == "" {
			return h, nil, fail(409, "请先在网页启动 CloudShell")
		}
		e = h.workspaceIdentity(a.channels)
		return h, nil, e
	}
	plain, e := a.open("host:"+id, sec)
	if e != nil {
		return h, nil, e
	}
	e = json.Unmarshal(plain, &h.secret)
	return h, sec, e
}
func isSSHHostID(id string) bool {
	return id != "cloud" && !workspaceID.MatchString(id)
}

func (a *App) hosts(ctx context.Context, u Actor) ([]hostRecord, error) {
	list := []hostRecord{}
	if u.Inspect {
		// Inspection never needs connection details or even explicitly shared notes.
		rows, err := a.db.QueryContext(ctx, `SELECT id,name FROM hosts
			WHERE id IN (SELECT value FROM json_each(?)) ORDER BY name`, string(jsonBytes(u.Hosts)))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var h hostRecord
			if err := rows.Scan(&h.ID, &h.Name); err != nil {
				return nil, err
			}
			if isSSHHostID(h.ID) {
				list = append(list, h)
			}
		}
		return list, rows.Err()
	}
	if a.cloud != nil && u.allows("cloud") {
		list = append(list, hostRecord{Host: *a.cloud})
	}
	rows, e := a.db.QueryContext(ctx, inventoryQuery+" ORDER BY h.name")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		h, err := a.inventoryRecord(rows, u)
		if err != nil {
			return nil, err
		}
		if u.allows(h.ID) && (u.Admin || h.Workspace == nil || !h.Workspace.expired() && h.Workspace.State != "deleting") {
			list = append(list, h)
		}
	}
	return list, rows.Err()
}

var (
	errFingerprint    = fail(409, "主机指纹不匹配，已停止连接。请在服务器控制台核实")
	errSSHUnreachable = fail(502, "SSH 连接失败，请检查地址、端口和网络")
	errSSHLogin       = fail(502, "SSH 握手或身份验证失败，请核对账号和凭据")
)

// No user authentication is sent before a match. Enrollment stops in the
// host-key callback, before the client offers any credential.
func connectSSH(ctx context.Context, h Host, enroll bool) (*ssh.Client, string, error) {
	var pin string
	cfg := &ssh.ClientConfig{User: h.User, HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
		f := ssh.FingerprintSHA256(key)
		if enroll {
			pin = f
			return errFingerprint
		}
		if f != h.Fingerprint {
			return errFingerprint
		}
		return nil
	}}
	if !enroll {
		method, e := h.method()
		if e != nil {
			return nil, "", e
		}
		cfg.Auth = []ssh.AuthMethod{method}
	}
	dial := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 25 * time.Second}
	network, address := "tcp", h.addr()
	if h.socket != "" {
		network, address = "unix", h.socket
	}
	conn, e := dial.DialContext(ctx, network, address)
	if e != nil {
		return nil, "", errSSHUnreachable
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	c, ch, req, e := ssh.NewClientConn(conn, h.addr(), cfg)
	stop()
	if e != nil {
		conn.Close()
		if enroll && pin != "" {
			return nil, pin, nil
		}
		if errors.Is(e, errFingerprint) {
			return nil, "", errFingerprint
		}
		if enroll {
			return nil, "", fail(502, "无法读取 SSH 主机指纹")
		}
		return nil, "", errSSHLogin
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(c, ch, req), "", nil
}

// The server can start a command before the exec acknowledgment reaches
// us. Never expose the raw Start error: it can contain the full command.
func sshStartFailure(err error) (state, msg string) {
	var networkErr net.Error
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) || errors.As(err, &networkErr) {
		return "interrupted", "未收到 SSH 执行确认，命令可能已执行，请先核实远端状态"
	}
	return "failed", "SSH 服务未接受执行请求"
}

// SSH reports process signals separately from exit statuses. The client
// library derives a shell-style status for a signal. Keep an audit code
// only when the remote side actually supplied an exit status.
func sshExit(err error) (state, msg string, code *int) {
	if err == nil {
		return "success", "", new(0)
	}
	var exit *ssh.ExitError
	if errors.As(err, &exit) {
		if exit.Signal() != "" {
			return "interrupted", "远端进程被信号终止，未收到退出码", nil
		}
		n := exit.ExitStatus()
		return "failed", fmt.Sprintf("退出码 %d", n), &n
	}
	return "interrupted", "SSH 连接中断，未收到退出码，请核实远端执行状态", nil
}

func interruptedConnection(ctx context.Context) (state, msg string) {
	switch context.Cause(ctx) {
	case errBrowserDisconnected:
		return "interrupted", errBrowserDisconnected.Error()
	case context.DeadlineExceeded:
		return "timeout", "连接等待超时"
	default:
		return "canceled", "连接已取消"
	}
}

func (a *App) loginSSH(ctx context.Context, u Actor, h Host, parent int64) (*ssh.Client, error) {
	id, e := a.event(u, "ssh", h, "SSH 登录", "running", parent)
	if e != nil {
		return nil, e
	}
	client, _, e := connectSSH(ctx, h, false)
	if e != nil {
		state, msg := "failed", message(e)
		if ctx.Err() != nil {
			state, msg = interruptedConnection(ctx)
		}
		a.finish(id, state, msg, nil, nil)
		return nil, e
	}
	if err := a.finish(id, "success", "", nil, nil); err != nil {
		client.Close()
		return nil, fail(500, "无法保存 SSH 登录记录，已断开")
	}
	return client, nil
}
func (a *App) saveHost(w http.ResponseWriter, r *http.Request, u Actor) error {
	var in struct {
		hostRecord
		credential
		// Older clients omit this. An empty string identifies a pre-revision row.
		BaseRevision *string `json:"baseRevision"`
	}
	if e := decode(w, r, &in); e != nil {
		return e
	}
	h := in.Host
	// A connection edit never sets or republishes private inventory metadata.
	h.Memo = nil
	h.secret = in.credential
	h.Name = strings.TrimSpace(h.Name)
	h.Group = strings.TrimSpace(h.Group)
	h.Address = strings.TrimSpace(h.Address)
	// Store IPv6 literals without brackets. JoinHostPort adds them when dialing.
	if s := h.Address; strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") && strings.Contains(s, ":") {
		h.Address = s[1 : len(s)-1]
	}
	h.User = strings.TrimSpace(h.User)
	if !h.valid() || h.Workspace != nil || workspaceID.MatchString(h.ID) {
		return fail(400, "请检查名称、地址、端口和 SSH 用户名，CloudShell 为保留名称")
	}
	// Check before contacting the host. The UNIQUE constraint still handles concurrent saves.
	var duplicate bool
	if e := a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM hosts WHERE name=? AND id<>?)", h.Name, h.ID).Scan(&duplicate); e != nil {
		return e
	}
	if duplicate {
		return fail(409, "该名称已用于主机或工作空间")
	}
	if r.URL.Path == "/api/hosts/fingerprint" {
		_, pin, e := connectSSH(r.Context(), h, true)
		if e != nil {
			return e
		}
		return reply(w, map[string]string{"fingerprint": pin})
	}
	action := "添加主机"
	var previous []byte
	if h.ID != "" {
		old, version, e := a.hostSnapshot(h.ID)
		if e != nil {
			return e
		}
		if in.BaseRevision != nil && *in.BaseRevision != old.Revision {
			return fail(409, "这台主机已被修改，本次编辑未保存。请重新打开主机，核对后再编辑。")
		}
		if h.ID == "cloud" || h.Address != old.Address || h.Port != old.Port || h.Fingerprint != old.Fingerprint || h.User != old.User {
			return fail(400, "不能替换授权目标，请新增主机")
		}
		if h.secret.Secret == "" && h.Auth == old.Auth {
			h.secret = old.secret
		}
		previous = version
		action = "更新主机"
	} else {
		h.ID = randomID(12)
	}
	if !strings.HasPrefix(h.Fingerprint, "SHA256:") {
		return fail(400, "请先核验 SSH 指纹")
	}
	c, e := a.loginSSH(r.Context(), u, h, 0)
	if e != nil {
		return e
	}
	c.Close()
	// An independent public revision also changes on a credential-only save.
	record := hostRecord{Host: h, Revision: randomID(12)}
	data := a.seal("host:"+h.ID, jsonBytes(h.secret))
	// Authentication may take seconds. Do not hold a SQLite transaction
	// across the network request or overwrite a concurrent change.
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var result sql.Result
	if action == "添加主机" {
		result, e = tx.Exec("INSERT INTO hosts(id,name,public,secret) VALUES(?,?,?,?)", h.ID, h.Name, jsonBytes(record), data)
	} else {
		result, e = tx.Exec("UPDATE hosts SET name=?,public=?,secret=? WHERE id=? AND secret=?", h.Name, jsonBytes(record), data, h.ID, previous)
	}
	if e != nil {
		if strings.Contains(e.Error(), "UNIQUE") {
			return fail(409, "该名称已用于主机或工作空间")
		}
		return e
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fail(409, "主机已被修改或移除，请刷新后重试")
	}
	if _, e = insertEvent(tx, u, "host", h, action+" · "+h.Fingerprint, "success", 0); e != nil {
		return e
	}
	if record, e = a.inventoryRecord(tx.QueryRow(inventoryQuery+" WHERE h.id=?", h.ID), u); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	return reply(w, record)
}
func (a *App) removeHost(w http.ResponseWriter, r *http.Request, u Actor) error {
	if workspaceID.MatchString(r.PathValue("id")) {
		return fail(400, "请在工作空间管理中删除 CloudShell")
	}
	// The new Web confirmation explicitly includes withdrawing AI access.
	// Older clients delete only the credentials and retain task history access.
	var in struct {
		RevokeGrants bool    `json:"revokeGrants"`
		BaseRevision *string `json:"baseRevision"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decode(w, r, &in); err != nil {
			return err
		}
	}
	unlock := lockUntilReply(&a.tasksMu)
	defer unlock()
	snapshot, previous, e := a.hostSnapshot(r.PathValue("id"))
	if e != nil {
		return e
	}
	h := snapshot.Host
	if h.ID == "cloud" {
		return fail(400, "内置 CloudShell 不能删除")
	}
	if in.BaseRevision != nil && *in.BaseRevision != snapshot.Revision {
		return fail(409, "这台主机已被修改，未执行删除。请重新打开主机并核对。")
	}
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var active int
	if e = tx.QueryRow("SELECT count(*) FROM events WHERE target=? AND state IN ('running','pending','queued','canceling')", h.ID).Scan(&active); e != nil {
		return e
	}
	if active > 0 {
		return fail(409, "请先关闭终端并结束此主机的待处理任务")
	}
	// A save may have committed between reading the host and opening the transaction.
	if _, e = tx.Exec("DELETE FROM host_preferences WHERE host_id=?", h.ID); e != nil {
		return e
	}
	result, e := tx.Exec("DELETE FROM hosts WHERE id=? AND secret=?", h.ID, previous)
	if e != nil {
		return e
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fail(409, "主机已被修改或移除，请刷新后重试")
	}
	detail := "删除主机"
	if in.RevokeGrants {
		if e = removeTargetGrants(tx, h.ID); e != nil {
			return e
		}
		detail += "并移除该主机的 AI 授权"
	}
	if _, e = insertEvent(tx, u, "host", h, detail, "success", 0); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	unlock()
	return reply(w, map[string]bool{"ok": true})
}
