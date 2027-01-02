package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

type session struct {
	terminals sync.Map // Open SSH terminal event ID -> connectedTerminal
	expires   time.Time
	ctx       context.Context
	stop      context.CancelFunc
}

func passwordKey(pass string, salt []byte) []byte {
	return argon2.IDKey([]byte(pass), salt, 3, 64*1024, 2, 32)
}
func validPassword(stored []byte, pass string) bool {
	return len(stored) == 48 && subtle.ConstantTimeCompare(passwordKey(pass, stored[:16]), stored[16:]) == 1
}
func newPassword(pass string) []byte {
	salt := []byte(randomID(12))
	return append(salt, passwordKey(pass, salt)...)
}
func (a *App) password(ctx context.Context) ([]byte, error) {
	var b []byte
	err := a.db.QueryRowContext(ctx, "SELECT v FROM settings WHERE k='password'").Scan(&b)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return b, err
}

func authEvent(tx *sql.Tx, u Actor, kind, detail string) error {
	_, err := insertEvent(tx, u, kind, Host{}, detail, "success", 0)
	return err
}

// Commit the password and audit together before changing any browser sessions.
func (a *App) saveWebPassword(u Actor, pass string, setup bool) error {
	query, detail := "UPDATE settings SET v=? WHERE k='password'", "修改密码，已注销所有浏览器"
	if setup {
		query, detail = "INSERT INTO settings(k,v) VALUES('password',?)", "初始化管理员"
	}
	hash := newPassword(pass)
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(query, hash); err != nil {
		return err
	}
	if err = authEvent(tx, u, "login", detail); err != nil {
		return err
	}
	if setup {
		if err = authEvent(tx, u, "login", "登录工作台"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (a *App) cookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: "aissh_session", Path: "/", Value: value, MaxAge: age, SameSite: http.SameSiteStrictMode, HttpOnly: true, Secure: strings.HasPrefix(a.origin, "https://")})
}
func remote(r *http.Request) string {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	// Only a proxy explicitly enabled by its operator may supply this address.
	if os.Getenv("AISSH_TRUST_PROXY") == "1" {
		if v := net.ParseIP(r.Header.Get("X-Real-IP")); v != nil {
			return v.String()
		}
	}
	return h
}
func (a *App) identity(r *http.Request) Actor {
	name := a.adminName
	if name == "" {
		name = "管理员"
	}
	return Actor{ID: "admin", Name: name, Source: "Web", IP: remote(r)}
}
func (a *App) pruneLocked() {
	t := time.Now()
	for k, v := range a.sessions {
		if t.After(v.expires) {
			v.stop()
			delete(a.sessions, k)
		}
	}
	for ip, f := range a.failures {
		for len(f) > 0 && t.Sub(f[0]) >= time.Minute {
			f = f[1:]
		}
		if len(f) == 0 {
			delete(a.failures, ip)
		} else {
			a.failures[ip] = f
		}
	}
}
func (a *App) signIn(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Setup    string `json:"setup"`
	}
	if e := decode(w, r, &in); e != nil {
		return e
	}
	u := a.identity(r)
	unlock := lockUntilReply(&a.authMu)
	defer unlock()
	a.pruneLocked()
	if len(a.failures[u.IP]) >= 6 || len(a.failures["*"]) >= 30 {
		return fail(429, "尝试次数过多，请一分钟后重试")
	}
	reject := func() error {
		for _, key := range []string{"*", u.IP} {
			a.failures[key] = append(a.failures[key], time.Now())
		}
		if e := a.record(u, "login", Host{}, "登录失败", "failed", 0); e != nil {
			return e
		}
		return fail(401, "账号、密码或初始化码错误")
	}
	if len(in.Password) > 256 {
		return reject()
	}
	pw, err := a.password(r.Context())
	if err != nil {
		return err
	}
	if pw == nil {
		path := filepath.Join(a.dir, "setup-code")
		code, e := readSetupCode(path)
		if e != nil || subtle.ConstantTimeCompare([]byte(code), []byte(in.Setup)) != 1 {
			return reject()
		}
		if !validNewPassword(in.Password) {
			return fail(400, "请设置至少 12 位密码")
		}
		if e = a.saveWebPassword(u, in.Password, true); e != nil {
			return e
		}
		// The code is already inactive. initAdmin retries cleanup on startup.
		if e = os.Remove(path); e != nil && !os.IsNotExist(e) {
			log.Printf("无法清理已失效的初始化码: %v", e)
		}
	} else {
		// Do the password check even for a wrong username. A password-only
		// request must never authenticate a Docker-configured account.
		passwordOK := validPassword(pw, in.Password)
		usernameOK := in.Username == a.adminName || a.adminName == "" && in.Username == "admin"
		if !passwordOK || !usernameOK {
			return reject()
		}
		if err = a.record(u, "login", Host{}, "登录工作台", "success", 0); err != nil {
			return err
		}
	}
	delete(a.failures, u.IP)
	if len(a.sessions) >= 32 {
		for key, s := range a.sessions {
			s.stop()
			delete(a.sessions, key)
			break
		}
	}
	key := randomID(32)
	ctx, stop := context.WithTimeout(context.Background(), 12*time.Hour)
	a.sessions[digest(key)] = &session{expires: time.Now().Add(12 * time.Hour), ctx: ctx, stop: stop}
	a.cookie(w, key, 43200)
	unlock()
	return reply(w, object{"ok": true, "username": a.adminName})
}
func (a *App) signOut(w http.ResponseWriter, r *http.Request, u Actor) error {
	unlock := lockUntilReply(&a.authMu)
	defer unlock()
	if c, e := r.Cookie("aissh_session"); e == nil {
		delete(a.sessions, digest(c.Value))
	}
	u.Session.stop()
	a.cookie(w, "", -1)
	if err := a.record(u, "login", Host{}, "退出工作台", "success", 0); err != nil {
		return err
	}
	unlock()
	return reply(w, map[string]bool{"ok": true})
}
func (a *App) changePassword(w http.ResponseWriter, r *http.Request, u Actor) error {
	var in struct {
		Current  string `json:"current"`
		Password string `json:"password"`
	}
	if e := decode(w, r, &in); e != nil {
		return e
	}
	unlock := lockUntilReply(&a.authMu)
	defer unlock()
	a.pruneLocked()
	if len(a.failures[u.IP]) >= 6 {
		return fail(429, "请一分钟后重试")
	}
	pw, e := a.password(r.Context())
	if e != nil {
		return e
	}
	if !validPassword(pw, in.Current) {
		a.failures[u.IP] = append(a.failures[u.IP], time.Now())
		return fail(403, "当前密码错误")
	}
	if !validNewPassword(in.Password) {
		return fail(400, "新密码至少 12 位，最多 256 字节")
	}
	if e = a.saveWebPassword(u, in.Password, false); e != nil {
		return e
	}
	for key, s := range a.sessions {
		s.stop()
		delete(a.sessions, key)
	}
	a.cookie(w, "", -1)
	unlock()
	return reply(w, map[string]bool{"ok": true})
}

