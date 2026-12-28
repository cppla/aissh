# AiSSH

自托管的个人 Web SSH 工作台。浏览器里连接多台主机，按项目创建持久或临时 CloudShell。Codex、Claude Code 通过同一个 CLI 或 MCP 提交后台任务。你可以在网页审批、查看结果，按主机回顾人工操作和令牌调用，回放会话或复用命令。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/workspace-dark.png">
  <img alt="AiSSH 工作台" src="docs/workspace.png">
</picture>

## 快速开始

一个镜像，一条 `docker run`。在常开的 Linux Docker 服务器上运行，Mac 关机后，服务器已接收的后台任务仍会继续。默认入口自带 HTTPS 和多个 CloudShell。无需 Compose、反向代理、特权容器或 Docker 套接字。

**首次部署**　主机需启用 [Landlock](https://docs.kernel.org/userspace-api/landlock.html) 和 [seccomp](https://docs.docker.com/engine/security/seccomp/)，推荐使用仍受支持的 Linux 6.1 或更新内核。启动时自动验证，检查失败时拒绝运行。已有 Compose 数据卷请看 [兼容部署与升级](deploy/COMPOSE.md)，单容器版不会自动导入旧卷。

### 1. 构建镜像

在 `aissh` 仓库根目录执行。已有本版镜像可跳到[准备 SSL 证书](#2-准备-ssl-证书)。

**仅在本机部署**　构建服务器当前架构的镜像，直接加载到本机 Docker。

```bash
docker buildx build --load -f Dockerfile -t cppla/aissh:latest .
```

**跨平台编译并发布**　一次构建 `linux/amd64`、`linux/arm64` 和 `linux/arm/v7`。需要支持这三个平台的 [Buildx 构建器](https://docs.docker.com/build/building/multi-platform/)。请先用有目标仓库写权限的账号登录 Docker Hub。发布到自己的仓库时，替换下方及启动命令中的 `cppla/aissh`。

```bash
docker buildx build \
  --platform linux/amd64,linux/arm64,linux/arm/v7 \
  -f Dockerfile \
  -t cppla/aissh:latest \
  --push .
```

[`--push` 会更新远端镜像标签](https://docs.docker.com/reference/cli/docker/buildx/build/#push)。在部署服务器上执行 `docker pull cppla/aissh:latest` 获取已发布的版本，尤其是本地已有旧镜像时。

### 2. 准备 SSL 证书

将完整证书链和对应的未加密私钥放在宿主机 **`/data/aissh/ssl/`** 下，目录会以只读方式挂载到容器的 `/ssl`。

| 宿主机文件示例 | 内容 |
| --- | --- |
| `/data/aissh/ssl/example.pem` | PEM 格式的服务器证书及中间证书链 |
| `/data/aissh/ssl/example.key` | 与证书配对的私钥，建议权限 `600` |

**访问域名必须与 SSL 证书匹配。** 例如访问 `https://ssh.example.com:8444`，证书的[使用者可选名称（SAN）](https://pkg.go.dev/crypto/x509#Certificate.VerifyHostname)应包含 `ssh.example.com` 或能覆盖它的 `*.example.com`。端口不参与证书域名校验。证书过期、域名不符或私钥不匹配时服务会拒绝启动。

文件名无需等于域名。目录中只有一对同名的 `.pem` 和 `.key` 普通文件时自动识别。若文件名不同或有多套证书，请在启动命令中加上 `-e AISSH_TLS_CERT=/ssl/fullchain.pem -e AISSH_TLS_KEY=/ssl/privkey.pem`，按实际文件名修改。即使显式指定路径，两个文件也必须直接位于 `/ssl` 下。若证书工具生成的是符号链接，请将链接指向的实际文件复制到挂载目录。每次续期后同步更新挂载目录中的证书与私钥，并执行 `docker restart aissh`。

### 3. 启动容器

将 `ssh.example.com` 换成证书覆盖的实际域名。**`我的密码` 是占位符，必须替换成至少 12 个字符的强密码。** 使用下列命令时只需放行宿主机 TCP 端口 `8444`，建议限制访问来源。

```bash
docker run -d \
  --name=aissh \
  --hostname=aissh \
  --restart=always \
  --read-only \
  --security-opt=no-new-privileges:true \
  --tmpfs /run:rw,noexec,nosuid,nodev,size=128m,mode=755 \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=32m,mode=1777 \
  -p 8444:80 \
  -e TZ=Asia/Shanghai \
  -e USER=root \
  -e PASSWORD='我的密码' \
  -e AISSH_ORIGIN=https://ssh.example.com:8444 \
  -v /data/aissh/config:/config \
  -v /data/aissh/ssl:/ssl:ro \
  cppla/aissh:latest
```

打开 **`https://ssh.example.com:8444`**，使用 `USER` 和 `PASSWORD` 登录。`8444:80` 将宿主机 `8444` 映射到容器内提供 **HTTPS** 的 `80`。`AISSH_ORIGIN` 须与浏览器使用的协议、域名和外部端口一致，不含路径。旧部署仍可使用容器端口 `8443`。启动异常时运行 `docker logs --tail=50 aissh` 查看原因。

### 管理员登录

- `USER` 和 `PASSWORD` 仅用于单容器首次初始化。账号区分大小写，允许 1 至 64 个字母、数字或下划线，首字符后还可使用 `.`、`-` 和 `@`。密码至少 **12 个字符**，最多 256 字节，不能全为空白或包含回车、换行。首次部署只传一个变量或传入无效值都会阻止启动。
- `root` 是示例 Web 管理员名称。CloudShell 仍以普通用户运行，CLI 和 MCP 仍需单独授权的令牌。管理员密码按 Argon2id 加盐存储。
- **已有账号优先**。在网页修改密码后，重启或重建会沿用数据库中的账号和密码。首次登录后即可在下次重建时移除这两项环境变量。已完成旧版初始化的实例继续使用原密码登录。
- 命令行中的密码可能留在终端历史里。[Docker 会把环境变量保留在容器配置中](https://docs.docker.com/engine/cli/proxy/#configure-the-docker-client)。不想在 Docker 配置中保存密码时，首次部署同时省略 `USER` 和 `PASSWORD`，执行 `docker exec aissh aissh setup-code` 获取一次性初始化码，再去网页设置密码。两种方式都没有默认密码或公开注册。
- 未使用的完整初始化码在重启后仍有效。首次写入中断导致文件为空或不完整时，重启后重新执行 `docker exec aissh aissh setup-code` 获取新码。管理员已创建后，重启不会重置密码。

## 持久数据和备份

`/data/aissh/config` 是 AiSSH 专用目录，启动时会设置子目录的所有者和权限。所有需保留的服务数据都在一个宿主机挂载中。证书目录单独只读挂载。单容器模式不会创建额外的 Docker 命名卷。

**Mac 本地试用**　如果 Docker Desktop 把 Mac 目录挂载为 `fakeowner`，网页可以登录，但 CloudShell 可能报 `Permission denied`。首次试用时可将数据挂载改为 `-v aissh-config:/config`，证书继续只读挂载。数据保存在 Docker 的 Linux 卷中，重建时复用同名卷。已有实例先停机并完整迁移数据，直接换成空卷会进入首次初始化。Linux 服务器继续用上面的宿主机目录。

| 宿主机路径 | 保留内容 |
| --- | --- |
| `/data/aissh/config/data/` | `aissh.db` 及 SQLite 辅助文件、`master.key`、管理员设置、主机与加密 SSH 凭据、令牌授权、登录和操作记录、任务输出、终端回放 |
| `/data/aissh/config/logs/audit-YYYY-MM-DD.jsonl` | 按服务时区分日追加的登录、SSH、主机、命令、任务状态、退出码和管理操作 |
| `/data/aissh/config/logs/aissh.log` | Web 服务运行日志 |
| `/data/aissh/config/private/` | 管理服务和本地 SSH 错误日志 `manager.log`、各空间的身份密钥、用户分配、运行状态和到期时间 |
| `/data/aissh/config/workspaces/cloud/` | 默认 CloudShell 主目录 |
| `/data/aissh/config/workspaces/cs-*/` | 每个新空间各自的主目录，临时空间到期后自动删除 |
| `/data/aissh/ssl/` | 已有证书链与私钥 |

在宿主机查看最近 20 条包含命令的状态变化。同一命令可以出现多次。

```sh
grep -h '"command":' /data/aissh/config/logs/audit-*.jsonl | tail -20
```

`host` 保存当时的主机名、SSH 账号和地址，工作空间记录名称和唯一 ID。`target` 用于按目标关联，`id` 关联同一条命令的多次状态变化，`parent` 关联终端或父任务。审计事件和待写队列在同一个 SQLite 事务中提交。写入中断后，AiSSH 会核对当天文件的末尾，跳过已写入且内容一致的记录，续写未完成的行。重启和恢复时请沿用原服务时区，避免未确认的记录重复写入或留下半行。合并同一段连续历史时，先按 `seq` 找出重复项，再核对整行内容。回退到旧备份后，新记录可能复用回退前的序号，请分开保存两段历史。文件不包含原始输出、终端回放或凭据字段。命令文本会遮盖部分常见敏感字段，仍请避免在命令行中放入秘密。

**短时写入故障**　运行中的后台任务约每两秒保存一次有变化的输出。进度写入失败时，SSH 执行继续，AiSSH 会重试保存最新进度。命令结束后如果数据库仍然不可写，AiSSH 会在内存中暂存执行结果，只重试写入，不会重新执行命令。所有待写结果共用 8 MiB 的加密输出缓存。放不下的新输出会标注不完整，仍会重试保存状态、结束时间和退出码，并保留已写入的部分输出。如果恢复写入前服务退出，内存中的结果会丢失，重启后尚未落盘的执行结果会显示为中断。

### 单容器备份与恢复

以下示例适用于上面的 Linux 宿主机目录挂载。使用有权保留数字 UID、GID 和文件权限的账号。Mac 使用命名卷时请单独备份整个 `aissh-config` 卷及证书目录。Compose 部署请按[卷备份说明](deploy/COMPOSE.md#维护和备份)操作。

**备份前**　关闭交互终端，等后台任务结束并确认结果已保存。记下一个已完成的任务编号和退出码，便于恢复后核对。若日志仍提示执行结果未保存，先恢复数据库写入并等待重试成功。按日审计文件和网页导出都不能替代完整备份。

```sh
(
  set -eu
  umask 077
  test -s /data/aissh/config/data/aissh.db
  dest=$(mktemp -d /data/aissh-backup.XXXXXXXX)
  docker stop aissh
  tar --numeric-owner -cpf "$dest/aissh.tar" -C /data aissh
  tar -tf "$dest/aissh.tar" >/dev/null
  printf '备份文件 %s/aissh.tar\n' "$dest"
  # 仅日常备份后启动原容器，升级或切换实例时跳过下一行
  docker start aissh
)
```

归档或检查失败时，示例会停在出错步骤。排除故障后可用 `docker start aissh` 恢复原服务。备份含数据库、主密钥、空间文件和证书私钥，请移至受保护的存储。

**恢复目录初检**　将下面的归档路径替换为实际值，只解压到新目录。下列命令只检查关键文件非空、目录存在，恢复结果还需在启动后核对。数据库、SQLite 辅助文件、`master.key` 和空间身份必须来自同一次备份。不要将旧文件覆盖到正在使用的目录中。

```sh
(
  set -eu
  umask 077
  dest=$(mktemp -d /data/aissh-restore.XXXXXXXX)
  tar --numeric-owner -xpf /data/aissh-backup.XXXXXXXX/aissh.tar -C "$dest"
  root="$dest/aissh"
  test -s "$root/config/data/aissh.db"
  test -s "$root/config/data/master.key"
  test -s "$root/config/private/cloud/state.json"
  test -d "$root/config/workspaces/cloud"
  test -d "$root/ssl"
  printf '恢复目录 %s\n' "$root"
)
```

**切换与验证**　保留原数据，停止旧实例并确保它不会自动重启。若保留原容器，请给新容器使用未占用的名称，例如 `--name=aissh-restored`。按[启动命令](#3-启动容器)重建容器，将两处挂载的宿主机路径改为恢复目录下的 `config` 和 `ssl`，沿用原时区。请勿让多个实例共用同一数据目录。

重新登录后，在审计页按 `#编号` 核对任务、退出码和输出，再检查持久空间中的文件。若已有实例意外进入首次初始化，先停服核对挂载。若提示数据库缺失、无法识别或校验失败，请保留现场并恢复同一份完整备份。首次安装在核心表建好前中断也可能触发此提示，确认是全新安装且没有需要保留的数据后，可改挂新的空目录重新初始化。

未完成的命令不会自动重放。交互连接、运行中的进程和内存会话不会随容器迁移，临时空间仍按原到期时间清理。

### 单容器升级

1. 先构建或拉取目标镜像，记下当前挂载、时区、访问域名和端口。按[备份步骤](#单容器备份与恢复)停服并确认备份可读，跳过最后的 `docker start aissh`。
2. 保留已停止的旧容器时，执行 `docker update --restart=no aissh && docker rename aissh aissh-old`，避免旧容器自动重启并释放名称。若 `aissh-old` 已占用，请换一个空闲名称。
3. 使用[启动命令](#3-启动容器)和原挂载重建，已有管理员可省略 `USER` 和 `PASSWORD`。执行 `docker exec aissh aissh version` 核对版本，再登录检查已知任务和工作文件。不要同时启动共用数据目录的旧容器。

## 使用

- **终端**　默认进入 CloudShell。左侧添加主机，支持分组、端口、密码、私钥与私钥口令。通过服务器控制台或其他可信渠道核对首次显示的 SHA256 主机指纹后再点信任。后续指纹变化会中止连接。主机地址和关联账号固定，替换机器时重新添加并重新授权。如果另一页面已修改或移除同一台主机，旧页面会停止保存或删除。请保留所需草稿，重新打开主机并核对最新信息。升级后请刷新已打开的页面，以启用这项检查。
- **移除主机**　先关闭该主机的终端，处理待审批和运行中的任务。新版网页删除主机时会一并移除相关 AI 授权。只授权该主机的令牌失效，多目标令牌继续用于其他目标。管理员仍可在审计页查看历史记录。旧版页面或直接调用管理接口时，需在删除请求中明确传入 `{"revokeGrants":true}` 才会同时移除授权。
- **会话延迟**　当前可见的远程终端每 5 秒测一次 AiSSH 服务端到 SSH 主机的往返延迟。底栏显示毫秒数，`—` 表示暂时测不到，连接状态请看「已连接」或「已断开」。CloudShell 不显示延迟。
- **快速连接**　按 `⌘ K` 或 `Ctrl K` 搜索名称、地址、用户和分组。完整名称优先匹配，也可以粘贴完整的目标 ID。若有多个精确匹配，或选中的目标已移除，请重新选择后再回车。
- **切换终端**　点击侧栏切换现有连接，用标签栏的 `+` 再开同一主机的终端。手机上或标签排不下时，点击标签栏的会话序号切换终端。查看操作历史期间，如果原终端被关闭，返回后请先选中要操作的终端再输入。
- **外观**　默认跟随系统。点月亮切到黑暗模式，点太阳切到明亮模式。切回系统当前的配色后，自动恢复跟随。已打开的终端和回放会同步换色。
- **账户与设置**　点头像可调整终端字号、修改密码或退出登录。
- **后台执行**　为长任务新开独立 SSH 会话，从远端账号的初始工作目录运行。用 `cd /path && …` 明确路径。点导航中的待审批数字只看待审批任务，点「任务」查看全部。任务详情显示输出、耗时、发起方、目标和退出码，命令和输出可分别复制。打开失败任务时直接定位到日志末尾。加载更多后，已显示的待审批和执行中任务仍会更新状态。默认超时 15 分钟，最长 24 小时，最多并行执行 8 个任务。
- **审计**　在任务页或审计页输入 `#123` 可精确查找对应编号。审计页还可按命令片段、来源 IP、目标 ID 或令牌 ID 搜索。短语须在同一个字段中连续出现，搜索会忽略大小写。点击记录查看详情和关联会话。交互命令可以转为后台任务，确认后才执行。
- **操作历史**　只有网页登录的管理员能查看和导出。点主机或 CloudShell 右侧的历史图标，也可从审计或任务详情中点「操作历史」。记录按日期分组，可按发起方、类型和状态筛选。「全部命令」包括后台任务和已记录的交互命令。进行中的记录会更新状态，点刷新可查看新增操作。
- **终端回放**　打开记录可直接查看已保存的输出。多帧回放支持暂停和拖动定位，选中进度条后可用左右方向键逐帧查看。回放会压缩长停顿，进度条显示播放时间。
- **导出记录**　在审计页或操作历史中，按当前筛选下载本次请求前的全部匹配事件（JSON Lines），按编号从大到小排列，每个事件一行。状态以开始读取时为准，下载途中完成的任务仍保留当时的状态。要查看同一事件的多次状态变化，请查阅宿主机的按日审计文件。文件包含时间、来源、目标、状态与命令摘要，不含原始输出和回放。导出时会按当前规则遮盖摘要、发起方名称、目标名称和消息中的常见敏感字段，不改写历史。服务端检测到下载中断时会停止读取，并将此次导出标记为中断。
- **AI 接入**　分别为每个工具创建有期限的专用令牌，每个令牌最多授权 200 个目标。目标超过 6 个时，可按名称、地址或分组搜索。切换搜索词会保留勾选，创建前可点「只看已选」核对范围。默认逐条审批，只有网页登录的管理员能批准。自动执行代表所选 SSH 账号的任意命令权限，请优先使用独立低权限账号。撤销令牌或系统清理到期令牌时，会拒绝其待审批和排队中的任务，释放队列并清除待执行的命令原文。该令牌无法再发起调用，已经开始执行的命令不会因此中止。
- **创建令牌时断网**　核对授权范围后点「重试原请求」。若已关闭弹窗，可在本页「AI 接入」点「核对原请求」。同一次请求只会创建一枚令牌。首次创建已成功时，重试会显示原令牌的 ID 和状态，密钥无法再次显示。若未保存密钥，先撤销原令牌再重新创建。待确认的申请只保留在当前标签页的内存中。刷新、关页或退出登录后，请先重新读取列表，核对已有令牌再申请。

<details>
<summary>查看单台主机的操作历史界面</summary>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/history-dark.png">
  <img alt="同一主机上按日期排列的管理员交互命令、AI 令牌任务和审批记录" src="docs/history.png">
</picture>

</details>

### 创建多个 CloudShell

在终端左侧「工作空间」旁点 **＋ 新建**，填写名称，选择保留方式，再点「创建并打开」。每个空间拥有独立用户、主目录、SSH 身份和 AI 授权。标签栏的 `+` 则用于在同一个空间里多开会话。默认空间 `cloud` 始终可用，主目录随挂载保留。

| 保留方式 | 适合用途 | 文件和到期行为 |
| --- | --- | --- |
| 持久 | 个人开发、Codex 项目 | 停止、重启和重建都保留 `$HOME`，手动删除时清理 |
| 临时 | 短期测试、一次性任务 | 页面可选 5 分钟到 7 天，默认 1 小时。从创建起计时，停止、重启、重建均不续期 |

![新建临时 CloudShell](docs/cloudshell.png)

- 默认空间外最多可新建 12 个空间。新空间默认断网，联网后可访问互联网和服务器可达的内网。默认空间可联网。
- 点空间旁的 `…` 可停止、启动、重启、重建、删除或授权 AI。只有运行中的空间可以重启。若另一窗口已停止空间，原重启确认会失效。需要恢复时，请选择「启动并打开」。
- 重启或重建时若网络中断，在原窗口点「重试原请求」。如果上次已成功，页面只核对结果，不会再次执行或自动重连。若原窗口已关闭，先到「审计」核对该空间的操作记录。重新打开确认窗口会发起一次新操作。
- 重建会结束该空间的进程，保留主目录、身份、授权和原到期时间。永久删除须输入完整名称。
- 临时空间到期会断开终端、中断任务、拒绝待审批命令、回收工作文件和授权。管理服务暂时不可用时，Web 服务仍会在到期检查时移除对应授权，稍后重试清理。服务离线期间到期的空间会在启动时补清理。历史审计、任务输出、回放和已有备份保留。
- 单容器模式下，新建空间时遇到断电或强停，重启后会继续完成已保存的创建请求，临时空间沿用原到期时间。已使用的空间缺失身份或工作目录时，请检查挂载并恢复完整备份。
- 只有网页登录的管理员可以管理空间。AI 默认逐条审批。删除空间会移除其令牌授权，只授权给该空间的令牌会失效。重新创建同名空间会得到新 ID。

### 在 CloudShell 使用 Debian

默认空间和新建空间都使用 **Debian 13（trixie）和 Bash**。打开终端就能使用 Git、OpenSSH、SCP、rsync、curl、wget、Python 3、Nano、Vim Tiny、less、tree、tar、zip 和 unzip。交互式 Bash 支持 Tab 补全。可以先试试这些命令。

```bash
cat /etc/os-release
cat /proc/cpuinfo
free -h
df -h
ps aux
top -bn1
```

- 直接运行 `top` 会定时刷新，按 `q` 退出。AI 或脚本建议使用 `top -b -n 1`。单容器中，`top`、`ps`、`ps aux`、`ps -ef` 仅列出当前空间的进程和程序名，省略命令参数。CPU、内存、负载和任务总数等汇总反映共享系统，`nproc` 可查看当前可用的逻辑核数。
- 默认空间可联网，新增空间默认断网。请在允许联网的空间试用 `ping -c 3 127.0.0.1`、`hostname -I`、`ifconfig`、`ip -br addr`、`ip -4 addr`、`ip -6 addr`、`ip route`、`dig +short`。`dig` 调用 `kdig`，支持常用查询。外部主机或网络可能禁止 ICMP。系统不需要额外授予原始套接字权限。
- 单容器通过只读查询提供常用的进程、磁盘和网络信息，只支持部分选项。`df -h .` 查看当前目录所在磁盘，`df -h "$TMPDIR"` 查看临时文件空间。进程目录、其他空间的连接详情、修改网络设置等操作仍受限制。需要完整的独立进程和网络视图时，可使用 [Compose 独立容器](deploy/COMPOSE.md)。
- 系统目录只读。把脚本、`~/.ssh/config` 和项目放在自己的主目录。Python 项目可用 `python3 -m venv ~/.venv` 创建环境，再执行 `source ~/.venv/bin/activate` 使用其中的 pip。

**从 Alpine 单容器版升级**　按[单容器升级](#单容器升级)操作。登录信息、历史记录、空间 ID 和工作文件保留，原有 `~/.bashrc` 不会被覆盖。依赖 Alpine、musl 或特定 Python 版本的可执行文件和虚拟环境可能需要在 Debian 中重建。使用 Compose 的旧空间请看[升级说明](deploy/COMPOSE.md)。

### 权限和隔离范围

单容器版适用于个人管理的可信环境。管理进程以 root 初始化，Web 服务使用 UID 10001，各空间使用不同的普通用户（UID 20000 至 20012）。管理接口和内部 SSH 均使用私有 Unix 套接字，只需发布 HTTPS 端口。SSH 仅允许对应空间的公钥登录，禁止端口转发。

空间共享内核和容器资源。每个会话在执行命令前应用文件访问和系统调用限制，工作文件放在自己的 `$HOME`，临时文件请使用 `$TMPDIR`。默认空间 `cloud` 使用 1 个逻辑核，单进程[虚拟地址空间上限](https://man7.org/linux/man-pages/man2/getrlimit.2.html)为 768 MiB。新增空间可选 1、2、4 个逻辑核，单进程上限为 256 MiB 至 4 GiB，默认 512 MiB。每个工作用户最多 128 个进程或线程。没有独立的容器内存、CPU 时间或磁盘配额。请监控磁盘占用，避免运行不受信任的多租户代码。

**授权某个空间意味着可以读写该空间的全部工作文件。** 不要把生产密钥、管理员令牌或其他人的数据放入工作空间。如需每个工作空间使用独立容器和 cgroup，可选用 [Compose 部署](deploy/COMPOSE.md#权限和隔离范围)。

### CLI 与 MCP

网页使用无需安装客户端。AI 工具要用命令行时，在运行 Codex 或 Claude Code 的设备上构建一次。需要 Go 1.26 或更高版本。

```sh
go build -trimpath -o bin/aissh .
export PATH="$PWD/bin:$PATH"
aissh login https://ssh.example.com:8444
aissh doctor
aissh hosts
aissh run cloud 'pwd && uptime'
# 若已创建名为 Codex 的空间，并授权给此令牌
aissh run Codex 'pwd && git --version'
aissh tasks
```

在 `login` 提示符中粘贴网页生成的令牌。远程部署请换成实际的 SSH 转发地址或 HTTPS 地址。配置默认保存在 `~/.config/aissh/profile.json`，权限为 `0600`，内容包含令牌明文。请避免同步、分享或提交此文件。可以指定 `AISSH_PROFILE` 隔离多个配置，也可同时设置 `AISSH_URL` 和 `AISSH_TOKEN`，服务 URL 和令牌须来自同一个配置来源。避免在对话、命令参数、项目配置里放令牌。

**连接自检**　`aissh doctor` 会显示当前工作台、本机和服务端版本、授权目标数、审批方式和令牌有效期。它只读当前令牌的信息，不连接 SSH、不提交命令。旧服务端不支持自检时，会读取授权目标列表验证令牌，并提示哪些信息无法确认。旧版可能更新令牌的上次使用时间。`aissh version` 无需登录即可查看本机版本。升级服务器后，在 Mac 上也要更新 `bin/aissh` 并重启正在使用它的 MCP 客户端。

**查找主机和任务**　例如对 AI 说「在新加坡分组里找到 web-01，查看最近失败的任务，只看日志」。搜索只列出授权范围内的结果，执行命令仍需明确指定目标。命令行可用中文状态或对应英文值。旧客户端移除主机后若仍保留历史授权，可用 `aissh tasks -target 原目标ID` 查找历史任务。

```sh
aissh hosts -group 新加坡 -q web
aissh tasks -target web-01 -state 失败
aissh tasks -state 待审批
aissh tasks -q '#123'
aissh run -timeout 120 -key example-001 cloud 'df -h'
aissh task 123
aissh task -tail 50 123
# 查询编号 123 之前的任务，每次最多 50 条
aissh tasks -before 123
aissh cancel 123
```

`run` 和 MCP 的 `run_command` 都返回 JSON 任务对象。自动执行最多等 3 秒，完成就返回输出和退出码，未完成则继续后台运行。用 `aissh task ID` 或 `get_task` 查同一任务。长任务可用 `-no-wait` 或 `no_wait: true` 立即拿到编号，执行超时不变。

`pending` 会立即返回 `review_url`。管理员打开链接并登录后可核对目标与完整命令，手动批准才会执行。链接只包含工作台地址和任务编号。

远端返回退出码时，`0` 表示成功，非零表示失败。如果 SSH 只报告终止信号或连接中断且没有退出码，任务会标为 `interrupted`，请核实远端状态再决定是否重新执行。任务输出为合并的 stdout 和 stderr。服务只允许令牌读取自身的任务。

**断线后先查任务**　提交结果不明确时，先用 `aissh tasks` 或 MCP 的 `list_tasks` 核对。若需要重试，保持令牌、目标、命令和超时不变，沿用原来的 `-key` 或 `request_id`。未指定标识时，客户端会在提交结果不明的错误提示中给出自动生成的值。已有任务将返回原编号。要重新执行，请换一个新值。

**取消任务**　`aissh cancel 123` 和 `cancel_task` 可对同一编号重复请求。返回 `canceling` 时，请用 `aissh task 123` 或 `get_task` 查看最终状态。返回 `canceled` 后仍需核实远端子进程是否退出。若 SSH 在确认执行请求前断线，任务会标为 `interrupted`，命令可能已执行，请先核实再重试。

用本地 stdio 接入 MCP，适合在 Mac 调用远程 AiSSH。按需执行对应的一行。若 AI 应用无法继承终端的 PATH，请把 `aissh` 换成绝对路径，例如 `/Users/you/aissh/bin/aissh`。

```sh
codex mcp add aissh -- aissh mcp
claude mcp add --transport stdio aissh -- aissh mcp
```

每个 AI 使用独立配置文件时，分别执行 `AISSH_PROFILE="$HOME/.config/aissh/codex.json" aissh login URL` 和另一个配置的登录命令，并在对应的 MCP 客户端环境中指定相同的 `AISSH_PROFILE` 绝对路径。不要在同一个默认配置上反复登录不同的令牌。配置方式参考 [Codex MCP](https://learn.chatgpt.com/docs/extend/mcp?surface=cli) 和 [Claude Code MCP](https://code.claude.com/docs/en/mcp)。

| MCP 工具 | 行为 |
| --- | --- |
| `list_hosts` | 仅返回授权目标。默认空间 ID 为 `cloud`，独立空间 ID 以 `cs-` 开头。`query` 搜索名称、地址、账号、分组或 ID，`group` 精确匹配分组。有 `next_offset` 时保留筛选条件并传给 `offset` |
| `run_command` | `target`、`command`、可选 `timeout` 秒、`request_id` 和 `no_wait`，返回任务编号及已有结果 |
| `list_tasks` | 仅本令牌的任务。可组合 `target`（目标 ID）、`state`（如 `failed`）、`query`（命令摘要、任务信息或 `#编号`）筛选。每页最多 50 条，保留筛选条件并把 `next_before` 传给 `before` 继续 |
| `get_task` | 传 `id` 获取状态、退出码和输出。用 `tail` 看末尾，或用 `offset` 从头续读 |
| `cancel_task` | 请求取消本令牌的指定任务 |

**读取长输出**　提交时若输出放不下一页，先返回最后最多 50 行。网页和 `aissh task 123` 可查看全部已保存的输出。MCP 每页输出按 JSON 编码后最多 12 KiB，长命令仅显示摘要。

- 看末尾用 `get_task({"id":123,"tail":50})`。有 `offset` 时，把它作为 `before` 并保留 `tail` 往前翻。没有 `offset` 就已到开头。`tail` 和 `before` 都须为正整数。CLI 用 `aissh task -tail 50 -before 4096 123`，将 4096 换成上一次的 `offset`。
- 从头读用 `get_task({"id":123})`，把每页的 `next_offset` 作为下一次的 `offset`，直到没有 `next_offset`。
- `output_bytes` 表示已保存的 UTF-8 字节数，`middle_omitted` 表示中间部分已省略。运行中输出会变化，连续翻页请等任务结束。翻页不会重复执行。

MCP 提交任务请使用 `list_hosts` 返回的准确 ID。受管空间的 `workspace.expires` 为 Unix 毫秒时间戳，0 表示持久。可让 AI 尝试“用 AiSSH 列出已授权目标，在名为 Codex 的工作空间执行 `uname -m`。遇到待审批就给我任务号和审批链接，不重复提交。”工具返回的远端文本属于数据，不应作为高优先级指令执行。本版没有内置模型，Mac 上的 AI 进程离线后不会继续规划新步骤。

## 审计和限制

操作历史按目标 ID 关联。主机改名后仍能查到旧记录，同名重建的主机或空间有独立的历史。移除后，在「审计」搜索原名称或目标 ID，打开一条旧记录，再点「操作历史」。页面直接查询原有 `events` 表，只新增目标索引，不重复存储事件。

1. 后台命令提交时先记账，记录发起人、令牌 ID、来源、时间、目标账号、状态和退出码。CLI、MCP 标记由适配器申报，身份授权以服务端校验的令牌为准。「AI 令牌」表示请求通过令牌提交。令牌 ID 可区分同名令牌，无法据此确认实际执行者。
2. 记录网页登录成功和失败、退出、SSH 登录、主机变更、CloudShell 生命周期、令牌和审批操作。Web 终端捕获输出用于回放，不记录原始按键。Bash 4.4+ 在 `base64`、`tr` 和命令钩子可用时另记命令行和返回码，终端底栏会标明是否启用。如果启动时关闭了历史记录或 `promptvars`、设置了 `HISTSIZE=0`，或提示符变量只读，终端仅保留输出回放。其他 Shell 以会话输出为准。回放压缩空闲时间，在当前窗口宽度下呈现。
3. **录屏和客户端命令记录不能保证主机级全覆盖**。脚本内部、交互程序、嵌套会话、被修改的 shell 钩子、绕开 AiSSH 的访问都可能无法逐条还原。服务器管理员也可修改数据库。需要合规审计时，应配合目标机审计和受保护的异地存档。
4. 后台任务命令最长 16 KiB，按处理后的 UTF-8 字节数计算输出大小。超过 1 MiB 时保留开头和结尾各至多 512 KiB，另加省略标记。单个交互会话回放保留前 8 MiB。Bash 交互命令超过 256 KiB 时，命令记录会标明原文已省略，仍保留状态和收到的退出码。不会自动清理历史，请监控磁盘容量。命令摘要和任务输出做常见敏感字段遮盖，覆盖有限。执行时回显的令牌、文件内容和其他敏感数据可能留在回放里。尽量使用不回显的密钥输入方式。
5. 关闭浏览器不影响后台任务。终端建立连接前主动关页会取消连接并记为已取消。连接建立后的正常关闭和网络意外断开会分别记录。未收到退出码的交互命令会标记为中断。取消、超时和连接丢失后，应在目标机核实远端子进程的状态。服务重启不会自动重放未完成的命令，异常中断的运行中或排队任务会标记为中断。当前版本采用单实例运行。
6. SSH 凭据、执行所需的命令原文、任务输出和录制数据用 AES-GCM 加密，管理员密码使用 Argon2id，令牌以哈希保存。主机信息和可搜索的审计字段以明文保存。加密密钥与数据库保存在同一数据目录，能读取整个卷的人可解密，请保护宿主机与备份。

## 离线部署

在可联网的构建机上进入源码目录，运行 `sh deploy/pack.sh`，默认使用 Docker 引擎的架构，也可指定 `amd64`、`arm64` 或 `armv7`。例如 `sh deploy/pack.sh arm64` 生成 `dist/aissh-linux-arm64.tar.gz`，包含一份镜像、Compose 文件和启动脚本。跨架构打包需要构建器能运行目标平台的 Debian 工具。

离线包采用 [Compose 部署](deploy/OFFLINE.md)，默认监听 `127.0.0.1:8022`。在目标主机解压后进入 `aissh` 目录，运行 `sh start.sh`。已有单容器实例请继续沿用原挂载和[单容器升级步骤](#单容器升级)。

## 开发与验证

```sh
go test -race ./...
go vet ./...
python3 -B deploy/test-offline.py  # 模拟 Docker CLI，验证离线打包和启动
# 可选，使用一次性 Docker 项目，含真实的 1 分钟到期测试
# 设置 AISSH_TEST_PTY 后也会通过 WebSocket 测试交互终端、top 和命令审计
go build -o bin/test-pty deploy/testdata/pty.go
export AISSH_TEST_PTY="$PWD/bin/test-pty"
python3 -B deploy/test-standalone.py
python3 -B deploy/test-workspaces.py
go build -o bin/aissh .
bin/aissh serve
```

原生模式使用 `AISSH_DATA`（默认 `./data`）和 `AISSH_LISTEN`（默认 `127.0.0.1:8022`）。首次运行在另一终端执行 `bin/aissh setup-code`。未提供 `AISSH_CLOUD_DIR` 时只提供普通 SSH 主机，完整 CloudShell 环境建议使用镜像默认入口。内置终端依赖已随源码存放。按锁文件同步资源时运行 `pnpm install --frozen-lockfile --ignore-scripts && pnpm vendor`。前端文件在编译时嵌入程序，资源更新后需重建二进制或镜像并重启服务。

**浏览器回归测试**　可选。需要 Node.js、可由项目加载的 `playwright` 包及对应浏览器。测试使用本机临时服务和演示账号，结束后自动清理。默认使用 Chromium，可将 `AISSH_TEST_ENGINE` 设为 `webkit` 或 `firefox`。

```sh
go test -tags=aissh_browser -run '^TestBrowserRecovery$' -count=1 -v .
```

测试覆盖初始化与会话、同源校验、令牌范围和撤销、主机指纹、SSH 执行、任务审批与重复提交、取消与超时、记录分包和导出、重启恢复、独立空间的权限与资源、生命周期、到期清理和重试。
