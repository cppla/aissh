package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
)

// The supervisor has a fixed account pool. Only validated IDs select paths.
// The Web worker cannot select a UID, a binary, a mount or a shell command.
type standaloneManager struct {
	mu     sync.Mutex
	spaces map[string]*localSpace
}

type localSpace struct {
	ID       string    `json:"id"`
	Slot     int       `json:"slot"`
	Spec     resources `json:"spec"`
	Active   bool      `json:"active"`
	Deleting bool      `json:"deleting,omitempty"`
	runtime  *shellRuntime
}

func (s *localSpace) uid() int        { return 20000 + s.Slot }
func (s *localSpace) user() string    { return "ws" + strconv.Itoa(s.Slot) }
func (s *localSpace) home() string    { return filepath.Join(homesDir, s.ID) }
func (s *localSpace) private() string { return filepath.Join(privateDir, s.ID) }
func (s *localSpace) channel() string { return filepath.Join(standaloneChannels, s.ID) }
func (s *localSpace) temp() string    { return filepath.Join(runDir, "tmp", s.ID) }

func (s *localSpace) valid(id string) bool {
	if s.ID != id || !s.Spec.valid() || s.Spec.CPU != float64(int(s.Spec.CPU)) {
		return false
	}
	if id == "cloud" {
		return s.Slot == 0 && s.Active && !s.Deleting && s.Spec.Expires == 0
	}
	return workspaceID.MatchString(id) && s.Slot >= 1 && s.Slot <= maxWorkspaces
}

func syncSpaceDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (s *localSpace) saveState(dir string, active, deleting bool) error {
	next := *s
	next.Active, next.Deleting = active, deleting
	path := filepath.Join(dir, "state.json")
	temp := path + "." + randomID(8)
	if err := secureFile(temp, jsonBytes(next)); err != nil {
		if !os.IsExist(err) {
			_ = os.Remove(temp)
		}
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		return err
	}
	// A failed write or rename leaves the previous state in effect.
	s.Active, s.Deleting = active, deleting
	return syncSpaceDir(dir)
}

func generateIdentity(path string) error {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	block, err := ssh.MarshalPrivateKey(key, "aissh")
	if err != nil {
		return err
	}
	return secureFile(path, pem.EncodeToMemory(block))
}

// An existing home without matching metadata must never be adopted, erased
// or handed to another UID. Persist the identity, not the runtime socket.
func (m *standaloneManager) create(s *localSpace) error {
	if err := os.Mkdir(s.private(), 0700); err != nil {
		if os.IsExist(err) {
			return fail(409, "CloudShell 身份目录已存在，请核对备份")
		}
		return err
	}
	homeCreated := false
	defer func() {
		if m.spaces[s.ID] != s {
			if homeCreated {
				_ = os.RemoveAll(s.home())
			}
			_ = os.RemoveAll(s.private())
		}
	}()
	if err := os.Mkdir(s.home(), 0700); err != nil {
		if os.IsExist(err) {
			return fail(409, "CloudShell 工作目录已存在，请核对备份")
		}
		return err
	}
	homeCreated = true
	rc, err := os.ReadFile("/home/shell/.bashrc")
	if err != nil {
		return err
	}
	if err = secureFile(s.home()+"/.bashrc", rc); err != nil {
		return err
	}
	if err = os.Chown(s.home()+"/.bashrc", s.uid(), s.uid()); err != nil {
		return err
	}
	if err = os.Chown(s.home(), s.uid(), s.uid()); err != nil {
		return err
	}
	for _, name := range []string{"host", "id"} {
		if err = generateIdentity(s.private() + "/" + name); err != nil {
			return err
		}
	}
	if err = s.saveState(s.private(), s.Active, false); err != nil {
		return err
	}
	m.spaces[s.ID] = s
	return nil
}

const retiredSpacePrefix = ".retired-"

// Move the complete identity out of the live namespace before unlinking any
// files. A crash during RemoveAll must not leave a live ID without state.json.
func removeSpaceIdentity(dir string) error {
	parent := filepath.Dir(dir)
	retired := filepath.Join(parent, retiredSpacePrefix+filepath.Base(dir))
	if err := os.Rename(dir, retired); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := syncSpaceDir(parent); err != nil {
		return err
	}
	return os.RemoveAll(retired)
}

