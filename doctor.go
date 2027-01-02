package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"time"
)

// Source archives and Docker builds need no Git checkout. A VCS stamp,
// when available, distinguishes local builds of the same release.
const releaseVersion = "2.1.0"

var appVersion = buildVersion()
var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$`)

func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return releaseVersion
	}
	var rev, dirty string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = ".dirty"
			}
		}
	}
	if len(rev) >= 12 {
		return releaseVersion + "+" + rev[:12] + dirty
	}
	return releaseVersion
}

// Compare features, not commit hashes. A newer server can support a
// client built earlier, and Docker images may have no revision metadata.
var taskFeatures = []string{"task_filters", "task_wait", "output_pages", "output_tail", "cancel_retry"}
var inspectFeatures = []string{"inspect"}
var agentFeatures = slices.Concat(taskFeatures, inspectFeatures)

type agentStatus struct {
	Version  string   `json:"version"`
	Features []string `json:"features"`
	Approval string   `json:"approval"`
	Expires  int64    `json:"expires"`
	Targets  int      `json:"targets"`
	Inactive int      `json:"inactive"`
}

// Only report the current grant. No SSH connection, account name, host
// details, task submission or writes to the usage/audit tables.
func (a *App) doctorStatus(w http.ResponseWriter, r *http.Request) error {
	u, err := a.bearerActor(r)
	if err != nil {
		return err
	}
	hosts, err := a.hosts(r.Context(), u)
	if err != nil {
		return err
	}
	return reply(w, grantStatus(u, hosts))
}

func grantStatus(u Actor, hosts []hostRecord) agentStatus {
	v := agentStatus{Version: appVersion, Features: agentFeatures, Approval: "manual", Expires: u.Expires, Targets: len(hosts)}
	if u.Inspect {
		v.Approval, v.Features = "inspect", inspectFeatures
	} else if u.Auto {
		v.Approval = "automatic"
	}
	for _, h := range hosts {
		if u.Inspect && (h.ID == "cloud" || h.Workspace != nil) {
			v.Targets--
			continue
		}
		if h.Workspace != nil && h.Workspace.State != "running" {
			v.Inactive++
		}
	}
	return v
}

func doctor(ctx context.Context, out io.Writer) error {
	fmt.Fprintln(out, "本机 AiSSH", appVersion)
	p, err := loadProfile()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return p.checkConnection(ctx, out)
}

func (p profile) checkConnection(ctx context.Context, out io.Writer) error {
	var status agentStatus
	err := p.request(ctx, "doctor", nil, &status)
	var api apiError
	legacy := errors.As(err, &api) && api.status == http.StatusNotFound
	if legacy {
		// A pre-doctor server can still validate a grant with one ordinary
		// inventory read. Don't guess its policy or run a test command.
		var hosts []Host
		hosts, err = p.hosts(ctx)
		status.Targets = len(hosts)
	}
	if err != nil {
		return connectionAdvice(err)
	}
	if !legacy && (len(status.Version) > 64 || !versionPattern.MatchString(status.Version) ||
		status.Approval != "manual" && status.Approval != "automatic" && status.Approval != "inspect" || status.Expires <= 0 ||
		status.Targets < 0 || status.Inactive < 0 || status.Inactive > status.Targets) {
		return errors.New("服务端自检信息不完整，请检查工作台网址和服务端版本")
	}
	if legacy {
		fmt.Fprintf(out, "已连接 %s，令牌有效，%d 个授权目标。\n", p.URL, status.Targets)
		fmt.Fprintln(out, "服务端未提供自检信息，无法确认版本和审批方式。请更新服务端。")
	} else {
		mode := "逐条审批"
		if status.Approval == "inspect" {
			mode = "只读巡检"
		} else if status.Approval == "automatic" {
			mode = "自动执行"
		}
		fmt.Fprintf(out, "已连接 %s · 服务端 AiSSH %s\n", p.URL, status.Version)
		fmt.Fprintf(out, "授权 %d 个目标 · %s · 有效至 %s\n", status.Targets, mode, time.UnixMilli(status.Expires).Format("2006-01-02 15:04 MST"))
		if status.Inactive > 0 {
			fmt.Fprintf(out, "有 %d 个 CloudShell 未运行。\n", status.Inactive)
		}
	}
	if status.Targets == 0 {
		if status.Approval == "inspect" {
			return errors.New("当前没有授权的 SSH 主机，请在网页「AI 接入」中为巡检令牌选择 SSH 主机")
		}
		return errors.New("当前没有授权目标，请在网页「AI 接入」中为令牌选择主机或 CloudShell")
	}
	if status.Inactive == status.Targets {
		return errors.New("请先在网页启动已授权的 CloudShell")
	}
	if legacy {
		return nil
	}
	// Older servers without inspection still support every task operation.
	required := taskFeatures
	if status.Approval == "inspect" {
		required = inspectFeatures
	}
	for _, name := range required {
		if !slices.Contains(status.Features, name) {
			return errors.New("连接正常，但服务端缺少部分功能，请更新服务端")
		}
	}
	if !slices.Contains(status.Features, "inspect") {
		fmt.Fprintln(out, "连接和授权正常，任务功能可用。使用主机巡检请更新服务端。")
		return nil
	}
	fmt.Fprintln(out, "连接和授权正常，客户端与服务端功能匹配，支持主机巡检（inspect）。")
	return nil
}

// Proxies can echo request data in error bodies. Print only local guidance.
func connectionAdvice(err error) error {
	var api apiError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.As(err, &api):
		switch api.status {
		case http.StatusUnauthorized:
			return errors.New("令牌无效、过期或已撤销。请在网页「AI 接入」创建新令牌并重新登录")
		case http.StatusForbidden:
			return errors.New("访问被拒绝，请核对工作台域名、端口和 AISSH_ORIGIN")
		default:
			return fmt.Errorf("工作台返回 HTTP %d，请检查服务地址和容器日志", api.status)
		}
	case errors.As(err, &cert):
		return errors.New("HTTPS 证书验证失败，请检查域名、有效期和证书链")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("连接超时，请检查工作台网址和网络")
	case errors.Is(err, context.Canceled):
		return err
	default:
		return errors.New("无法连接 AiSSH，请用浏览器确认工作台网址和端口是否正确")
	}
}
