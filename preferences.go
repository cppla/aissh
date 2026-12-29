package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Preferences are independent of SSH enrollment. Neither a note edit nor a
// pin needs the login secret, a reachable host, or a new SSH session.
const inventoryQuery = `SELECT h.public,coalesce(p.pinned,0),coalesce(p.revision,''),p.note
 FROM hosts h LEFT JOIN host_preferences p ON p.host_id=h.id`

type hostMemo struct {
	Note string   `json:"note,omitempty"`
	Tags []string `json:"tags,omitempty"`
}

type hostNote struct {
	hostMemo
	ShareNote bool `json:"shareNote"`
}

func (a *App) inventoryRecord(row interface{ Scan(...any) error }, u Actor) (hostRecord, error) {
	var h hostRecord
	var data, sealed []byte
	var pinned bool
	var revision string
	if err := row.Scan(&data, &pinned, &revision, &sealed); err != nil {
		return h, err
	}
	if err := json.Unmarshal(data, &h); err != nil {
		return h, err
	}
	// Only the separately stored, explicitly shared note may reach a token.
	h.Memo = nil
	h.Pinned, h.ShareNote, h.NoteRevision = false, false, ""
	if u.Admin {
		h.Pinned, h.NoteRevision = pinned, revision
	} else {
		h.Revision = ""
	}
	if len(sealed) == 0 || !u.allows(h.ID) {
		return h, nil
	}
	plain, err := a.open("note:"+h.ID, sealed)
	if err != nil {
		return h, err
	}
	var memo hostNote
	if err = json.Unmarshal(plain, &memo); err != nil {
		return h, err
	}
	if u.Admin || memo.ShareNote {
		h.Memo = &memo.hostMemo
		h.ShareNote = u.Admin && memo.ShareNote
	}
	return h, nil
}

func (m *hostNote) normalize() error {
	m.Note = strings.TrimSpace(m.Note)
	if utf8.RuneCountInString(m.Note) > 2000 || strings.IndexFunc(m.Note, func(c rune) bool {
		return unicode.IsControl(c) && c != '\n' && c != '\r' && c != '\t'
	}) >= 0 {
		return fail(400, "备注最多 2000 个字符，不能包含特殊控制字符")
	}
	var tags []string
	for _, raw := range m.Tags {
		tag := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "#"))
		if !validName(tag) || utf8.RuneCountInString(tag) > 24 || strings.ContainsAny(tag, "#,，") {
			return fail(400, "标签须为 1 到 24 个字符，不能包含 # 或逗号")
		}
		if !slices.ContainsFunc(tags, func(t string) bool { return strings.EqualFold(t, tag) }) {
			tags = append(tags, tag)
		}
		if len(tags) > 12 {
			return fail(400, "每台主机最多添加 12 个标签")
		}
	}
	m.Tags = tags
	if len(tags) == 0 && m.Note == "" {
		m.ShareNote = false
	}
	if text := strings.Join(tags, "\n") + "\n" + m.Note; m.ShareNote && redact(text) != text {
		return fail(400, "内容可能含有敏感信息，请移除后再向 AI 开放")
	}
	return nil
}

