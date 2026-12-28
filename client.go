package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"
)

type profile struct {
	URL    string `json:"url"`
	Token  string `json:"token"`
	via    string
	bridge *mcpBridge
}

func usage() {
	fmt.Print(`AiSSH · 自托管 SSH 工作台

  aissh doctor                             检查连接、授权和版本，不执行 SSH 命令
  aissh version                            查看本机版本
  aissh standalone                         启动 HTTPS 与 CloudShell（镜像默认入口）
  aissh serve                              启动 Web 服务
  aissh manager                            启动工作空间管理服务（容器专用）
  aissh cloud                              启动 CloudShell 环境（容器专用）
  aissh setup-code                         查看一次性初始化码
  aissh login https://ssh.example.com      通过安全提示保存用户令牌
  aissh hosts [-q 关键词] [-group 分组]     查找授权目标
  aissh run [-no-wait] [-timeout 900] [-key KEY] <目标 ID 或名称> '命令'
                                           自动执行最多等 3 秒，-no-wait 立即返回
  aissh tasks [-target 目标] [-state 状态] [-q 关键词] [-before ID]
                                           如 aissh tasks -state 失败，每次最多 50 条
  aissh task [-tail 行数 [-before offset]] ID
                                           查看状态、退出码与输出，offset 取自上次 -tail
  aissh cancel ID                          取消自己的任务，用 aissh task ID 确认结果
  aissh mcp                                启动本地 MCP stdio 适配器

使用 AISSH_PROFILE 指定配置文件，或同时设置 AISSH_URL 与 AISSH_TOKEN。
`)
}
func validateProfileURL(address string) error {
	u, e := url.Parse(address)
	if e != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || strings.ContainsAny(address, "?#") || u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Host)) {
		return errors.New("请使用 HTTPS 地址，仅本地回环允许 HTTP")
	}
	return nil
}
func (p profile) validate() error {
	if err := validateProfileURL(p.URL); err != nil {
		return err
	}
	if !strings.HasPrefix(p.Token, "ais_") {
		return errors.New("缺少 AiSSH 令牌")
	}
	return nil
}

func (p profile) send(req *http.Request) (*http.Response, error) {
	if p.bridge != nil {
		return p.bridge.call(req)
	}
	req.Header.Set("Authorization", "Bearer "+p.Token)
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	return client.Do(req)
}

func (p profile) request(ctx context.Context, path string, in, out any) error {
	method := "GET"
	var body io.Reader
	if in != nil {
		method = "POST"
		body = bytes.NewReader(jsonBytes(in))
	}
	req, e := http.NewRequestWithContext(ctx, method, p.URL+"/api/"+path, body)
	if e != nil {
		return e
	}
	req.Header.Set("X-AiSSH-Client", p.via)
	req.Header.Set("Content-Type", "application/json")
	resp, e := p.send(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	bodyLimit := &io.LimitedReader{R: resp.Body, N: (10 << 20) + 1}
	d := json.NewDecoder(bodyLimit)
	d.UseNumber()
	if resp.StatusCode != 200 {
		var j struct{ Error string }
		if d.Decode(&j) == nil && j.Error != "" {
			return fail(resp.StatusCode, j.Error)
		}
		return fail(resp.StatusCode, fmt.Sprintf("AiSSH HTTP %d", resp.StatusCode))
	}
	// Decode into the supplied pointer, retaining a top-level null as nil.
	if e = d.Decode(&out); e != nil {
		return e
	}
	e = d.Decode(&struct{}{})
	if out == nil || e == nil || bodyLimit.N == 0 {
		return errors.New("AiSSH 响应内容错误或过长")
	}
	if e != io.EOF {
		return e
	}
	return nil
}
func (p profile) hosts(ctx context.Context) ([]Host, error) {
	var v []Host
	if err := p.request(ctx, "hosts", nil, &v); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(v))
	for _, h := range v {
		if h.ID == "" || h.Name == "" || seen[h.ID] {
			return nil, errors.New("AiSSH 返回的目标列表不完整或编号重复")
		}
		seen[h.ID] = true
	}
	return v, nil
}

func requestRejected(err error) bool {
	var api apiError
	return errors.As(err, &api) && api.status >= 400 && api.status < 500 && api.status != http.StatusRequestTimeout
}

func (p profile) run(ctx context.Context, input TaskSpec) (taskPage, error) {
	if err := input.validate(); err != nil {
		return taskPage{}, err
	}
	var v taskPage
	generated := input.RequestID == ""
	if generated {
		input.RequestID = randomID(16)
	}
	// Opt in via the query string. Older servers ignore it and still return
	// a task ID. Keep client options out of the strict submission body.
	path := "tasks"
	if !input.NoWait {
		path += "?wait=true"
	}
	input.NoWait = false
	err := p.request(ctx, path, input, &v)
	if err == nil {
		if validTaskResponse(v.Event) && v.Target == input.Target {
			p.reviewLink(&v.Event)
			return v, nil
		}
		err = errors.New("AiSSH 返回的任务信息不完整或目标不符")
	}
	if requestRejected(err) {
		return taskPage{}, err
	}
	// The server may already have executed the command. Never replay it
	// automatically or echo an arbitrary caller-provided key.
	list, key := "aissh tasks", "-key"
	if p.via == "MCP" {
		list, key = "list_tasks", "request_id"
	}
	if generated {
		if p.via == "MCP" {
			key += "=" + strconv.Quote(input.RequestID)
		} else {
			key += " " + input.RequestID
		}
	}
	return taskPage{}, fmt.Errorf("无法确认任务是否已提交（%w）。请先用 %s 核对，重试同一任务时沿用 %s", err, list, key)
}

