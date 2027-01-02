# AiSSH HTTP API

脚本可直接调用工作台的 `/api/` 路由。接入 Codex 或 Claude Code 请用[远程 MCP](ACCESS.md)，地址为 `/mcp`。下文只列允许 AI 令牌调用的业务接口。

## 最小请求

在网页「AI 接入」为脚本创建一次专属令牌，或使用已妥善保存、仍有效的同一枚令牌。每次请求都带 `Authorization: Bearer <令牌>`，POST 使用 `Content-Type: application/json`。不要把令牌放进 URL、聊天、脚本源码或命令参数。

下面用 Bash 或 Zsh 和 [curl 7.76+](https://curl.se/docs/manpage.html#--fail-with-body)。在可信终端执行，替换工作台地址，末尾不加斜线。看到提示后输入令牌并回车，输入不会显示。

```sh
set +x
aissh_origin='https://ssh.example.com:8444'
printf 'AiSSH 令牌 > ' >&2
IFS= read -rs aissh_api_token </dev/tty && printf '\n' >&2
```

在同一终端定义函数。它让 curl 从[标准输入读取授权头](https://curl.se/docs/manpage.html#-H)，只使用 HTTPS，不自动跟随重定向。先做两次只读查询，不连接 SSH。

```sh
aissh_api() {
  local endpoint="$1"
  : "${aissh_api_token:?请先输入令牌}"
  shift
  printf 'Authorization: Bearer %s\n' "$aissh_api_token" |
    curl -q -sS --fail-with-body --proto '=https' -H @- \
      -H 'Content-Type: application/json' "$aissh_origin/api/$endpoint" "$@"
}

aissh_api doctor
aissh_api hosts
```

确认 `hosts` 中有已授权的默认空间 `cloud` 后，可提交一次 `pwd`。换用其他目标时填返回的准确 `id`。`demo-pwd-01` 是本次提交的唯一标识，重试保持原值，新任务请换新值。

```sh
aissh_api 'tasks?wait=true' --data '{"target":"cloud","command":"pwd","timeout":30,"request_id":"demo-pwd-01"}'
```

读取响应的 `id` 和 `state`。若为 `pending`，请管理员在工作台的「任务」中核对并批准。原始 HTTP 响应不附带 `review_url`，可用已知工作台地址拼出 `https://ssh.example.com:8444/#tasks/123`。链接仅含任务号，仍需管理员登录。将下面的 `123` 替换成响应中的编号。

```sh
aissh_api tasks/123
aissh_api 'tasks/123?tail=50'
aissh_api 'tasks?target=cloud&state=failed'
aissh_api 'tasks?q=%23123'
```

确需取消时调用 `aissh_api tasks/123/cancel --data '{}'`，再按原编号查询。使用完毕执行 `unset aissh_api_token`。避免把含敏感信息的命令和输出留在历史记录或日志中。

## 接口与权限

成功时以下接口返回 HTTP 200 和 JSON。每枚令牌只能列出授权目标，查看或取消本令牌提交且目标仍在授权范围内的任务。即使同名，换一枚令牌也无法读取旧令牌的任务。审批、拒绝、交互终端、主机和空间管理、令牌管理、历史保留设置及全局审计仅限 Web 管理员。

| 方法和路径 | 请求与返回 |
| --- | --- |
| `GET /api/doctor` | 仅令牌自检。返回 `version`、`features`、`approval`（`manual` 逐条审批或 `automatic` 自动执行）、`expires`（Unix 毫秒）、`targets`（授权目标数）、`inactive`（其中未运行的受管空间数）。不更新令牌使用时间 |
| `GET /api/hosts` | 返回授权目标数组，含 `id`、`name`、`address`、`port`、`user`、`group`、`auth`、`fingerprint`。已明确共享的 SSH 目标还可含 `memo.note`（文本）和 `memo.tags`（字符串数组）。无分页，按需在客户端筛选。若有 `workspace`，检查 `state` 为 `running`、`expires` 未到期（Unix 毫秒，0 为持久） |
| `POST /api/tasks` | 按下表提交命令，默认立即返回任务对象。用 `?wait=true` 最多等约 3 秒获取结果，`pending` 立即返回 |
| `GET /api/tasks` | 任务摘要数组，按 `id` 降序，每页最多 50 条，不含输出。可组合 `target`、`state`、`q` 和 `before` |
| `GET /api/tasks/{id}` | 任务对象和全部已保存输出。可用 `offset` 或 `tail` 进行[输出分页](#任务状态和输出) |
| `POST /api/tasks/{id}/cancel` | 发送 `{}`，返回任务对象。允许对 `canceling`、`canceled` 重试，其他已结束状态通常返回 409 |

**任务列表翻页**　`target` 为目标 ID，`state` 使用英文状态。`q` 搜索命令摘要、发起人、目标、来源或编号，`q=%23123` 精确查 `#123`。满 50 条时保留筛选条件，把最后一条的 `id` 作为下一页 `before`，例如 `GET /api/tasks?target=cloud&state=failed&before=123`。只返回编号小于该值的任务，少于 50 条即可结束。HTTP 列表直接返回数组，没有 MCP 的 `next_before` 字段。

## 提交字段

| JSON 字段 | 类型 | 说明 |
| --- | --- | --- |
| `target` | 字符串，必填 | 来自 `GET /api/hosts` 的准确 ID。默认空间为 `cloud`，新增空间以 `cs-` 开头 |
| `command` | 字符串，必填 | 非空 UTF-8 命令，最长 16 KiB。允许换行和制表符，禁止隐藏控制字符。每次使用新的 SSH 会话 |
| `timeout` | 整数，可选 | 执行超时秒数，1 至 86400，省略或填 0 时为 900 |
| `request_id` | 字符串，可选 | 最长 100 字节。建议每次新提交生成唯一值，如 UUID。省略或空串不去重 |
| `no_wait` | 布尔值，可选 | `true` 时即使有 `?wait=true` 也立即返回，不改变执行超时 |

请求体限 128 KiB，不接受未知字段。断线或收到不明确的结果时，先查原任务。需要重试且已设置 `request_id` 时，使用同一令牌、目标 ID、命令、超时和请求标识。相同提交会返回原任务编号，复用标识更改任务内容会返回 409。`wait` 和 `no_wait` 仅影响等待响应的方式。

任务和去重信息按[历史记录保留期限](../README.md#历史记录保留期限)一起清理，默认保留 5 年。清理后查询原编号返回 404。重新提交同一请求可能再次执行命令，无法确认旧任务结果时请先核实目标机状态。

## 任务状态和输出

先保存任务编号 `id`，根据 `state` 判断进度。**HTTP 200 只表示请求成功。** 任务对象还可包含 `kind`（`task`）、`target`、`label`、`detail`（命令摘要）、`actor`、`owner`（令牌 ID）、`source`、`at` 和 `updated`（Unix 毫秒）、`timeout`、`message`、`code` 和 `output`。没有收到退出码时省略 `code`，空输出时可省略 `output`。

| `state` | 含义和操作 |
| --- | --- |
| `pending` | 等待管理员审批，尚未执行 |
| `queued`、`running` | 已排队或运行中。间隔查询原编号，无需重交 |
| `canceling` | 取消处理中，继续查原编号 |
| `success`、`failed` | 成功时退出码为 0。非零退出码或执行前失败为 `failed` |
| `rejected` | 已拒绝，或执行前授权失效等原因导致任务被拒绝 |
| `canceled`、`timeout`、`interrupted` | 已取消、超时或中断。命令可能已执行，远端子进程可能仍在运行。再次执行前请核实 |

`output` 合并标准输出和标准错误。超过 1 MiB 时保留开头和结尾各至多 512 KiB，另加省略标记。`?wait=true` 返回的长结果只含末尾最多 50 行。需要完整读取时，等任务结束后再按以下任一方向翻页。

- **从头读**　`GET /api/tasks/123?offset=0`，把响应的 `next_offset` 原样传给下一页 `offset`，直至没有 `next_offset`。
- **从末尾读**　`GET /api/tasks/123?tail=50`，若响应有正数 `offset`，把它作为 `before` 继续请求，例如 `?tail=50&before=4096`（假设上页返回 `offset: 4096`）。没有 `offset` 即到开头。`tail` 与 `before` 都须为正整数，不能与 `offset` 同用。

输出页按 JSON 编码后最多 12 KiB，游标是已保存文本的 UTF-8 字节位置。`output_bytes` 表示已保存的总字节数，`middle_omitted: true` 表示中段已省略。此处 `before` 是输出位置，任务列表的 `before` 才是任务编号。

## 错误处理

应用错误通常返回 `{"error":"原因"}`。收到错误后先核对已有任务，尤其是等待响应时发生断线或授权变化的情况。

| HTTP 状态 | 建议 |
| --- | --- |
| 400 | 检查 JSON 字段、超时、编号和分页参数 |
| 401 | 检查 Bearer 令牌是否有效或已被撤销 |
| 403 | 检查目标授权、管理员权限、JSON 请求头和[代理配置](ACCESS.md#反向代理和排错) |
| 404 | 目标、任务不存在或当前令牌无法查看该任务 |
| 409 | 检查请求标识冲突、空间是否已启动、任务是否仍可取消 |
| 410 | 临时 CloudShell 已到期 |
| 429 | 等待中的任务过多，稍后再试 |
| 5xx | 检查工作台和空间是否就绪，先核对提交结果再决定是否重试 |