// A pin and an open note editor must not overwrite each other. Only note
// writes compare and advance the note revision, including after clearing it.
func (a *App) updatePreferences(w http.ResponseWriter, r *http.Request, u Actor, change func(*sql.Tx, hostRecord) error) error {
	id := r.PathValue("id")
	if id == "cloud" || workspaceID.MatchString(id) {
		return fail(400, "仅 SSH 主机支持此操作")
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	read := func() (hostRecord, error) {
		return a.inventoryRecord(tx.QueryRow(inventoryQuery+" WHERE h.id=?", id), u)
	}
	h, err := read()
	if err == sql.ErrNoRows {
		return fail(404, "这台主机已被移除")
	}
	if err != nil {
		return err
	}
	if h.ID != id || h.Workspace != nil {
		return fail(400, "仅 SSH 主机支持此操作")
	}
	if err = change(tx, h); err != nil {
		return err
	}
	saved, err := read()
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return reply(w, saved)
}

func (a *App) saveHostNote(w http.ResponseWriter, r *http.Request, u Actor) error {
	var in struct {
		hostNote
		BaseRevision *string `json:"baseRevision"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if in.BaseRevision == nil {
		return fail(400, "缺少备注版本，请重新打开主机备注")
	}
	if err := in.normalize(); err != nil {
		return err
	}
	return a.updatePreferences(w, r, u, func(tx *sql.Tx, h hostRecord) error {
		var old hostMemo
		if h.Memo != nil {
			old = *h.Memo
		}
		if in.Note == old.Note && slices.Equal(in.Tags, old.Tags) && in.ShareNote == h.ShareNote {
			return nil // Also handles a retry after a lost response.
		}
		if *in.BaseRevision != h.NoteRevision {
			return fail(409, "备注已在其他窗口修改。请保留草稿，重新打开后核对。")
		}
		var sealed []byte
		if in.Note != "" || len(in.Tags) > 0 {
			sealed = a.seal("note:"+h.ID, jsonBytes(in.hostNote))
		}
		_, err := tx.Exec(`INSERT INTO host_preferences(host_id,note,revision) VALUES(?,?,?)
			ON CONFLICT(host_id) DO UPDATE SET note=excluded.note,revision=excluded.revision`,
			h.ID, sealed, randomID(12))
		if err != nil {
			return err
		}
		detail := "更新主机备注"
		if in.ShareNote {
			detail += " · 已对授权 AI 开放"
		} else if h.ShareNote {
			detail += " · 已关闭 AI 读取"
		}
		_, err = insertEvent(tx, u, "host", h.Host, detail, "success", 0)
		return err
	})
}

func (a *App) pinHost(w http.ResponseWriter, r *http.Request, u Actor) error {
	var in struct {
		Pinned *bool `json:"pinned"`
	}
	if err := decode(w, r, &in); err != nil {
		return err
	}
	if in.Pinned == nil {
		return fail(400, "请选择是否置顶")
	}
	return a.updatePreferences(w, r, u, func(tx *sql.Tx, h hostRecord) error {
		_, err := tx.Exec(`INSERT INTO host_preferences(host_id,pinned) VALUES(?,?)
			ON CONFLICT(host_id) DO UPDATE SET pinned=excluded.pinned`, h.ID, *in.Pinned)
		return err
	})
}

// A favorite is just a reference to the audited command. Never read a
// pending review, output, or an unmasked original for this operation.
func (a *App) favoriteCommand(w http.ResponseWriter, r *http.Request, _ Actor) error {
	id, err := eventID(r)
	if err != nil {
		return err
	}
	var in struct {
		Favorite *bool `json:"favorite"`
	}
	if err = decode(w, r, &in); err != nil {
		return err
	}
	if in.Favorite == nil {
		return fail(400, "请选择是否收藏")
	}
	if *in.Favorite {
		// Keep the state check and insert on the same writer transaction.
		tx, err := a.db.BeginTx(r.Context(), nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var command string
		err = tx.QueryRowContext(r.Context(), `SELECT detail FROM events
			WHERE id=? AND kind IN ('command','task') AND `+favoriteState, id).Scan(&command)
		if err == sql.ErrNoRows {
			return fail(404, "找不到可收藏的命令")
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(command) == "" || strings.Contains(command, "••••••") || redact(command) != command {
			return fail(400, "命令不完整或含敏感信息，无法收藏")
		}
		if _, err = tx.ExecContext(r.Context(), "INSERT OR IGNORE INTO command_favorites(event_id) VALUES(?)", id); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	} else if _, err := a.db.ExecContext(r.Context(), "DELETE FROM command_favorites WHERE event_id=?", id); err != nil {
		return err
	}
	return reply(w, object{"id": id, "favorite": *in.Favorite})
}
