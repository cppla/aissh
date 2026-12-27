package main

import (
	"database/sql"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Only the standalone launcher reads Docker's USER and PASSWORD. The web
// worker receives the salted verifier over a private pipe, never the password.
type initialAdmin struct {
	Username string
	Hash     []byte
}

var adminUsername = regexp.MustCompile(`^[\p{L}\p{N}_][\p{L}\p{N}_.@-]{0,63}$`)

func validNewPassword(s string) bool {
	// HTML password fields strip line breaks, so a password containing
	// one cannot be entered later from the Web login form.
	return len(s) <= 256 && utf8.ValidString(s) && utf8.RuneCountInString(s) >= 12 &&
		strings.TrimSpace(s) != "" && !strings.ContainsAny(s, "\r\n")
}

func dockerAdmin() *initialAdmin {
	user, hasUser := os.LookupEnv("USER")
	password, hasPassword := os.LookupEnv("PASSWORD")
	if !hasUser && !hasPassword {
		return nil
	}
	// Preserve the distinction between absent and invalid credentials.
	// Only an uninitialized installation needs to validate the preset.
	preset := &initialAdmin{}
	if adminUsername.MatchString(user) {
		preset.Username = user
	}
	if validNewPassword(password) {
		preset.Hash = newPassword(password)
	}
	return preset
}

// An existing administrator is authoritative, including when their password
// was changed in the UI or a previous deployment used only a setup code.
func (a *App) initAdmin(preset *initialAdmin) error {
	path := filepath.Join(a.dir, "setup-code")
	pw, err := a.password()
	if err != nil {
		return err
	}
	err = a.db.QueryRow("SELECT v FROM settings WHERE k='admin_username'").Scan(&a.adminName)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil && (!adminUsername.MatchString(a.adminName) || pw == nil) {
		return errors.New("管理员数据不完整，请恢复备份")
	}
	switch {
	case pw != nil:
		if len(pw) != 48 {
			return errors.New("管理员密码数据无效，请恢复备份")
		}
		if preset != nil {
			log.Print("已有管理员，已忽略 USER 和 PASSWORD，沿用已保存的登录信息")
		}
	case preset == nil:
		if err = secureFile(path, []byte(randomID(24)+"\n")); err != nil && !os.IsExist(err) {
			return err
		}
		log.Print("首次使用，请在本机执行 aissh setup-code 获取一次性初始化码")
		return nil
	default:
		if !adminUsername.MatchString(preset.Username) {
			return errors.New("首次部署请同时设置 USER 和 PASSWORD，USER 为 1 至 64 位字母、数字、下划线，可包含 . @ -")
		}
		if len(preset.Hash) != 48 {
			return errors.New("首次部署请同时设置 USER 和 PASSWORD，密码至少 12 个字符、最多 256 字节，不能全为空白或包含换行符")
		}
		if err = a.saveInitialAdmin(preset); err != nil {
			return err
		}
		a.adminName = preset.Username
		log.Print("已使用 Docker 配置初始化 Web 管理员")
	}
	// Also remove a leftover setup code if an earlier process was interrupted
	// between committing the account and unlinking the obsolete file.
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (a *App) saveInitialAdmin(preset *initialAdmin) error {
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("INSERT INTO settings(k,v) VALUES('admin_username',?),('password',?)", preset.Username, preset.Hash); err != nil {
		return err
	}
	ts := now()
	if _, err = tx.Exec(`INSERT INTO events(at,updated,kind,actor,owner,source,ip,target,label,detail,state)
		VALUES(?,?,'login',?,'admin','Docker','','','','初始化管理员','success')`, ts, ts, preset.Username); err != nil {
		return err
	}
	return tx.Commit()
}