// Never forward a link supplied by a server or taken from command output.
func (p profile) reviewLink(v *Event) {
	v.ReviewURL = ""
	if v.State == "pending" {
		v.ReviewURL = p.URL + "/#tasks/" + strconv.FormatInt(v.ID, 10)
	}
}

func (p profile) requestTask(ctx context.Context, id int64, suffix string, in any) (taskPage, error) {
	if id <= 0 {
		return taskPage{}, errors.New("任务编号须为正整数")
	}
	var v taskPage
	if err := p.request(ctx, "tasks/"+strconv.FormatInt(id, 10)+suffix, in, &v); err != nil {
		return taskPage{}, err
	}
	if v.ID != id || !validTaskResponse(v.Event) {
		return taskPage{}, errors.New("AiSSH 返回的任务信息不完整或编号不符")
	}
	p.reviewLink(&v.Event)
	return v, nil
}

func (p profile) task(ctx context.Context, id int64, cancel bool) (Event, error) {
	if !cancel {
		v, err := p.requestTask(ctx, id, "", nil)
		return v.Event, err
	}
	v, err := p.requestTask(ctx, id, "/cancel", struct{}{})
	if err == nil {
		if v.State == "canceling" || v.State == "canceled" {
			return v.Event, nil
		}
		err = errors.New("AiSSH 返回的任务状态与取消请求不符")
	}
	if id <= 0 || requestRejected(err) {
		return Event{}, err
	}
	check := fmt.Sprintf("aissh task %d", id)
	if p.via == "MCP" {
		check = fmt.Sprintf("get_task({\"id\":%d})", id)
	}
	return Event{}, fmt.Errorf("无法确认任务 #%d 的取消结果（%w）。请用 %s 核对状态", id, err, check)
}

func profilePath() (string, error) {
	if path := os.Getenv("AISSH_PROFILE"); path != "" {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("无法确定用户主目录，请指定 AISSH_PROFILE")
	}
	return filepath.Join(home, ".config", "aissh", "profile.json"), nil
}
func login(url string) error {
	p := profile{URL: strings.TrimRight(url, "/"), via: "CLI"}
	if err := validateProfileURL(p.URL); err != nil {
		return err
	}
	path, e := profilePath()
	if e != nil {
		return e
	}
	fmt.Fprint(os.Stderr, "访问令牌（输入不显示）: ")
	token, e := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if e != nil {
		return e
	}
	p.Token = strings.TrimSpace(string(token))
	if e = p.validate(); e != nil {
		return e
	}
	if _, e = p.hosts(context.Background()); e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	if e = replacePrivateFile(path, jsonBytes(p)); e != nil {
		return e
	}
	fmt.Fprintln(os.Stderr, "已验证并保存至", path)
	return nil
}
func loadProfile() (profile, error) {
	p := profile{URL: os.Getenv("AISSH_URL"), Token: os.Getenv("AISSH_TOKEN"), via: "CLI"}
	if p.URL == "" && p.Token == "" {
		path, e := profilePath()
		if e != nil {
			return p, e
		}
		info, e := os.Stat(path)
		if errors.Is(e, os.ErrNotExist) {
			return p, errors.New("还没登录。请在网页「AI 接入」创建令牌，再执行 aissh login <工作台网址>")
		}
		if e != nil {
			return p, e
		}
		if !info.Mode().IsRegular() {
			return p, errors.New("AiSSH 配置路径须指向普通文件")
		}
		if info.Mode().Perm()&0077 != 0 {
			return p, errors.New("请将 AiSSH 配置文件权限设为 0600")
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return p, e
		}
		if e = json.Unmarshal(b, &p); e != nil {
			return p, e
		}
	} else if p.URL == "" || p.Token == "" {
		return p, errors.New("请同时设置 AISSH_URL 和 AISSH_TOKEN")
	}
	p.URL = strings.TrimRight(p.URL, "/")
	return p, p.validate()
}

// Host IDs are generated with randomID(12). Treat a leading dash in the
// final target as data while retaining normal flag and -- handling.
var dashHostID = regexp.MustCompile(`^-[A-Za-z0-9_-]{15}$`)