// Diagnostics share the token check but do not mark a token as used.
func (a *App) bearerActor(r *http.Request) (Actor, error) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ais_") {
		return Actor{}, fail(401, "访问令牌格式错误")
	}
	return a.tokenActor(r.Context(), "hash", digest(strings.TrimPrefix(header, "Bearer ")))
}

func (a *App) authenticate(r *http.Request) (Actor, error) {
	if r.Header.Get("Authorization") != "" {
		u, err := a.bearerActor(r)
		if err != nil {
			return Actor{}, err
		}
		u.IP = remote(r)
		u.Source = "API"
		if r.Context().Value(mcpRequestKey{}) == true {
			u.Source = "MCP"
		} else if r.Header.Get("X-AiSSH-Client") == "CLI" {
			u.Source = "CLI"
		}
		if _, err = a.db.ExecContext(r.Context(), "UPDATE tokens SET used=? WHERE id=? AND used<?", now(), u.ID, now()-30000); err != nil {
			return Actor{}, err
		}
		return u, nil
	}
	c, e := r.Cookie("aissh_session")
	if e == nil {
		a.authMu.Lock()
		defer a.authMu.Unlock()
		a.pruneLocked()
		if s := a.sessions[digest(c.Value)]; s != nil {
			u := a.identity(r)
			u.Admin = true
			u.Session = s
			return u, nil
		}
	}
	return Actor{}, fail(401, "请重新登录")
}

