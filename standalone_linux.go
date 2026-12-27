package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	appUID      = 10001
	runDir      = "/run/aissh"
	privateDir  = "/config/private"
	homesDir    = "/config/workspaces"
	localSocket = runDir + "/manager.sock"
	launchPath  = "/usr/local/bin/aissh"
)

// Directory parents are either a dedicated bind mount or root-owned. Never
// recurse into a workspace or follow a link created by a shell or web user.
func ownDir(path string, uid, gid int, perm os.FileMode) error {
	if err := os.Mkdir(path, perm); err != nil && !os.IsExist(err) {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = f.Chown(uid, gid); err != nil {
		return err
	}
	return f.Chmod(perm)
}

func checkMounts() error {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	if err = checkMountInfo(string(b)); err != nil {
		return err
	}
	if _, err := os.Stat("/var/run/docker.sock"); !os.IsNotExist(err) {
		return errors.New("单容器模式无需 Docker 套接字，请移除 docker.sock 挂载")
	}
	for _, p := range []string{"/config/aissh.db", "/config/master.key"} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			return errors.New("检测到旧数据，请恢复完整的单容器 /config 备份，旧 Compose 数据请使用兼容部署")
		}
	}
	return nil
}

func checkMountInfo(mounts string) error {
	config, ssl := false, false
	for line := range strings.SplitSeq(mounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		switch fields[4] {
		case "/config":
			config = strings.Contains(","+fields[5]+",", ",rw,")
			// Optional mountinfo fields precede the separator and filesystem type.
			_, fs, _ := strings.Cut(line, " - ")
			if strings.HasPrefix(fs, "tmpfs ") || strings.HasPrefix(fs, "ramfs ") {
				return errors.New("/config 不能使用临时文件系统，请挂载持久目录")
			}
			if strings.HasPrefix(fs, "fakeowner ") {
				// Web and SSH can still be used. Do not discard an existing
				// installation or weaken CloudShell's filesystem restrictions.
				log.Print("检测到 Docker Desktop 共享目录 fakeowner，CloudShell 可能无法读写工作文件。Mac 本地试用可用 -v aissh-config:/config，已有数据请先完整迁移")
			}
		case "/ssl":
			ssl = strings.Contains(","+fields[5]+",", ",ro,")
		}
	}
	if !config {
		return errors.New("请挂载可读写的持久目录 -v /data/aissh/config:/config")
	}
	if !ssl {
		return errors.New("请只读挂载证书目录 -v /data/aissh/ssl:/ssl:ro")
	}
	return nil
}

// A missing part of a backup must not look like an unclaimed new service.
// The default identity is provisioned before the first Web process starts,
// so an interrupted bootstrap can legitimately have only that identity.
func checkStorage(base string) error {
	present := func(relative string) bool {
		_, err := os.Lstat(filepath.Join(base, relative))
		return !os.IsNotExist(err)
	}
	hasDB, hasKey := present("data/aissh.db"), present("data/master.key")
	hasDefault := present("private/cloud/state.json")
	incomplete := errors.New("数据不完整，请恢复原 /config 下的数据库、master.key 和工作空间身份")
	if hasDB != hasKey || hasDB && !hasDefault ||
		!hasDB && (present("data/setup-code") || hasDefault && !present("data")) {
		return incomplete
	}
	if !hasDB {
		// service.lock and the service logs can predate database creation.
		// SQLite sidecars, daily audit files and user spaces cannot.
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if present("data/aissh.db" + suffix) {
				return incomplete
			}
		}
		for _, dir := range []string{"logs", "private", "workspaces"} {
			entries, err := os.ReadDir(filepath.Join(base, dir))
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			for _, entry := range entries {
				name := entry.Name()
				if dir == "logs" && strings.HasPrefix(name, "audit-") && strings.HasSuffix(name, ".jsonl") ||
					dir != "logs" && workspaceID.MatchString(name) {
					return incomplete
				}
			}
		}
		return nil
	}
	for _, path := range []string{"data/aissh.db", "data/master.key", "private/cloud/state.json"} {
		info, err := os.Lstat(filepath.Join(base, path))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("无效的持久文件 /config/%s，请恢复备份", path)
		}
	}
	return nil
}

func certificatePaths(dir, cert, key string) (string, string, error) {
	if cert != "" || key != "" {
		for _, path := range []string{cert, key} {
			if filepath.Dir(path) != dir || filepath.Clean(path) != path {
				return "", "", errors.New("请同时指定 /ssl 下的 AISSH_TLS_CERT 和 AISSH_TLS_KEY")
			}
		}
		return cert, key, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", "", err
	}
	for _, entry := range entries {
		base, ok := strings.CutSuffix(entry.Name(), ".pem")
		if !ok || base == "" || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, base+".key")
		if info, e := os.Lstat(path); e == nil && info.Mode().IsRegular() {
			if cert != "" {
				return "", "", errors.New("/ssl 中有多套证书，请指定 AISSH_TLS_CERT 和 AISSH_TLS_KEY")
			}
			cert, key = filepath.Join(dir, entry.Name()), path
		}
	}
	if cert == "" {
		return "", "", errors.New("/ssl 中缺少同名的 .pem 和 .key 文件，也可指定 AISSH_TLS_CERT 和 AISSH_TLS_KEY")
	}
	return cert, key, nil
}

