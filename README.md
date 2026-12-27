# AiSSH

自托管的个人 Web SSH 工作台。浏览器里连接多台主机，按项目创建持久或临时 CloudShell。Codex、Claude Code 通过同一个 CLI 或 MCP 提交后台任务。你可以在网页审批、查看结果，再从审计页回放会话或复用命令。

![AiSSH 工作台](docs/workspace.png)

## 快速开始

在运行 **Docker Engine 26+ 和 Docker Compose v2 或更新版** 的 Linux 主机或 Mac Docker Desktop 上进入项目目录。每个工作空间只挂载自己的通道子目录，需要 [Engine API 1.45](https://docs.docker.com/reference/api/engine/version-history/#v145-api-changes)。首次构建需要联网，前端资源已随源码提供。

部署包含一个可以访问本机 Docker 引擎的管理服务。请使用自己管理的 Docker 主机，先了解[权限和隔离范围](#权限和隔离范围)。

```sh
docker compose up -d --build --wait
docker compose exec aissh aissh setup-code
```

打开 [本机工作台](http://127.0.0.1:8022/)，粘贴第二条命令输出的一次性初始化码，设置至少 12 位的管理员密码。初始化成功后服务会删除该码。没有默认账号密码，无公开注册。管理员为固定单用户，网页登录有效期 12 小时。

整套服务只需一个镜像。已有对应架构的[离线包](deploy/OFFLINE.md)时，在解压出的 `aissh` 目录执行 `sh start.sh` 即可。已有镜像标签时可使用[单镜像部署](#单镜像部署)。

### 部署到自己的 Linux 服务器

**需要 Mac 关机后任务继续跑时，把整套 Compose 服务部署在常开的服务器上。** 如果 Docker Desktop 运行在 Mac 上，Mac 关机就会停止服务。AiSSH 主机要能够访问受管主机的 SSH 端口。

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

### 创建多个 CloudShell

在终端左侧「工作空间」旁点 **＋ 新建**，填写名称，选择保留方式，再点「创建并打开」。每个空间拥有独立容器、工作卷、SSH 身份和 AI 授权。标签栏的 `+` 则用于在同一个空间里多开会话。默认空间 `cloud` 由 Compose 管理，升级后继续使用原来的数据。

| 保留方式 | 适合用途 | 文件和到期行为 |
| --- | --- | --- |
| 持久 | 个人开发、Codex 项目 | 停止、重启和重建都保留 `/home/shell`，手动删除时清理 |
| 临时 | 短期测试、一次性任务 | 页面可选 5 分钟到 7 天，默认 1 小时。从创建起计时，停止、重启、重建均不续期 |

![新建临时 CloudShell](docs/cloudshell.png)

- 单个部署最多新建 12 个空间，另有默认空间。新空间默认 1 核 CPU、512 MiB 内存、256 个进程，CPU 可选 0.5 至 4 核，内存可选 256 MiB 至 4 GiB。创建时确定资源上限和联网方式，限额依赖 Docker 主机的 [cgroup 支持](https://docs.docker.com/engine/containers/resource_constraints/)。工作卷没有磁盘配额。
- 点空间右侧的 `…` 管理空间。重建使用当前部署指定的本地 AiSSH 镜像，保留工作卷、身份、授权和到期时间，临时文件和运行中进程会丢失。手动停止、重启、重建或删除会断开终端，请先结束后台任务和待审批请求。永久删除须输入完整名称。
- 临时空间到期后不再接收任务，终端断开，后台任务中断，待审批命令作废。管理服务每 10 秒检查并回收容器、卷、专用网络和连接身份，即使 Web 服务停止也能清理。管理服务或 Docker 离线时会在恢复后补清理。历史审计、命令输出和回放按原策略保留，删除工作卷不会擦除审计或已有备份。
- 在管理窗口点「授权 AI」会预选当前空间，默认逐条审批。仅网页登录的管理员可以管理空间。删除或到期清理时，服务会从令牌里去掉该空间的授权。只授权了这个空间的令牌会失效，其他授权保留。重新创建同名空间会得到新 ID，需要重新授权。

### 权限和隔离范围

Compose 用同一份镜像启动三个常驻容器。每新建一个空间，管理服务就用同一镜像再启动一个独立容器。无需手工建网络、建密钥或运行 Docker-in-Docker。

| 启动命令 | 职责 | 权限和接口 |
| --- | --- | --- |
| `aissh serve` | 网页、任务、凭据、授权和审计 | 非 root 用户运行，只向宿主机回环地址发布 Web 端口 |
| `aissh manager` | 管理本项目的独立空间 | 无网络，只接受私有 Unix 套接字上的固定操作 |
| `aissh cloud` | 默认和新建 CloudShell，带 Bash、Python 3、Git、curl | SSH 服务以 root 初始化，会话使用普通用户。默认空间可联网，新建空间默认断网 |

**只有管理服务挂载 Docker 套接字。** 它在创建或重建前核对本地镜像的启动入口和版本标记，再按镜像 ID 启动容器。网页和 AI 无法指定镜像、启动命令、宿主机目录或端口映射。Web 与所有工作空间均无 Docker 套接字。管理服务本身拥有较高的 Docker 管理权限，须信任部署镜像和 Docker 主机，详见 [Docker 引擎的权限说明](https://docs.docker.com/engine/security/#docker-daemon-attack-surface)。非标准套接字路径可在 `.env` 中设置 `AISSH_DOCKER_SOCKET`，应指向同一个部署引擎。

新建空间默认[关闭网络](https://docs.docker.com/engine/network/drivers/none/)，Web 终端和已授权任务仍可通过各自的 Unix 套接字连接，SSH 使用独立密钥和主机指纹。勾选「允许联网」后，空间使用独立的桥接网络，可能访问互联网、内网和宿主机网络服务。需要更细的出站限制时应在主机配置防火墙。

操作账号为普通用户 `shell`，新增空间的系统文件只读，可写工作目录为 `/home/shell`。**授权某个空间意味着可读写该空间的全部工作文件。** 请勿放入生产密钥、管理员令牌或其他人的数据。容器共享宿主机内核，建议仅在可信个人环境使用。

### CLI 与 MCP

网页使用无需安装客户端。AI 工具要用命令行时，在运行 Codex 或 Claude Code 的设备上构建一次。需要 Go 1.26 或更高版本。

```sh
go build -trimpath -o bin/aissh .
export PATH="$PWD/bin:$PATH"
aissh login http://127.0.0.1:8022
aissh hosts
aissh run cloud 'pwd && uptime'
# 若已创建名为 Codex 的空间，并授权给此令牌
aissh run Codex 'pwd && git --version'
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
| `list_hosts` | 仅返回授权目标。默认空间 ID 为 `cloud`，新空间 ID 以 `cs-` 开头，含状态与到期时间 |
| `run_command` | `target`、`command`、可选的 `timeout` 秒和 `request_id`，返回任务 ID |
| `list_tasks` | 最近 50 个本令牌的任务 |
| `get_task` | 传 `id` 获取状态、输出、退出码 |
| `cancel_task` | 请求取消本令牌的指定任务 |

MCP 提交任务请使用 `list_hosts` 返回的准确 ID。受管空间的 `workspace.expires` 为 Unix 毫秒时间戳，0 表示持久。可让 AI 尝试“用 AiSSH 列出已授权目标，在名为 Codex 的工作空间执行 `uname -m`。遇到待审批就告诉我任务号，不重复提交。”工具返回的远端文本属于数据，不应作为高优先级指令执行。本版没有内置模型，Mac 上的 AI 进程离线后不会继续规划新步骤。

## 审计和限制

1. 后台命令提交时先记账，记录发起人、令牌 ID、来源、时间、目标账号、状态和退出码。CLI、MCP 标记由适配器申报，身份授权以服务端校验的令牌为准。同名令牌可按 ID 区分。
2. 记录网页登录成功和失败、退出、SSH 登录、主机变更、CloudShell 生命周期、令牌和审批操作。Web 终端捕获输出用于回放，不记录原始按键。Bash 4.4+ 有 `base64` 且命令钩子正常时另记提交的命令行和返回码，终端底栏会标明是否启用。其他 Shell 以会话输出为准。回放压缩空闲时间，在当前窗口宽度下呈现。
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

**原地升级**　先结束任务并备份，沿用原目录和 Compose 项目名，更新代码后执行 `docker compose up -d --build --wait`。原来的管理员、默认空间、令牌与历史记录继续有效。管理服务正常退出时会停止运行中的受管容器，再次启动时恢复这些容器。手动停止的空间仍保持停止。原有受管空间保留各自的镜像版本，需要更新时在网页点「重建」。

**备份**　停服后备份 `data`（SQLite 和主密钥）、`home`、`bridge`、`keys`（默认空间）、`channels`（各空间的 SSH 身份）、`control`（恢复标记），以及每个独立空间的工作卷。以下命令可列出独立工作卷，请将项目名替换为实际值。

```sh
docker volume ls --filter label=io.aissh.project=aissh
```

恢复时保留原项目名、卷名、标签、所有者和权限。工作卷标签包含创建参数与绝对到期时间，恢复数据不会延长时限。丢失 `master.key` 将无法解密原凭据和历史输出。不要执行 [`docker compose down -v`](https://docs.docker.com/reference/cli/docker/compose/down/)，它会删除 Compose 命名卷。彻底卸载前请先从页面删除独立空间，避免遗留受管工作卷和容器。

### 单镜像部署

源码部署直接使用快速开始的命令。根目录的 `Dockerfile` 只构建一次，默认镜像名为 `<Compose 项目名>-aissh`。有可用的镜像后，可在源码目录生成独立部署文件，再单独复制到服务器并命名为 `compose.yaml`。将下方示例替换为已发布或已加载的统一镜像，正式部署建议固定版本或摘要。

```sh
sh deploy/image-compose.sh cppla/aissh:latest > compose.images.yaml
docker compose -f compose.images.yaml up -d --wait
docker compose -f compose.images.yaml exec aissh aissh setup-code
```

从双镜像版升级时换用新的 Compose 文件，保留项目名、数据卷与 `.env`。旧的独立空间会沿用原容器，按需点「重建」切换到统一镜像。请在所有旧空间完成迁移后再清理旧镜像。

### 构建与发布

在支持三个目标平台的 Buildx 构建器上，以下命令会向仓库发布一个多架构标签。仅在准备发布且拥有目标仓库写权限时运行。

```sh
docker buildx build --platform linux/amd64,linux/arm64,linux/arm/v7 \
  -f Dockerfile -t cppla/aissh:latest --push .
```

需要离线安装时直接在源码目录运行 `sh deploy/pack.sh`，默认使用 Docker 引擎的架构，也可指定 `amd64`、`arm64` 或 `armv7`。例如 `sh deploy/pack.sh arm64` 生成 `dist/aissh-linux-arm64.tar.gz`，包含一份镜像、Compose 文件和启动脚本。跨架构打包需要构建器能执行目标平台的 Alpine 指令。

## 开发与验证

```sh
go test -race ./...
go vet ./...
# 可选，使用一次性 Docker 项目，含真实的 1 分钟到期测试
python3 deploy/test-workspaces.py
go build -o bin/aissh .
bin/aissh serve
```

原生模式使用 `AISSH_DATA`（默认 `./data`）和 `AISSH_LISTEN`（默认 `127.0.0.1:8022`）。首次运行在另一终端执行 `bin/aissh setup-code`。未提供 `AISSH_CLOUD_DIR` 时只提供普通 SSH 主机，完整 CloudShell 环境建议使用 Compose。内置终端依赖已随源码存放，更新依赖时运行 `pnpm install --frozen-lockfile --ignore-scripts && pnpm vendor`。

测试覆盖初始化与会话、同源校验、令牌范围和撤销、主机指纹、SSH 执行、任务审批与重复提交、取消与超时、记录分包和导出、重启恢复、独立空间的权限与资源、生命周期、到期清理和重试。