// flag.IntVar and Int64Var infer octal for leading zeros. Keep padded
// counts, timeouts and history cursors decimal, just like a task ID.
func decimalFlag[T int | int64](dst *T) func(string) error {
	return func(value string) error {
		n, err := strconv.ParseInt(value, 10, 64)
		if errors.Is(err, strconv.ErrSyntax) {
			// Retain explicit prefixes such as 0x, 0o and 0b.
			n, err = strconv.ParseInt(value, 0, 64)
		}
		if err != nil || int64(T(n)) != n {
			return errors.New("请使用有效的十进制整数")
		}
		*dst = T(n)
		return nil
	}
}

func command(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		usage()
		return nil
	}
	var taskID int64
	var hosts hostQuery
	var tasks taskQuery
	var output outputQuery
	var spec TaskSpec
	switch args[0] {
	case "version", "--version":
		if len(args) != 1 {
			return errors.New("用法: aissh version")
		}
		fmt.Println("AiSSH", appVersion)
		return nil
	case "doctor":
		if len(args) != 1 {
			return errors.New("用法: aissh doctor")
		}
		return doctor(context.Background(), os.Stdout)
	case "login":
		if len(args) != 2 {
			return errors.New("用法: aissh login URL")
		}
		return login(args[1])
	case "hosts", "tasks":
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		if args[0] == "hosts" {
			flags.StringVar(&hosts.Query, "q", "", "搜索名称、地址、账号、分组或 ID")
			flags.StringVar(&hosts.Group, "group", "", "完整分组名")
		} else {
			flags.Func("before", "只列出此任务编号之前的记录，最多 50 条", decimalFlag(&tasks.Before))
			flags.StringVar(&tasks.Target, "target", "", "完整目标 ID 或名称")
			flags.StringVar(&tasks.State, "state", "", "任务状态，例如 失败、待审批、running")
			flags.StringVar(&tasks.Query, "q", "", "搜索命令摘要或任务信息，例如 #123")
		}
		if err := flags.Parse(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("请用 aissh %s -q 关键词 搜索", args[0])
		}
	case "mcp":
		if len(args) != 1 {
			return errors.New("用法: aissh mcp")
		}
	case "task", "cancel":
		argv := args[1:]
		if args[0] == "task" {
			flags := flag.NewFlagSet("task", flag.ContinueOnError)
			flags.Func("tail", "只读最后几行，可配合 -before 继续往前读", decimalFlag(&output.Tail))
			flags.Func("before", "从上次返回的正数 offset 往前读", func(value string) error {
				n, err := strconv.Atoi(value)
				if err != nil || n <= 0 {
					return errors.New("请使用上一页的正数 offset，没有 offset 表示已到开头")
				}
				output.Before = n
				return nil
			})
			if err := flags.Parse(argv); err != nil {
				if errors.Is(err, flag.ErrHelp) {
					return nil
				}
				return err
			}
			if flags.NFlag() > 0 && output.Tail <= 0 {
				return errors.New("请用 -tail 指定正数行数")
			}
			argv = flags.Args()
		}
		if len(argv) != 1 {
			return errors.New("请指定任务编号")
		}
		var err error
		taskID, err = strconv.ParseInt(argv[0], 10, 64)
		if err != nil || taskID <= 0 {
			return errors.New("任务编号须为正整数")
		}
	case "run":
		flags := flag.NewFlagSet("run", flag.ContinueOnError)
		flags.BoolVar(&spec.NoWait, "no-wait", false, "立即返回任务编号，不等待执行结果")
		spec.Timeout = 900
		flags.Func("timeout", "执行超时秒数，1 至 86400，默认 900", decimalFlag(&spec.Timeout))
		flags.StringVar(&spec.RequestID, "key", "", "幂等标识")
		argv := args[1:]
		if n := len(argv); n >= 2 && dashHostID.MatchString(argv[n-2]) && (n == 2 || argv[n-3] != "--") {
			argv = slices.Insert(slices.Clone(argv), n-2, "--")
		}
		if err := flags.Parse(argv); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if flags.NArg() != 2 {
			return errors.New("用法: aissh run [-no-wait] [-timeout 900] [-key KEY] <目标> '命令'")
		}
		if spec.Timeout == 0 {
			return errors.New("超时范围 1 至 86400 秒")
		}
		spec.Target, spec.Command = flags.Arg(0), flags.Arg(1)
		if err := spec.validate(); err != nil {
			return err
		}
	default:
		return errors.New("未知命令，请查看 aissh help")
	}
	p, e := loadProfile()
	if e != nil {
		return e
	}
	ctx := context.Background()
	var out any
	switch args[0] {
	case "hosts":
		out, e = p.findHosts(ctx, hosts)
	case "run":
		spec.Target, e = p.resolveTarget(ctx, spec.Target)
		if e != nil {
			return e
		}
		out, e = p.run(ctx, spec)
	case "tasks":
		out, e = p.tasks(ctx, tasks)
	case "task", "cancel":
		if output.Tail != 0 || output.Before != 0 {
			output.ID = taskID
			out, e = p.readOutput(ctx, output)
		} else {
			out, e = p.task(ctx, taskID, args[0] == "cancel")
		}
	case "mcp":
		p.via = "MCP"
		return p.mcp(ctx)
	}
	if e != nil {
		return e
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
