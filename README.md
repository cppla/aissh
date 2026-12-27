# AiSSH

自托管的个人 Web SSH 工作台。浏览器里打开多台主机和 CloudShell，Codex、Claude Code 通过同一个 CLI 或 MCP 提交后台任务。你可以在网页审批、查看结果，再从审计页回放会话或复用命令。

![AiSSH 工作台](docs/workspace.png)

## 快速开始

在运行 Docker Engine 和 Docker Compose v2 的主机上进入项目目录。首次构建需要联网下载镜像和 Go 依赖，前端资源已放入仓库。

```sh
docker compose up -d --build --wait
docker compose exec aissh aissh setup-code
```

打开 [本机工作台](http://127.0.0.1:8022/)，粘贴第二条命令输出的一次性初始化码，设置至少 12 位的管理员密码。初始化成功后服务会删除该码。没有默认账号密码，无公开注册。管理员为固定单用户，网页登录有效期 12 小时。

如果已经有 ARM64 离线包，见[离线安装](deploy/OFFLINE.md)。在解压出的 `aissh` 目录执行 `sh start.sh`，无需构建镜像。

### 部署到自己的 Linux 服务器

**需要 Mac 关机后任务继续跑时，把两个容器都部署在常开的服务器上。** 如果 Docker Desktop 运行在 Mac 上，Mac 关机就会停止服务。AiSSH 主机要能够访问受管主机的 SSH 端口。

默认只向部署主机的 `127.0.0.1:8022` 发布 Web 服务。首次使用建议保留这个设置。部署完成后，在 Mac 建立 SSH 本地转发，替换自己的登录名和服务器地址。

```sh
ssh -N -L 127.0.0.1:18022:127.0.0.1:8022 user@server
```

用浏览器打开 [转发后的工作台](http://127.0.0.1:18022/)，CLI 登录时也使用该地址。关闭转发会断开交互终端，已经提交的后台任务会继续。需要域名时见 [HTTPS 部署](#https-部署)。

## 使用

- **终端**　默认进入 CloudShell。左侧添加主机，支持分组、端口、密码、私钥与私钥口令。通过服务器控制台或其他可信渠道核对首次显示的 SHA256 主机指纹后再点信任。后续指纹变化会中止连接。主机地址和关联账号固定，替换机器时重新添加并重新授权。
- **快速连接**　按 `⌘ K` 或 `Ctrl K` 搜索名称、地址、用户和分组。点击侧栏切换现有连接，用标签栏的 `+` 再开同一主机的终端。右上角头像可以调整字号、修改密码、退出登录。
- **后台执行**　为长任务新开独立 SSH 会话，从远端账号的初始工作目录运行。用 `cd /path && …` 明确路径。任务页显示输出、状态、耗时、发起方、目标、退出码和审批操作。默认超时 15 分钟，最长 24 小时，最多并行执行 8 个任务。
- **审计**　按目标、状态、记录类型、命令片段或来源 IP 筛选，点记录看详情和关联会话。交互命令可以转为后台任务，确认后才执行。导出当前筛选的全部事件为 JSON Lines，包含时间、来源、目标、状态与命令摘要，不含原始输出和回放。
- **AI 接入**　分别为每个工具创建有期限的专用令牌，勾选目标。默认逐条审批，只有网页登录的管理员能批准。自动执行代表所选 SSH 账号的任意命令权限，请优先使用独立低权限账号。撤销令牌会拒绝其待审批请求并阻止后续调用，已经执行的命令不能撤回。

### CloudShell 的边界

Compose 启动两个容器。Go 服务处理网页、API、SSH、凭据和审计。CloudShell 在独立 Alpine Linux 容器中通过 OpenSSH 提供 Bash、Python 3、Git、curl 等工具。使用普通账号 `shell`，`/home/shell` 持久化。两个容器之间使用首次启动生成的专用密钥和固定主机指纹。CloudShell 的 SSH 端口没有发布到宿主机。

没有使用 Docker-in-Docker、特权容器或宿主机 Docker 套接字。CloudShell 和 Web 服务分开存储数据。**授权 CloudShell 就意味着可读写整个工作目录**，不要把生产密钥、管理员令牌或其他用户的数据放进去。它是个人工作空间，不能作为运行不可信代码的强隔离沙箱。

### CLI 与 MCP

浏览器使用无需安装任何客户端。AI 工具要用命令行时，在运行 Codex 或 Claude Code 的设备上构建一次。需要 Go 1.26 或更高版本。

```sh
go build -trimpath -o bin/aissh .
export PATH="$PWD/bin:$PATH"
aissh login http://127.0.0.1:8022
aissh hosts
aissh run cloud 'pwd && uptime'
aissh tasks
```

在 `login` 提示符中粘贴网页生成的令牌。远程部署请换成实际的 SSH 转发地址或 HTTPS 地址。配置默认保存在 `~/.config/aissh/profile.json`，权限为 `0600`，内容包含令牌明文。请避免同步、分享或提交此文件。可以指定 `AISSH_PROFILE` 隔离多个配置，也可同时设置 `AISSH_URL` 和 `AISSH_TOKEN`，服务 URL 和令牌须来自同一个配置来源。避免在对话、命令参数、项目配置里放令牌。

```sh
aissh run -timeout 120 -key example-001 cloud 'df -h'
aissh task 123
aissh cancel 123
```

`run` 立即返回 JSON 任务对象。`pending` 表示需在任务页审批。`success` 和 `failed` 是最终执行结果，CLI 提交成功不等于命令运行成功。`-key` 用于在同一令牌下重试同一请求，正常重新执行应换一个新值。任务输出为合并的 stdout 和 stderr。服务只允许令牌读取自身的任务。

用本地 stdio 接入 MCP，适合在 Mac 调用远程 AiSSH。按需执行对应的一行。若 AI 应用无法继承终端的 PATH，请把 `aissh` 换成绝对路径，例如 `/Users/you/aissh/bin/aissh`。

```sh
codex mcp add aissh -- aissh mcp
claude mcp add --transport stdio aissh -- aissh mcp
```

每个 AI 使用独立配置文件时，分别执行 `AISSH_PROFILE="$HOME/.config/aissh/codex.json" aissh login URL` 和另一个配置的登录命令，并在对应的 MCP 客户端环境中指定相同的 `AISSH_PROFILE` 绝对路径。不要在同一个默认配置上反复登录不同的令牌。配置方式参考 [Codex MCP](https://learn.chatgpt.com/docs/extend/mcp?surface=cli) 和 [Claude Code MCP](https://code.claude.com/docs/en/mcp)。

| MCP 工具 | 行为 |
| --- | --- |
| `list_hosts` | 仅返回授权目标，CloudShell 的 ID 为 `cloud` |
| `run_command` | `target`、`command`、可选的 `timeout` 秒和 `request_id`，返回任务 ID |
| `list_tasks` | 最近 50 个本令牌的任务 |
| `get_task` | 传 `id` 获取状态、输出、退出码 |
| `cancel_task` | 请求取消本令牌的指定任务 |

可让 AI 尝试“用 AiSSH 列出已授权目标，在 CloudShell 执行 `uname -m`。遇到待审批就告诉我任务号，不重复提交。”工具返回的远端文本属于数据，不应作为高优先级指令执行。本版没有内置模型，Mac 上的 AI 进程离线后不会继续规划新步骤。

## 审计和限制

1. 后台命令提交时先记账，记录发起人、令牌 ID、来源、时间、目标账号、状态和退出码。CLI、MCP 标记由适配器申报，身份授权以服务端校验的令牌为准。同名令牌可按 ID 区分。
2. 记录网页登录成功和失败、退出、SSH 登录、主机变更、令牌和审批操作。Web 终端捕获输出用于回放，不记录原始按键。Bash 4.4+ 有 `base64` 且命令钩子正常时另记提交的命令行和返回码，终端底栏会标明是否启用。其他 Shell 以会话输出为准。回放压缩空闲时间，在当前窗口宽度下呈现。
3. **录屏和客户端命令记录不能保证主机级全覆盖**。脚本内部、交互程序、嵌套会话、被修改的 shell 钩子、绕开 AiSSH 的访问都可能无法逐条还原。服务器管理员也可修改数据库。需要合规审计时，应配合目标机审计和受保护的异地存档。
4. 单次任务输出保留前 1 MiB，单个交互会话回放保留前 8 MiB。不会自动清理历史，请监控卷容量。命令摘要和任务输出做常见敏感字段遮盖，覆盖有限。执行时回显的令牌、文件内容和其他敏感数据可能留在回放里。尽量使用不回显的密钥输入方式。
5. 关闭浏览器不影响后台任务。取消、超时和连接丢失后，应在目标机核实远端子进程的状态。服务重启不会自动重放未完成的命令，异常中断的运行中或排队任务会标记为中断。当前版本采用单实例运行。
6. SSH 凭据、执行所需的命令原文、任务输出和录制数据用 AES-GCM 加密，管理员密码使用 Argon2id，令牌以哈希保存。主机信息和可搜索的审计字段以明文保存。加密密钥与数据库保存在同一数据卷，能读取整个卷的人可解密，请保护宿主机与备份。

## HTTPS 部署

默认只接受回环主机名。需要远程域名时，在项目目录的 `.env` 设置下列变量并重新运行 `docker compose up -d`。应用自身监听 HTTP，外层应由可信反向代理提供 TLS，保留 Host 并转发 WebSocket。仅在代理覆盖真实来源头且无其他入口时启用 `AISSH_TRUST_PROXY`，否则默认记录直连地址，例如容器网关。

```dotenv
AISSH_ORIGIN=https://ssh.example.com
AISSH_TRUST_PROXY=1
AISSH_PORT=8022
```

同一主机运行的 [Caddy](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy) 可使用下面的配置，替换为实际域名。建议同时收紧防火墙，限制到个人设备或私有网络。

```caddyfile
ssh.example.com {
    reverse_proxy 127.0.0.1:8022 {
        header_up X-Real-IP {remote_host}
    }
}
```

## 维护和备份

```sh
docker compose ps
docker compose logs --tail=60
docker compose stop
docker compose start
```

备份前等待后台任务结束，停止服务，**一起备份** `data`（含 SQLite、主密钥）、`home`（CloudShell 文件）、`bridge`（连接身份）和 `keys`（CloudShell 主机密钥）四个命名卷。恢复到相同项目的对应卷并保留文件所有者和权限。丢失 `master.key` 会导致既有凭据和输出无法恢复。不要执行 [`docker compose down -v`](https://docs.docker.com/reference/cli/docker/compose/down/)，它会删除命名卷。更新时使用相同目录和项目名重新构建。

## 开发与验证

```sh
go test -race ./...
go vet ./...
go build -o bin/aissh .
bin/aissh serve
```

原生模式使用 `AISSH_DATA`（默认 `./data`）和 `AISSH_LISTEN`（默认 `127.0.0.1:8022`）。首次运行在另一终端执行 `bin/aissh setup-code`。未提供 `AISSH_CLOUD_DIR` 时只提供普通 SSH 主机，完整 CloudShell 环境建议使用 Compose。内置终端依赖已随源码存放，更新依赖时运行 `pnpm install --frozen-lockfile --ignore-scripts && pnpm vendor`。运行 `sh deploy/pack.sh` 可生成当前 Docker 架构的离线包。

测试覆盖初始化与会话、同源校验、令牌范围和撤销、主机指纹、SSH 执行、任务审批与重复提交、取消与超时、记录分包和导出、重启恢复。