// col is selected by the server only. Token names are display labels, never identities.
func (a *App) tokenActor(ctx context.Context, col, s string) (Actor, error) {
	var u Actor
	var hosts string
	err := a.db.QueryRowContext(ctx, "SELECT id,name,hosts,auto,inspect,expires FROM tokens WHERE "+col+"=? AND expires>? AND revoked=0", s, now()).Scan(&u.ID, &u.Name, &hosts, &u.Auto, &u.Inspect, &u.Expires)
	if errors.Is(err, sql.ErrNoRows) {
		return u, fail(401, "令牌无效、已过期或已撤销")
	}
	if err != nil {
		return u, err
	}
	err = json.Unmarshal([]byte(hosts), &u.Hosts)
	return u, err
}

type tokenInfo struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Hosts   []string `json:"hosts"`
	Auto    bool     `json:"auto"`
	Inspect bool     `json:"inspect"`
	Created int64    `json:"created"`
	Expires int64    `json:"expires"`
	Used    int64    `json:"used"`
	Revoked int64    `json:"revoked"`
}

// Keep unrelated targets on a multi-host token. The host and its grants
// must be removed together, even if the audit insert later fails.
func removeTargetGrants(tx *sql.Tx, id string) error {
	_, err := tx.Exec(`UPDATE tokens SET
		revoked=CASE WHEN json_array_length(hosts)=1 THEN ? ELSE revoked END,
		hosts=(SELECT json_group_array(value) FROM json_each(tokens.hosts) WHERE value<>?)
		WHERE revoked=0 AND EXISTS(SELECT 1 FROM json_each(tokens.hosts) WHERE value=?)`, now(), id, id)
	return err
}

