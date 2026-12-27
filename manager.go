package main

// The manager has no TCP listener. The Web process can request a small set of
// workspace operations via a private Unix socket. Docker paths, image, user,
// network policy, mounts, entrypoint and capabilities are never client input.
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	managerSocket  = "/control/manager.sock"
	channelsDir    = "/channels"
	maxWorkspaces  = 12
	labelProject   = "io.aissh.project"
	labelWorkspace = "io.aissh.workspace"
	labelExpires   = "io.aissh.expires"
)

var workspaceID = regexp.MustCompile(`^cs-[0-9a-f]{24}$`)
var composeProject = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,95}$`)
var dockerID = regexp.MustCompile(`^[0-9a-f]{64}$`)
var errRestartNotRunning = fail(409, "工作空间未运行，无法重启")

type resources struct {
	CPU     float64 `json:"cpu"`
	Memory  int     `json:"memory"` // MiB
	Network bool    `json:"network"`
	Expires int64   `json:"expires"` // Unix milliseconds, zero means persistent
}

func (s resources) expired() bool { return s.Expires != 0 && s.Expires <= now() }
func (s resources) valid() bool {
	return slices.Contains([]float64{0.5, 1, 1.5, 2, 4}, s.CPU) &&
		slices.Contains([]int{256, 512, 768, 1024, 2048, 4096}, s.Memory) &&
		s.Expires >= 0 && s.Expires <= time.Now().Add(7*24*time.Hour).UnixMilli()
}

type managerRequest struct {
	Action string     `json:"action"`
	ID     string     `json:"id,omitempty"`
	Spec   *resources `json:"spec,omitempty"`
}

func (r managerRequest) validate() error {
	if r.Action == "list" && r.ID == "" && r.Spec == nil {
		return nil
	}
	if !workspaceID.MatchString(r.ID) {
		return fail(400, "无效的工作空间 ID")
	}
	switch r.Action {
	case "create":
		if r.Spec != nil && r.Spec.valid() && !r.Spec.expired() {
			return nil
		}
	case "start", "stop", "restart", "rebuild", "delete":
		if r.Spec == nil {
			return nil
		}
	}
	return fail(400, "无效的工作空间操作或资源配置")
}

type runtimeStates map[string]string
type cloudControl interface {
	call(context.Context, managerRequest) (runtimeStates, error)
}
type localManager struct{ client *http.Client }

func socketClient(path string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", path)
		}, IdleConnTimeout: 20 * time.Second, MaxIdleConns: 4},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       35 * time.Second,
	}
}
func (m localManager) call(ctx context.Context, in managerRequest) (runtimeStates, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", "http://manager/workspaces", bytes.NewReader(jsonBytes(in)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, fail(503, "CloudShell 管理服务不可用，请检查 manager 服务")
	}
	defer resp.Body.Close()
	d := json.NewDecoder(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != 200 {
		var r struct{ Error string }
		if d.Decode(&r) == nil && r.Error != "" {
			return nil, fail(resp.StatusCode, r.Error)
		}
		return nil, fail(502, "CloudShell 管理服务响应异常")
	}
	var states runtimeStates
	if d.Decode(&states) != nil || states == nil {
		return nil, fail(502, "无法读取 CloudShell 状态")
	}
	return states, nil
}

type dockerManager struct {
	mu       sync.Mutex
	project  string
	docker   *http.Client
	channels string
}

type object = map[string]any
type labels = map[string]string
type volumeInfo struct {
	Name, Driver string
	Labels       labels
	Options      map[string]string
}
type containerInfo struct {
	ID, State string
	Names     []string
	Labels    labels
}
type networkInfo struct {
	ID, Name, Driver string
	Labels           labels
}

var dockerMissing = errors.New("docker resource not found")
var dockerUnchanged = errors.New("docker container already started or stopped")

// Fixed Engine API version. VolumeOptions.Subpath requires API 1.45 or newer.
func (m *dockerManager) engine(ctx context.Context, method, path string, body, result any) error {
	var b io.Reader
	if body != nil {
		b = bytes.NewReader(jsonBytes(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker/v1.45"+path, b)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.docker.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	r := io.LimitReader(resp.Body, 4<<20)
	if resp.StatusCode == 404 {
		return dockerMissing
	}
	if resp.StatusCode == http.StatusNotModified {
		return dockerUnchanged
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var detail struct{ Message string }
		_ = json.NewDecoder(io.LimitReader(r, 2048)).Decode(&detail)
		return fmt.Errorf("Docker %s %s: %d %s", method, strings.Split(path, "?")[0], resp.StatusCode, detail.Message)
	}
	if result == nil {
		_, err = io.Copy(io.Discard, r)
		return err
	}
	return json.NewDecoder(r).Decode(result)
}
func filters(items ...string) string {
	return url.QueryEscape(string(jsonBytes(map[string][]string{"label": items})))
}
func (m *dockerManager) name(id string) string { return m.project + "-" + id }
func (m *dockerManager) channel(id string) string {
	root := m.channels
	if root == "" {
		root = channelsDir
	}
	return filepath.Join(root, id)
}
func (m *dockerManager) owned(l labels, id string) bool {
	return workspaceID.MatchString(id) && l[labelProject] == m.project && l[labelWorkspace] == id
}
func (m *dockerManager) volumes(ctx context.Context) (map[string]volumeInfo, error) {
	var list struct{ Volumes []volumeInfo }
	if err := m.engine(ctx, "GET", "/volumes?filters="+filters(labelProject+"="+m.project), nil, &list); err != nil {
		return nil, err
	}
	out := map[string]volumeInfo{}
	for _, v := range list.Volumes {
		id := v.Labels[labelWorkspace]
		if m.owned(v.Labels, id) && v.Name == m.name(id)+"-home" && v.Driver == "local" && len(v.Options) == 0 {
			out[id] = v
		}
	}
	return out, nil
}
func (m *dockerManager) containers(ctx context.Context) (map[string]containerInfo, error) {
	var list []containerInfo
	if err := m.engine(ctx, "GET", "/containers/json?all=1&filters="+filters(labelProject+"="+m.project), nil, &list); err != nil {
		return nil, err
	}
	out := map[string]containerInfo{}
	for _, c := range list {
		id := c.Labels[labelWorkspace]
		if m.owned(c.Labels, id) && dockerID.MatchString(c.ID) && slices.Contains(c.Names, "/"+m.name(id)) {
			out[id] = c
		}
	}
	return out, nil
}
func (m *dockerManager) image(ctx context.Context) (string, error) {
	// Resolve the deployment's single image before removing an existing
	// container. Only an image with the expected role dispatcher can run.
	ref := env("AISSH_IMAGE", m.project+"-aissh")
	var image struct {
		ID     string
		Config struct {
			Labels     labels
			Entrypoint []string
		}
	}
	if err := m.engine(ctx, "GET", "/images/"+url.PathEscape(ref)+"/json", nil, &image); err != nil {
		if errors.Is(err, dockerMissing) {
			return "", fail(503, "本地缺少 AiSSH 镜像，请重新构建或加载离线包")
		}
		return "", err
	}
	if image.Config.Labels["io.aissh.runtime"] != "1" || !slices.Equal(image.Config.Entrypoint, []string{"/usr/local/bin/aissh"}) ||
		!strings.HasPrefix(image.ID, "sha256:") || !dockerID.MatchString(image.ID[7:]) {
		return "", fail(503, "需要支持 cloud 启动命令的 AiSSH 统一镜像，请更新部署")
	}
	return image.ID, nil
}

func (m *dockerManager) network(ctx context.Context, id string, create bool) error {
	name := m.name(id) + "-net"
	var n networkInfo
	err := m.engine(ctx, "GET", "/networks/"+name, nil, &n)
	if errors.Is(err, dockerMissing) {
		if !create {
			return nil
		}
		return m.engine(ctx, "POST", "/networks/create", object{
			"Name": name, "Driver": "bridge", "Labels": labels{labelProject: m.project, labelWorkspace: id},
			"Options": labels{"com.docker.network.bridge.enable_icc": "false"},
		}, nil)
	}
	if err != nil {
		return err
	}
	if n.Name != name || !m.owned(n.Labels, id) || n.Driver != "bridge" || !dockerID.MatchString(n.ID) {
		return fail(409, "同名网络不属于当前工作空间")
	}
	if !create {
		err = m.engine(ctx, "DELETE", "/networks/"+n.ID, nil, nil)
		if !errors.Is(err, dockerMissing) {
			return err
		}
	}
	return nil
}

func (m *dockerManager) config(id, image string, s resources) object {
	name := m.name(id)
	network := "none"
	if s.Network {
		network = name + "-net"
	}
	restart := "unless-stopped"
	if s.Expires > 0 {
		restart = "no"
	}
	return object{
		"Image": image, "Cmd": []string{"cloud"}, "Hostname": id[:11], "User": "0:0",
		"Labels": labels{labelProject: m.project, labelWorkspace: id, labelExpires: strconv.FormatInt(s.Expires, 10)},
		"Env":    []string{"AISSH_MANAGED=1", "AISSH_WORKSPACE_ID=" + id, "AISSH_EXPIRES=" + strconv.FormatInt((s.Expires+999)/1000, 10)},
		"HostConfig": object{
			"NetworkMode": network, "Init": true, "ReadonlyRootfs": true,
			"CapDrop":     []string{"ALL"},
			"CapAdd":      []string{"AUDIT_WRITE", "CHOWN", "DAC_OVERRIDE", "FOWNER", "SETGID", "SETUID", "SYS_CHROOT", "KILL"},
			"SecurityOpt": []string{"no-new-privileges:true"},
			"PidsLimit":   256, "Memory": int64(s.Memory) << 20, "MemorySwap": int64(s.Memory) << 20,
			"NanoCpus":      int64(s.CPU * 1e9),
			"RestartPolicy": object{"Name": restart},
			"LogConfig":     object{"Type": "local", "Config": labels{"max-size": "2m", "max-file": "2"}},
			"Tmpfs":         labels{"/tmp": "rw,nosuid,nodev,noexec,size=64m,mode=1777", "/run": "rw,nosuid,nodev,noexec,size=8m,mode=755"},
			"Mounts": []object{
				{"Type": "volume", "Source": name + "-home", "Target": "/home/shell"},
				{"Type": "volume", "Source": m.project + "_channels", "Target": "/bridge",
					"VolumeOptions": object{"Subpath": id, "NoCopy": true}},
			},
		},
	}
}

func (m *dockerManager) createHome(ctx context.Context, id string, s resources) (volumeInfo, error) {
	v := volumeInfo{Name: m.name(id) + "-home", Driver: "local", Labels: labels{
		labelProject: m.project, labelWorkspace: id, labelExpires: strconv.FormatInt(s.Expires, 10),
		"io.aissh.spec": string(jsonBytes(s)),
	}}
	var created volumeInfo
	err := m.engine(ctx, "POST", "/volumes/create", v, &created)
	if err != nil {
		return volumeInfo{}, err
	}
	// Docker returns a pre-existing volume on name collision. Never adopt it.
	if created.Name != v.Name || !m.owned(created.Labels, id) || created.Driver != "local" ||
		len(created.Options) > 0 || created.Labels["io.aissh.spec"] != v.Labels["io.aissh.spec"] {
		return volumeInfo{}, fail(409, "同名数据卷不属于当前工作空间")
	}
	return created, nil
}
func (m *dockerManager) provision(ctx context.Context, id, image string, s resources, old containerInfo) (string, error) {
	if s.Network {
		if err := m.network(ctx, id, true); err != nil {
			return "", err
		}
	}
	dir := m.channel(id)
	if err := os.Mkdir(dir, 0711); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if stat, err := os.Lstat(dir); err != nil || !stat.IsDir() {
		return "", errors.New("invalid channel directory")
	}
	// The entrypoint refuses to initialize secrets unless Docker mounted
	// exactly this subdirectory. Never expose all channels on an old engine.
	marker := filepath.Join(dir, ".workspace")
	if err := secureFile(marker, []byte(id)); err != nil {
		if !os.IsExist(err) {
			return "", err
		}
		// A partial restore may leave a marker that the entrypoint rejects.
		// Check it before removing an otherwise usable container.
		info, err := os.Lstat(marker)
		if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(id)) {
			return "", fail(409, "工作空间通道标记异常，请检查备份")
		}
		if data, err := os.ReadFile(marker); err != nil || string(data) != id {
			return "", fail(409, "工作空间通道标记不匹配，请检查备份")
		}
	}
	// Keep the previous container until the image, network and channel are
	// ready. Only container creation needs the old name to be released.
	if err := m.removeContainer(ctx, old); err != nil {
		return "", err
	}
	var out struct{ ID string }
	err := m.engine(ctx, "POST", "/containers/create?name="+m.name(id), m.config(id, image, s), &out)
	if err != nil {
		return "", err
	}
	if !dockerID.MatchString(out.ID) {
		return "", errors.New("invalid container ID")
	}
	return out.ID, nil
}
func (m *dockerManager) removeContainer(ctx context.Context, c containerInfo) error {
	if c.ID == "" {
		return nil
	}
	err := m.engine(ctx, "DELETE", "/containers/"+c.ID+"?force=true", nil, nil)
	if errors.Is(err, dockerMissing) {
		return nil
	}
	return err
}
func (m *dockerManager) destroy(ctx context.Context, id string, c containerInfo, v volumeInfo) error {
	if err := m.removeContainer(ctx, c); err != nil {
		return err
	}
	if err := m.network(ctx, id, false); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join("/control", "resume-"+id))
	if err := os.RemoveAll(m.channel(id)); err != nil {
		return err
	}
	// Remove the labelled volume last: it is also the retry record for the
	// independent expiration sweeper when the Web service is stopped.
	if v.Name != "" {
		err := m.engine(ctx, "DELETE", "/volumes/"+v.Name, nil, nil)
		if !errors.Is(err, dockerMissing) {
			return err
		}
	}
	return nil
}
func (m *dockerManager) operate(ctx context.Context, r managerRequest) (runtimeStates, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	vlist, err := m.volumes(ctx)
	if err != nil {
		return nil, err
	}
	clist, err := m.containers(ctx)
	if err != nil {
		return nil, err
	}
	states := runtimeStates{}
	for id, v := range vlist {
		states[id] = "missing"
		if c, ok := clist[id]; ok && c.Labels[labelExpires] == v.Labels[labelExpires] {
			states[id] = "stopped"
			if c.State == "running" {
				states[id] = "running"
			}
		}
	}
	if r.Action == "list" {
		return states, nil
	}
	id := r.ID
	v, exists := vlist[id]
	c := clist[id]
	if r.Action == "delete" {
		if err = m.destroy(ctx, id, c, v); err != nil {
			return nil, err
		}
		delete(states, id)
		return states, nil
	}
	var spec resources
	if r.Action == "create" {
		if exists || c.ID != "" {
			return nil, fail(409, "工作空间 ID 已存在")
		}
		if len(vlist) >= maxWorkspaces {
			return nil, fail(409, "工作空间数量已达上限")
		}
		spec = *r.Spec
	} else {
		if !exists || json.Unmarshal([]byte(v.Labels["io.aissh.spec"]), &spec) != nil || !spec.valid() ||
			strconv.FormatInt(spec.Expires, 10) != v.Labels[labelExpires] || (c.ID != "" && c.Labels[labelExpires] != v.Labels[labelExpires]) {
			return nil, fail(409, "工作空间数据卷缺失或配置不匹配，请检查备份")
		}
	}
	if spec.expired() {
		return nil, fail(410, "临时空间已到期")
	}
	if r.Action == "create" || r.Action == "rebuild" {
		image, e := m.image(ctx)
		if e != nil {
			return nil, e
		}
		if r.Action == "create" {
			v, err = m.createHome(ctx, id, spec)
			if err != nil {
				return nil, err
			}
		}
		c.ID, err = m.provision(ctx, id, image, spec, c)
		if err != nil {
			var conflict apiError
			if r.Action == "create" && errors.As(err, &conflict) && conflict.status == 409 {
				// A conflicting network must be left untouched, including on rollback.
				if cleanupErr := m.engine(ctx, "DELETE", "/volumes/"+v.Name, nil, nil); cleanupErr != nil {
					log.Printf("volume rollback %s: %v", id, cleanupErr)
				}
			}
			return nil, err
		}
	} else if c.ID == "" {
		return nil, fail(409, "容器已移除，请重建工作空间")
	} else if r.Action == "restart" && c.State != "running" {
		return nil, errRestartNotRunning
	}
	if r.Action == "stop" || r.Action == "restart" {
		err = m.engine(ctx, "POST", "/containers/"+c.ID+"/stop?t=3", nil, nil)
		// The container may have exited since the list request.
		if err == dockerUnchanged && r.Action == "restart" {
			return nil, errRestartNotRunning
		}
		if err != nil && err != dockerUnchanged {
			return nil, err
		}
		states[id] = "stopped"
	}
	if r.Action == "start" && c.State == "running" {
		return states, nil
	}
	// A force-removed relay may leave a stale socket behind. Only a fresh
	// listener from this start may signal readiness to the Web process.
	if err = os.Remove(filepath.Join(m.channel(id), "ssh.sock")); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if r.Action == "stop" {
		return states, nil
	}
	// Provisioning or stopping the old container can outlast the TTL.
	if spec.expired() {
		return nil, fail(410, "临时空间已到期")
	}
	if err = m.engine(ctx, "POST", "/containers/"+c.ID+"/start", nil, nil); err != nil && err != dockerUnchanged {
		return nil, err
	}
	states[id] = "running"
	return states, nil
}

func (m *dockerManager) sweep(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	volumes, err := m.volumes(ctx)
	if err != nil {
		return err
	}
	var containers map[string]containerInfo
	for id, v := range volumes {
		expiry, e := strconv.ParseInt(v.Labels[labelExpires], 10, 64)
		if e != nil || expiry <= 0 || expiry > now() {
			continue
		}
		if containers == nil {
			containers, err = m.containers(ctx)
			if err != nil {
				return err
			}
		}
		if e = m.destroy(ctx, id, containers[id], v); e != nil {
			log.Printf("expire %s: %v", id, e)
		} else {
			log.Printf("expired %s", id)
		}
	}
	return nil
}

// Managed containers have no Compose service labels. Stop them when Compose
// stops the manager and resume only the ones it actually stopped.
func (m *dockerManager) suspend(ctx context.Context, resume bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := m.containers(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for id, c := range list {
		if !resume && c.State != "running" {
			continue
		}
		marker := filepath.Join("/control", "resume-"+id)
		wg.Go(func() {
			op := "stop?t=3"
			if resume {
				b, e := os.ReadFile(marker)
				if e != nil {
					return
				}
				if string(b) != c.ID {
					_ = os.Remove(marker)
					return
				}
				exp, e := strconv.ParseInt(c.Labels[labelExpires], 10, 64)
				if e != nil || exp > 0 && exp <= now() {
					_ = os.Remove(marker)
					return
				}
				op = "start"
			} else if e := os.WriteFile(marker, []byte(c.ID), 0600); e != nil {
				log.Printf("cannot save resume state for %s: %v", id, e)
			}
			if e := m.engine(ctx, "POST", "/containers/"+c.ID+"/"+op, nil, nil); e != nil && e != dockerUnchanged {
				log.Printf("%s %s: %v", op, id, e)
			}
			if resume {
				_ = os.Remove(marker)
			}
		})
	}
	wg.Wait()
	return nil
}
func (m *dockerManager) handle(w http.ResponseWriter, r *http.Request) {
	handleControl(w, r, m.operate)
}

func handleControl(w http.ResponseWriter, r *http.Request, operate func(context.Context, managerRequest) (runtimeStates, error)) {
	var in managerRequest
	if err := decode(w, r, &in); err != nil {
		writeError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	states, err := operate(ctx, in)
	if err != nil {
		var ae apiError
		if !errors.As(err, &ae) {
			log.Printf("manager %s %s: %v", in.Action, in.ID, err)
			err = fail(502, "CloudShell 操作失败，请查看管理服务日志")
		}
		writeError(w, err)
		return
	}
	_ = reply(w, states)
}

func managerHealth() error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://manager/healthz", nil)
	resp, err := socketClient(managerSocket).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("manager unavailable")
	}
	return nil
}

func serveManager() error {
	project := os.Getenv("AISSH_PROJECT")
	if !composeProject.MatchString(project) {
		return errors.New("invalid AISSH_PROJECT")
	}
	m := &dockerManager{project: project, docker: socketClient("/var/run/docker.sock")}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := m.sweep(ctx); err != nil {
		return fmt.Errorf("需要 Docker Engine 26+ (API 1.45) 和可访问的 Docker 套接字: %w", err)
	}
	if err := m.suspend(ctx, true); err != nil {
		return err
	}
	if err := os.Remove(managerSocket); err != nil && !os.IsNotExist(err) {
		return err
	}
	listener, err := net.Listen("unix", managerSocket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = os.Chmod(managerSocket, 0660); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /workspaces", m.handle)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if m.engine(r.Context(), "GET", "/_ping", nil, nil) != nil {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	})
	server := http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 4096}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	log.Printf("CloudShell manager ready for %s (Unix socket only)", project)
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			deadline, cancel := context.WithTimeout(context.Background(), 24*time.Second)
			defer cancel()
			_ = server.Shutdown(deadline)
			return m.suspend(deadline, false)
		case err := <-done:
			return err
		case <-tick.C:
			sweepCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if err := m.sweep(sweepCtx); err != nil && ctx.Err() == nil {
				log.Printf("expiry sweep: %v", err)
			}
			cancel()
		}
	}
}
