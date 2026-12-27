package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

// sshd runs in inetd mode. Each accepted connection has one fixed account,
// one pinned host identity and no TCP listener, port forwarding or user rc.
type shellRuntime struct {
	listener *net.UnixListener
	done     chan struct{}
	mu       sync.Mutex
	sessions map[*exec.Cmd]struct{}
	wg       sync.WaitGroup
}

func channelFile(path string, data []byte, mode os.FileMode) error {
	if err := secureFile(path, data); err != nil {
		return err
	}
	if err := os.Chown(path, 0, appUID); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// OpenSSH looks up the home in passwd, not just $HOME. Use a root-owned
// runtime link per account so ~/.ssh/config and known_hosts follow the
// workspace even when the account slot is later assigned to another space.
func (s *localSpace) accountHome() string { return runDir + "/home-" + s.user() }

func (s *localSpace) removeRuntimeFiles() error {
	err := os.Remove(s.accountHome())
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return errors.Join(err, os.RemoveAll(s.temp()), os.RemoveAll(s.channel()))
}

func (s *localSpace) start() (err error) {
	if s.runtime != nil {
		return nil
	}
	if err := s.removeRuntimeFiles(); err != nil {
		return err
	}
	// A failed start may already have published the session key and FIFOs.
	defer func() {
		if err != nil {
			err = errors.Join(err, s.removeRuntimeFiles())
		}
	}()
	if err := ownDir(s.channel(), 0, 0, 0711); err != nil {
		return err
	}
	if err := ownDir(s.temp(), s.uid(), s.uid(), 0700); err != nil {
		return err
	}
	if err := os.Symlink(s.home(), s.accountHome()); err != nil {
		return err
	}
	views := s.reports()
	if err := s.prepareReports(views); err != nil {
		return err
	}
	for _, name := range []string{"host", "id"} {
		raw, err := os.ReadFile(s.private() + "/" + name)
		if err != nil {
			return err
		}
		key, err := ssh.ParsePrivateKey(raw)
		if err != nil {
			return err
		}
		if err = channelFile(s.channel()+"/"+name+".pub", ssh.MarshalAuthorizedKey(key.PublicKey()), 0644); err != nil {
			return err
		}
		if name == "id" {
			if err = channelFile(s.channel()+"/id", raw, 0440); err != nil {
				return err
			}
		}
	}
	if err := channelFile(s.channel()+"/user", []byte(s.user()), 0440); err != nil {
		return err
	}
	l, err := privateListener(s.channel() + "/ssh.sock")
	if err != nil {
		return err
	}
	rt := &shellRuntime{listener: l, done: make(chan struct{}), sessions: make(map[*exec.Cmd]struct{})}
	s.runtime = rt
	network := 0
	if s.Spec.Network {
		network = 1
	}
	args := []string{"-i", "-e", "-f", "/etc/ssh/sshd_local", "-h", s.private() + "/host",
		"-o", "AllowUsers=" + s.user(), "-o", "AuthorizedKeysFile=" + s.channel() + "/id.pub",
		"-o", fmt.Sprintf("SetEnv=AISSH_WORKSPACE=%s AISSH_NET=%d AISSH_CORES=%d AISSH_MEMORY=%d",
			s.ID, network, int(s.Spec.CPU), s.Spec.Memory)}
	dir := s.channel() + "/reports"
	ctx, cancel := context.WithCancel(context.Background())
	rt.wg.Go(func() { rt.reports(ctx, dir, views) })
	go func() {
		defer cancel()
		rt.serve(args)
	}()
	return nil
}

func (rt *shellRuntime) serve(args []string) {
	defer close(rt.done)
	for {
		conn, err := rt.listener.AcceptUnix()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			log.Printf("CloudShell accept: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		err = rt.launch(conn, exec.Command("/usr/sbin/sshd", args...))
		_ = conn.Close()
		if err != nil {
			log.Printf("CloudShell sshd: %v", err)
		}
	}
}

func (rt *shellRuntime) launch(conn *net.UnixConn, cmd *exec.Cmd) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.sessions) >= 16 {
		return errors.New("空间会话数已达上限")
	}
	f, err := conn.File()
	if err != nil {
		return err
	}
	defer f.Close()
	if err = unix.SetNonblock(int(f.Fd()), false); err != nil {
		return err
	}
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "TZ=" + env("TZ", "UTC")}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = f, f, log.Writer()
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	rt.sessions[cmd] = struct{}{}
	rt.wg.Go(func() {
		_ = cmd.Wait()
		rt.mu.Lock()
		delete(rt.sessions, cmd)
		rt.mu.Unlock()
	})
	return nil
}

func (rt *shellRuntime) close() {
	_ = rt.listener.Close()
	<-rt.done
	rt.mu.Lock()
	for cmd := range rt.sessions {
		_ = cmd.Process.Kill()
	}
	rt.mu.Unlock()
	rt.wg.Wait()
}

func matchesAccount(uid string, status []byte, readErr error) (bool, error) {
	if readErr != nil {
		// A process can exit before opening /proc/PID/status (ENOENT)
		// or after opening it but before reading it (ESRCH).
		if errors.Is(readErr, os.ErrNotExist) || errors.Is(readErr, unix.ESRCH) {
			return false, nil
		}
		return false, readErr
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if strings.HasPrefix(line, "Uid:") {
			ids := strings.Fields(line)
			return len(ids) >= 2 && ids[1] == uid, nil
		}
	}
	return false, nil
}

// Only in the container's private PID namespace. Reap detached workspace
// processes before removing data or making the account available for reuse.
// Pin each process before checking its UID so PID reuse cannot target a peer.
func stopAccount(uid int) error {
	if uid <= 20000 || uid > 20000+maxWorkspaces {
		return errors.New("invalid workspace uid")
	}
	account := strconv.Itoa(uid)
	for tries := 0; tries < 40; tries++ {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return err
		}
		found := false
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid <= 1 {
				continue
			}
			fd, err := unix.PidfdOpen(pid, 0)
			if errors.Is(err, unix.ESRCH) {
				continue
			}
			if err != nil {
				return err
			}
			data, err := os.ReadFile("/proc/" + entry.Name() + "/status")
			match, err := matchesAccount(account, data, err)
			if err != nil {
				unix.Close(fd)
				return err
			}
			if match {
				found = true
				if err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
					unix.Close(fd)
					return err
				}
			}
			unix.Close(fd)
		}
		if !found {
			return nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return errors.New("仍有工作空间进程未退出，已保留文件与用户")
}

func (s *localSpace) stop() error {
	if s.runtime != nil {
		s.runtime.close()
		s.runtime = nil
	}
	if err := stopAccount(s.uid()); err != nil {
		return err
	}
	return s.removeRuntimeFiles()
}
