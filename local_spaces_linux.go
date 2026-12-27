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
	"golang.org/x/sys/unix"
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

func (s *localSpace) saveState(dir string, active, deleting bool) error {
	next := *s
	next.Active, next.Deleting = active, deleting
	path := filepath.Join(dir, "state.json")
	temp := path + "." + randomID(8)
	if err := secureFile(temp, jsonBytes(next)); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		return err
	}
	// A failed write or rename leaves the previous state in effect.
	s.Active, s.Deleting = active, deleting
	return syncDir(dir)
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

const (
	creatingSpacePrefix = ".creating-"
	retiredSpacePrefix  = ".retired-"
)

func creatingSpaceID(name string) (string, bool) {
	id, ok := strings.CutPrefix(name, creatingSpacePrefix)
	return id, ok && (id == "cloud" || workspaceID.MatchString(id))
}

// A home awaiting its first rename has never had a user session. Preserve
// unexpected files from a partial restore rather than adopting or erasing them.
func checkCreationDir(path string, home bool) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		expected := name == ".bashrc"
		if !home {
			expected = name == "host" || name == "id" || name == "state.json" || strings.HasPrefix(name, "state.json.")
		}
		if !expected || !entry.Type().IsRegular() {
			return fmt.Errorf("CloudShell 创建目录含有未知文件，请核对备份: %s", path)
		}
	}
	return nil
}

func publishSpaceDir(from, to string) error {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	if os.IsExist(err) {
		return fail(409, "CloudShell 目录已存在，请核对备份")
	}
	return err
}

// Each rename stays inside its own parent directory. Publishing the identity
// commits the creation. Its home must already be durable at that point.
func (m *standaloneManager) create(s *localSpace) error {
	stage := creatingSpacePrefix + s.ID
	private, home := filepath.Join(privateDir, stage), filepath.Join(homesDir, stage)
	for _, path := range []string{s.private(), s.home(), private, home} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			if err == nil {
				return fail(409, "CloudShell 目录已存在，请核对备份")
			}
			return err
		}
	}
	if err := os.Mkdir(private, 0700); err != nil {
		return err
	}
	homeCreated := false
	defer func() {
		if m.spaces[s.ID] == s {
			return
		}
		// Leave the staging identity for startup if cleanup is interrupted.
		if homeCreated && (os.RemoveAll(home) != nil || syncDir(homesDir) != nil) {
			return
		}
		_ = os.RemoveAll(private)
	}()
	if err := syncDir(privateDir); err != nil {
		return err
	}
	if err := os.Mkdir(home, 0700); err != nil {
		return err
	}
	homeCreated = true
	rc, err := os.ReadFile("/home/shell/.bashrc")
	if err != nil {
		return err
	}
	if err = secureFile(home+"/.bashrc", rc); err != nil {
		return err
	}
	if err = os.Chown(home+"/.bashrc", s.uid(), s.uid()); err != nil {
		return err
	}
	if err = os.Chown(home, s.uid(), s.uid()); err != nil {
		return err
	}
	if err = syncDir(home); err != nil {
		return err
	}
	if err = syncDir(homesDir); err != nil {
		return err
	}
	for _, name := range []string{"host", "id"} {
		if err = generateIdentity(private + "/" + name); err != nil {
			return err
		}
	}
	if err = s.saveState(private, s.Active, false); err != nil {
		return err
	}
	if err = publishSpaceDir(private, s.private()); err != nil {
		return err
	}
	m.spaces[s.ID] = s
	if err = syncDir(privateDir); err != nil {
		return err
	}
	if err = publishSpaceDir(home, s.home()); err != nil {
		return err
	}
	return syncDir(homesDir)
}

// Move the complete identity out of the live namespace before unlinking any
// files. A crash during RemoveAll must not leave a live ID without state.json.
func removeSpaceIdentity(dir string) error {
	parent := filepath.Dir(dir)
	retired := filepath.Join(parent, retiredSpacePrefix+filepath.Base(dir))
	if err := os.Rename(dir, retired); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := syncDir(parent); err != nil {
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
	staging := map[string]bool{}
	for _, entry := range entries {
		id := entry.Name()
		if pending, ok := creatingSpaceID(id); ok && entry.IsDir() {
			if err := checkCreationDir(filepath.Join(dir, id), false); err != nil {
				return err
			}
			staging[pending] = true
			continue
		}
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
	var ready []string
	for _, entry := range entries {
		id := entry.Name()
		if (id == "cloud" || workspaceID.MatchString(id)) && m.spaces[id] == nil {
			return fmt.Errorf("工作目录缺少对应身份，请恢复 /config/private/%s", id)
		}
		if pending, ok := creatingSpaceID(id); ok {
			if !entry.IsDir() || !staging[pending] && m.spaces[pending] == nil {
				return fmt.Errorf("CloudShell 临时工作目录缺少创建记录: %s", pending)
			}
			if _, err := os.Lstat(filepath.Join(homes, pending)); !os.IsNotExist(err) {
				return fmt.Errorf("CloudShell 工作目录冲突，请核对备份: %s", pending)
			}
			if err := checkCreationDir(filepath.Join(homes, id), true); err != nil {
				return err
			}
			if !staging[pending] {
				ready = append(ready, pending)
			}
		}
	}
	for id := range staging {
		if m.spaces[id] != nil {
			return fmt.Errorf("CloudShell 身份目录冲突，请核对备份: %s", id)
		}
	}
	// Never interpret an unmarked, incomplete backup as a new space.
	// Resolve only our outstanding renames, after validating all live IDs.
	for _, id := range ready {
		if err := publishSpaceDir(filepath.Join(homes, creatingSpacePrefix+id), filepath.Join(homes, id)); err != nil {
			return err
		}
	}
	for id := range staging {
		if err := os.RemoveAll(filepath.Join(homes, creatingSpacePrefix+id)); err != nil {
			return err
		}
		retired = append(retired, filepath.Join(dir, creatingSpacePrefix+id))
	}
	if len(ready)+len(staging) > 0 {
		if err := syncDir(homes); err != nil {
			return err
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
	if err := os.RemoveAll(filepath.Join(homesDir, creatingSpacePrefix+s.ID)); err != nil {
		return err
	}
	if err := syncDir(homesDir); err != nil {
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
		if r.Action == "restart" && s.runtime == nil {
			return nil, errRestartNotRunning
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
			// Saving state and stopping the previous runtime can outlast the TTL.
			if s.Spec.expired() {
				return nil, fail(410, "工作空间已到期或正在删除")
			}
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