func readWorkerInput(origin string) ([]byte, error) {
	certPath, keyPath, err := certificatePaths("/ssl", os.Getenv("AISSH_TLS_CERT"), os.Getenv("AISSH_TLS_KEY"))
	if err != nil {
		return nil, err
	}
	read := func(path string) ([]byte, error) {
		f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return nil, fmt.Errorf("证书或私钥文件无效: %s", path)
		}
		return io.ReadAll(io.LimitReader(f, 1<<20))
	}
	cert, err := read(certPath)
	if err != nil {
		return nil, err
	}
	key, err := read(keyPath)
	if err != nil {
		return nil, err
	}
	files := tlsFiles{cert, key}
	if _, err = directTLS(origin, files); err != nil {
		return nil, err
	}
	return jsonBytes(workerInput{TLS: files, Admin: dockerAdmin()}), nil
}

func privateListener(path string) (*net.UnixListener, error) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err = os.Chown(path, 0, appUID); err == nil {
		err = os.Chmod(path, 0660)
	}
	if err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func standalone() error {
	if os.Geteuid() != 0 {
		return errors.New("请使用镜像的默认启动用户，Web 和工作空间会自动降权")
	}
	if os.Getpid() == 1 {
		if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
			return err
		}
		return syscall.Exec("/usr/bin/tini", []string{"tini", "--", launchPath, "standalone"}, os.Environ())
	}
	init, err := os.ReadFile("/proc/1/comm")
	if err != nil || os.Getppid() != 1 || (string(init) != "tini\n" && string(init) != "docker-init\n") {
		return errors.New("请使用镜像默认入口和独立 PID 命名空间")
	}
	syscall.Umask(0077)
	if err := checkMounts(); err != nil {
		return err
	}
	// Let the web service and shell users traverse these directories without
	// granting them permission to enumerate or replace siblings.
	if err := ownDir("/config", 0, 0, 0711); err != nil {
		return err
	}
	if err := ownDir(privateDir, 0, 0, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(privateDir+"/runtime.lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("该 /config 正在使用中或不支持文件锁")
	}
	closeLog, err := serviceLog(privateDir, "manager.log")
	if err != nil {
		return err
	}
	defer closeLog()
	if err = runStandalone(); err != nil {
		log.Printf("启动或运行失败: %v", err)
	}
	return err
}

func runStandalone() error {
	origin := strings.TrimRight(os.Getenv("AISSH_ORIGIN"), "/")
	input, err := readWorkerInput(origin)
	if err != nil {
		return err
	}
	if err = checkStorage("/config"); err != nil {
		return err
	}
	for _, path := range []string{"/config/data", "/config/logs"} {
		if err := ownDir(path, appUID, appUID, 0700); err != nil {
			return err
		}
	}
	// A plain --tmpfs /run can start out world-writable. OpenSSH checks
	// every parent of AuthorizedKeysFile. Keep StrictModes enabled.
	for _, path := range []string{"/run", "/run/sshd"} {
		if err := ownDir(path, 0, 0, 0755); err != nil {
			return err
		}
	}
	for _, path := range []string{homesDir, runDir, runDir + "/tmp", standaloneChannels} {
		if err := ownDir(path, 0, 0, 0711); err != nil {
			return err
		}
	}
	if err := os.WriteFile(runDir+"/standalone", nil, 0600); err != nil {
		return err
	}
	// Validate the sandbox on the actual deployment kernel before opening
	// HTTPS. Never fall back to an unconfined shell.
	m := &standaloneManager{spaces: make(map[string]*localSpace)}
	if err := m.restore(); err != nil {
		return err
	}
	defer m.close()
	probe := exec.Command("/usr/local/libexec/workspace-shell", "--probe")
	probe.Env = []string{"AISSH_NET=1"}
	if b, err := probe.CombinedOutput(); err != nil {
		return fmt.Errorf("CloudShell 隔离检查失败，请使用支持 Landlock 和 seccomp 的 Linux 内核: %s (%w)", strings.TrimSpace(string(b)), err)
	}
	listener, err := privateListener(localSocket)
	if err != nil {
		return err
	}
	defer listener.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /workspaces", func(w http.ResponseWriter, r *http.Request) {
		handleControl(w, r, m.operate)
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 4096}
	defer server.Close()
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	// Bind the low port before dropping privileges. The worker serves TLS
	// on the inherited socket without needing CAP_NET_BIND_SERVICE.
	https, err := net.ListenTCP("tcp", &net.TCPAddr{Port: 80})
	if err != nil {
		return fmt.Errorf("无法监听容器内 HTTPS 端口 80: %w", err)
	}
	webSocket, err := https.File()
	_ = https.Close()
	if err != nil {
		return err
	}
	child := exec.Command(launchPath, "serve")
	child.Env = []string{
		"PATH=/usr/local/bin:/usr/bin:/bin", "TZ=" + env("TZ", "UTC"),
		"AISSH_STANDALONE=1", "AISSH_DATA=/config/data", "AISSH_LOG_DIR=/config/logs",
		"AISSH_LISTEN=:8443", "AISSH_ORIGIN=" + origin,
		"AISSH_MANAGER_SOCKET=" + localSocket, "AISSH_CLOUD_DIR=" + standaloneChannels + "/cloud",
	}
	child.Stdin, child.Stdout, child.Stderr = bytes.NewReader(input), os.Stdout, os.Stderr
	child.ExtraFiles = []*os.File{webSocket}
	child.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: appUID, Gid: appUID}}
	err = child.Start()
	_ = webSocket.Close()
	if err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	log.Print("CloudShell 管理服务已就绪，数据保存在 /config")
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case err = <-exited:
			return err
		case err = <-stopped:
			cancel()
		case <-ctx.Done():
		case <-tick.C:
			m.sweep()
			continue
		}
		_ = child.Process.Signal(syscall.SIGTERM)
		select {
		case childErr := <-exited:
			return errors.Join(err, childErr)
		case <-time.After(8 * time.Second):
			_ = child.Process.Kill()
			return <-exited
		}
	}
}
