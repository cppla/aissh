package main

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Validate a filter before trimming it. A blank or malformed search must
// not silently turn into a request for the entire inventory or history.
func checkFilters(values ...string) error {
	for _, value := range values {
		if value != "" && (strings.TrimSpace(value) == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > 256) {
			return errors.New("筛选条件须为 1 至 256 个有效字符，不能全为空白")
		}
	}
	return nil
}

// The inventory contains at most 200 authorized targets. Filter it before
// MCP pagination, including when connected to an older server.
func (p profile) findHosts(ctx context.Context, in hostQuery) ([]Host, error) {
	if err := checkFilters(in.Query, in.Group); err != nil {
		return nil, err
	}
	hosts, err := p.hosts(ctx)
	if err != nil {
		return nil, err
	}
	query := strings.ToLower(strings.TrimSpace(in.Query))
	group := strings.TrimSpace(in.Group)
	matches := hosts[:0]
	for _, h := range hosts {
		if group != "" && !strings.EqualFold(h.Group, group) {
			continue
		}
		if query != "" {
			found := false
			for _, field := range []string{h.ID, h.Name, h.Address, h.User, h.Group} {
				if strings.Contains(strings.ToLower(field), query) {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		matches = append(matches, h)
	}
	return matches, nil
}

// Never turn a partial search match into a command target.
func (p profile) resolveTarget(ctx context.Context, target string) (string, error) {
	hosts, err := p.hosts(ctx)
	if err != nil {
		return "", err
	}
	id := ""
	for _, h := range hosts {
		if h.ID == target || h.Name == target {
			if id != "" && id != h.ID {
				return "", errors.New("目标不唯一，请使用 ID")
			}
			id = h.ID
		}
	}
	if id == "" {
		return "", errors.New("目标不存在或未获授权")
	}
	return id, nil
}

var taskStates = map[string]string{
	"pending": "待审批", "queued": "排队中", "running": "运行中", "canceling": "取消中",
	"canceled": "已取消", "rejected": "已拒绝", "interrupted": "已中断",
	"timeout": "已超时", "failed": "失败", "success": "成功",
}

func validTaskResponse(v Event) bool {
	return v.ID > 0 && v.Kind == "task" && v.Target != "" && taskStates[v.State] != ""
}

func (p profile) tasks(ctx context.Context, in taskQuery) ([]Event, error) {
	if in.Before < 0 {
		return nil, errors.New("无效的分页位置")
	}
	if err := checkFilters(in.Query, in.Target, in.State); err != nil {
		return nil, err
	}
	// Send filters to SQLite before its 50-row limit, not to the returned page.
	q := url.Values{}
	if in.Before > 0 {
		q.Set("before", strconv.FormatInt(in.Before, 10))
	}
	if in.Query != "" {
		q.Set("q", strings.TrimSpace(in.Query))
	}
	if in.State != "" {
		in.State = strings.ToLower(strings.TrimSpace(in.State))
		for key, label := range taskStates {
			if in.State == label {
				in.State = key
				break
			}
		}
		if taskStates[in.State] == "" {
			return nil, errors.New("未知任务状态，请使用待审批、排队中、运行中、取消中、已取消、已拒绝、已中断、已超时、失败或成功")
		}
		q.Set("state", in.State)
	}
	if in.Target != "" {
		if p.via == "CLI" {
			id, err := p.resolveTarget(ctx, in.Target)
			if err != nil {
				return nil, err
			}
			in.Target = id
		}
		q.Set("target", in.Target)
	}
	path := "tasks"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var list []Event
	if err := p.request(ctx, path, nil, &list); err != nil {
		return nil, err
	}
	for i, v := range list {
		if !validTaskResponse(v) || in.Before > 0 && v.ID >= in.Before {
			return nil, errors.New("AiSSH 返回的任务列表不完整或顺序错误")
		}
		if in.Target != "" && v.Target != in.Target || in.State != "" && v.State != in.State {
			return nil, errors.New("服务端返回了不符合筛选条件的任务，请使用 aissh doctor 检查版本")
		}
		p.reviewLink(&list[i])
		in.Before = v.ID
	}
	return list, nil
}