func (a *App) tokens(w http.ResponseWriter, r *http.Request, u Actor) error {
	switch r.Method {
	case "POST":
		var in struct {
			RequestID string   `json:"request_id"`
			Name      string   `json:"name"`
			Hosts     []string `json:"hosts"`
			Auto      bool     `json:"auto"`
			Inspect   bool     `json:"inspect"`
			Days      int      `json:"days"`
		}
		if e := decode(w, r, &in); e != nil {
			return e
		}
		if len(in.RequestID) > 100 || strings.TrimSpace(in.RequestID) != in.RequestID {
			return fail(400, "请求标识最长 100 字节，首尾不能有空白")
		}
		in.Name = strings.TrimSpace(in.Name)
		if len(in.Hosts) > 200 {
			return fail(400, "每个令牌最多可授权 200 个目标，请减少所选数量")
		}
		if !validName(in.Name) || len(in.Hosts) == 0 || in.Days < 1 || in.Days > 365 {
			return fail(400, "请填写名称、有效期并选择目标")
		}
		if in.Inspect && in.Auto {
			return fail(400, "只读巡检与自动执行不能同时启用")
		}
		slices.Sort(in.Hosts)
		in.Hosts = slices.Compact(in.Hosts)
		unlock := lockUntilReply(&a.tasksMu)
		defer unlock()
		var requestHash, contentHash string
		if in.RequestID != "" {
			// Target removal can shrink a grant. Match the original request
			// before checking whether its targets are still available.
			requestHash = digest(in.RequestID)
			// Preserve the hashes of pre-inspection requests across upgrades.
			content := []any{in.Name, in.Hosts, in.Auto, in.Days}
			if in.Inspect {
				content = append(content, "inspect")
			}
			contentHash = digest(string(jsonBytes(content)))
			var original, id string
			var expires, revoked int64
			err := a.db.QueryRowContext(r.Context(), `SELECT r.content_hash,t.id,t.expires,t.revoked
				FROM token_requests r JOIN tokens t ON t.id=r.token_id WHERE r.request_hash=?`,
				requestHash).Scan(&original, &id, &expires, &revoked)
			if err == nil {
				if original != contentHash {
					return fail(409, "该请求标识已用于不同的令牌申请")
				}
				unlock()
				return reply(w, map[string]any{"id": id, "expires": expires, "replayed": true, "revoked": revoked})
			}
			if err != sql.ErrNoRows {
				return err
			}
		}
		for _, id := range in.Hosts {
			if in.Inspect && !isSSHHostID(id) {
				return fail(400, "只读巡检仅支持 SSH 主机")
			}
			if _, err := a.host(id); err != nil {
				return err
			}
		}
		raw := "ais_" + randomID(32)
		id := randomID(12)
		expires := time.Now().Add(time.Duration(in.Days) * 24 * time.Hour).UnixMilli()
		tx, e := a.db.Begin()
		if e != nil {
			return e
		}
		defer tx.Rollback()
		if _, e = tx.Exec("INSERT INTO tokens(id,name,hash,hosts,auto,inspect,created,expires) VALUES(?,?,?,?,?,?,?,?)", id, in.Name, digest(raw), string(jsonBytes(in.Hosts)), in.Auto, in.Inspect, now(), expires); e != nil {
			return e
		}
		if requestHash != "" {
			if _, e = tx.Exec("INSERT INTO token_requests(request_hash,content_hash,token_id) VALUES(?,?,?)", requestHash, contentHash, id); e != nil {
				return e
			}
		}
		mode := "逐条审批"
		if in.Auto {
			mode = "自动执行"
		} else if in.Inspect {
			mode = "只读巡检"
		}
		if e = authEvent(tx, u, "access", "创建令牌 "+in.Name+" ["+id+"] · "+mode+" · "+strings.Join(in.Hosts, ", ")); e != nil {
			return e
		}
		if e = tx.Commit(); e != nil {
			return e
		}
		unlock()
		return reply(w, map[string]any{"id": id, "token": raw, "expires": expires})
	case "DELETE":
		id := r.PathValue("id")
		unlock := lockUntilReply(&a.tasksMu)
		defer unlock()
		tx, e := a.db.Begin()
		if e != nil {
			return e
		}
		defer tx.Rollback()
		ts := now()
		var name string
		if e = tx.QueryRow("UPDATE tokens SET revoked=? WHERE id=? AND revoked=0 RETURNING name", ts, id).Scan(&name); e == sql.ErrNoRows {
			return fail(404, "找不到有效令牌")
		} else if e != nil {
			return e
		}
		stop, e := a.collectTaskStops(tx.Query(`UPDATE events SET state='rejected',secret=NULL,updated=?,msg='令牌已撤销'
			WHERE owner=? AND kind='task' AND state IN ('pending','queued') RETURNING id`, ts, id))
		if e != nil {
			return e
		}
		if e = authEvent(tx, u, "access", "撤销令牌 "+name+" ["+id+"]"); e != nil {
			return e
		}
		if e = tx.Commit(); e != nil {
			return e
		}
		stop()
		unlock()
		return reply(w, map[string]bool{"ok": true})
	default:
		list := []tokenInfo{}
		rows, e := a.db.QueryContext(r.Context(), "SELECT id,name,hosts,auto,inspect,created,expires,used,revoked FROM tokens ORDER BY created DESC")
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var v tokenInfo
			var h string
			if e = rows.Scan(&v.ID, &v.Name, &h, &v.Auto, &v.Inspect, &v.Created, &v.Expires, &v.Used, &v.Revoked); e != nil {
				return e
			}
			if e = json.Unmarshal([]byte(h), &v.Hosts); e != nil {
				return e
			}
			list = append(list, v)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		return reply(w, list)
	}
}