func (m *standaloneManager) loadSpaces(dir, homes string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	used := map[int]bool{}
	var retired []string
	for _, entry := range entries {
		id := entry.Name()
		if retiredID, ok := strings.CutPrefix(id, retiredSpacePrefix); ok && workspaceID.MatchString(retiredID) && entry.IsDir() {
			retired = append(retired, filepath.Join(dir, id))
			continue
		}
		if id != "cloud" && !workspaceID.MatchString(id) {
			continue
		}
		if !entry.IsDir() {
			return fmt.Errorf("CloudShell 身份目录无效: %s", id)
		}
		state, err := os.ReadFile(filepath.Join(dir, id, "state.json"))
		if err != nil {
			return err
		}
		var s localSpace
		if json.Unmarshal(state, &s) != nil || !s.valid(id) || used[s.Slot] {
			return fmt.Errorf("CloudShell 配置无效或用户冲突: %s", id)
		}
		used[s.Slot] = true
		m.spaces[id] = &s
	}
	// A partial backup can lose an entire identity directory. Without its
	// state we cannot tell which account the remaining home still occupies.
	entries, err = os.ReadDir(homes)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		id := entry.Name()
		if (id == "cloud" || workspaceID.MatchString(id)) && m.spaces[id] == nil {
			return fmt.Errorf("工作目录缺少对应身份，请恢复 /config/private/%s", id)
		}
	}
	for _, path := range retired {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

func (m *standaloneManager) restore() error {
	if err := m.loadSpaces(privateDir, homesDir); err != nil {
		return err
	}
	if m.spaces["cloud"] == nil {
		if len(m.spaces) != 0 {
			return errors.New("缺少默认 CloudShell 身份，请恢复完整的 /config")
		}
		if err := m.create(&localSpace{ID: "cloud", Active: true, Spec: resources{CPU: 1, Memory: 768, Network: true}}); err != nil {
			return err
		}
	}
	for id, s := range m.spaces {
		if s.Deleting || s.Spec.expired() {
			if err := m.destroy(s); err != nil {
				return err
			}
			continue
		}
		info, err := os.Lstat(s.home())
		if err != nil || !info.IsDir() {
			return fmt.Errorf("工作目录缺失，请恢复 /config/workspaces/%s", id)
		}
		if err = ownDir(s.home(), s.uid(), s.uid(), 0700); err != nil {
			return err
		}
		if s.Active {
			if err = s.start(); err != nil {
				return fmt.Errorf("启动 %s: %w", id, err)
			}
		}
	}
	return nil
}

func (m *standaloneManager) destroy(s *localSpace) error {
	if s == nil {
		return nil
	}
	if s.ID == "cloud" || !workspaceID.MatchString(s.ID) {
		return errors.New("不能删除默认空间")
	}
	if !s.Deleting {
		if err := s.saveState(s.private(), false, true); err != nil {
			return err
		}
	}
	if err := s.stop(); err != nil {
		return err
	}
	if err := os.RemoveAll(s.home()); err != nil {
		return err
	}
	if err := syncSpaceDir(homesDir); err != nil {
		return err
	}
	if err := removeSpaceIdentity(s.private()); err != nil {
		return err
	}
	delete(m.spaces, s.ID)
	return nil
}

func (m *standaloneManager) sweep() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, s := range m.spaces {
		if s.Deleting || s.Spec.expired() {
			if err := m.destroy(s); err != nil {
				log.Printf("清理 %s: %v", id, err)
			}
		}
	}
}

func (m *standaloneManager) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.spaces {
		if s.runtime != nil {
			s.runtime.close()
		}
	}
}

func (m *standaloneManager) nextSlot() int {
	var used [maxWorkspaces + 1]bool
	for _, s := range m.spaces {
		used[s.Slot] = true
	}
	for i := 1; i <= maxWorkspaces; i++ {
		if !used[i] {
			return i
		}
	}
	return 0
}

func (m *standaloneManager) operate(ctx context.Context, r managerRequest) (runtimeStates, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := m.spaces[r.ID]
	switch r.Action {
	case "list":
	case "delete":
		if err := m.destroy(s); err != nil {
			return nil, err
		}
	default:
		if r.Action == "create" {
			if s != nil {
				return nil, fail(409, "工作空间 ID 已存在")
			}
			slot := m.nextSlot()
			if slot == 0 {
				return nil, fail(409, "工作空间数量已达上限")
			}
			s = &localSpace{ID: r.ID, Slot: slot, Spec: *r.Spec, Active: true}
			if !s.valid(r.ID) {
				return nil, fail(400, "无效的单容器工作空间配置")
			}
			if err := m.create(s); err != nil {
				return nil, err
			}
		}
		if s == nil {
			return nil, fail(409, "缺少工作空间配置，请核对备份")
		}
		if s.Spec.expired() || s.Deleting {
			return nil, fail(410, "工作空间已到期或正在删除")
		}
		if r.Action != "create" {
			if err := s.saveState(s.private(), r.Action != "stop", false); err != nil {
				return nil, err
			}
		}
		if r.Action == "stop" || r.Action == "restart" || r.Action == "rebuild" {
			if err := s.stop(); err != nil {
				return nil, err
			}
		}
		if s.Active && s.runtime == nil {
			if err := s.start(); err != nil {
				return nil, err
			}
		}
	}
	states := runtimeStates{}
	for id, item := range m.spaces {
		if id == "cloud" {
			continue
		}
		states[id] = "stopped"
		if item.runtime != nil {
			states[id] = "running"
		}
	}
	return states, nil
}
