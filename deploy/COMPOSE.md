# 可选的 Compose 部署

已有 Compose 数据卷或需要每个 CloudShell 单独运行容器时，使用此部署方式。全新个人部署可直接使用 [单容器 HTTPS 启动命令](../README.md#快速开始)。两个模式的目录和工作空间身份格式不同，不会自动迁移数据。以下命令在 AiSSH 仓库根目录执行。

## 快速开始

在运行 **Docker Engine 26+ 和支持 `up --wait` 的 Docker Compose 插件** 的 Linux 主机或 Mac Docker Desktop 上进入项目目录。每个工作空间只挂载自己的通道子目录，需要 [Engine API 1.45](https://docs.docker.com/reference/api/engine/version-history/#v145-api-changes)。首次构建需要联网，前端资源已随源码提供。

部署包含一个可以访问本机 Docker 引擎的管理服务。请使用自己管理的 Docker 主机，先了解[权限和隔离范围](#权限和隔离范围)。

```sh
docker compose up -d --build --wait
docker compose exec aissh aissh setup-code
```

打开 [本机工作台](http://127.0.0.1:8022/)，粘贴第二条命令输出的一次性初始化码，设置至少 12 位的管理员密码。初始化成功后服务会删除该码。没有默认账号密码，无公开注册。管理员为固定单用户，网页登录有效期 12 小时。

整套服务只需一个镜像。已有对应架构的[离线包](OFFLINE.md)时，在解压出的 `aissh` 目录执行 `sh start.sh` 即可。已有镜像标签时可使用[单镜像部署](#单镜像部署)。

### 部署到自己的 Linux 服务器

**需要 Mac 关机后任务继续跑时，把整套 Compose 服务部署在常开的服务器上。** 如果 Docker Desktop 运行在 Mac 上，Mac 关机就会停止服务。AiSSH 主机要能够访问受管主机的 SSH 端口。

默认只向部署主机的 `127.0.0.1:8022` 发布 Web 服务。首次使用建议保留这个设置。部署完成后，在 Mac 建立 SSH 本地转发，替换自己的登录名和服务器地址。

```sh
ssh -N -L 127.0.0.1:18022:127.0.0.1:8022 user@server
```

用浏览器打开 [转发后的工作台](http://127.0.0.1:18022/)，CLI 登录时也使用该地址。关闭转发会断开交互终端，已经提交的后台任务会继续。需要域名时见 [HTTPS 部署](#https-部署)。

## 权限和隔离范围

Compose 用同一份镜像启动三个常驻容器。每新建一个空间，管理服务就用同一镜像再启动一个独立容器。无需手工建网络、建密钥或运行 Docker-in-Docker。

| 启动命令 | 职责 | 权限和接口 |
| --- | --- | --- |
| `aissh serve` | 网页、任务、凭据、授权和审计 | 非 root 用户运行，只向宿主机回环地址发布 Web 端口 |
| `aissh manager` | 管理本项目的独立空间 | 无网络，只接受私有 Unix 套接字上的固定操作 |
| `aissh cloud` | 默认和新建 CloudShell，带 Bash、Python 3、Git、curl | SSH 服务以 root 初始化，会话使用普通用户。默认空间可联网，新建空间默认断网 |

**只有管理服务挂载 Docker 套接字。** 它在创建或重建前核对本地镜像的启动入口和版本标记，再按镜像 ID 启动容器。网页和 AI 无法指定镜像、启动命令、宿主机目录或端口映射。Web 与所有工作空间均无 Docker 套接字。管理服务本身拥有较高的 Docker 管理权限，须信任部署镜像和 Docker 主机，详见 [Docker 引擎的权限说明](https://docs.docker.com/engine/security/#docker-daemon-attack-surface)。非标准套接字路径可在 `.env` 中设置 `AISSH_DOCKER_SOCKET`，应指向同一个部署引擎。

新建空间默认[关闭网络](https://docs.docker.com/engine/network/drivers/none/)，Web 终端和已授权任务仍可通过各自的 Unix 套接字连接，SSH 使用独立密钥和主机指纹。勾选「允许联网」后，空间使用独立的桥接网络，可能访问互联网、内网和宿主机网络服务。需要更细的出站限制时应在主机配置防火墙。

操作账号为普通用户 `shell`，新增空间的系统文件只读，可写工作目录为 `/home/shell`。**授权某个空间意味着可读写该空间的全部工作文件。** 请勿放入生产密钥、管理员令牌或其他人的数据。容器共享宿主机内核，建议仅在可信个人环境使用。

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

Web 服务的运行日志和按日审计文件位于 `data` 卷的 `logs/` 目录。

```sh
docker compose ps
docker compose logs --tail=60
docker compose stop
docker compose start
```

**原地升级**　先处理待审批请求、结束任务、停服并备份，保留原目录、项目名、`.env` 和数据卷。源码部署更新代码后执行 `docker compose up -d --build --wait`。原有管理员和令牌继续有效，重新登录时沿用原密码。历史记录[按设置的期限清理](../README.md#历史记录保留期限)，首次启用时默认保留 5 年。管理服务正常退出时会停止运行中的受管容器，再次启动时恢复这些容器。手动停止的空间仍保持停止。

**从 Alpine 升级到 Debian 13**　请同步更新 `compose.yaml`，新版配置为默认空间的 `sshd` 增加了交互登录所需的 `AUDIT_WRITE`。默认空间随服务升级。已有独立空间需在网页逐个点「重建」才会切换镜像。重建会断开会话，保留 `/home/shell`（UID 1000）、SSH 身份和原到期时间。切换后可在终端用 `cat /etc/os-release` 核对版本。依赖 musl 的程序可能需要重新安装，旧 Python 虚拟环境也可能需要重建。

**备份**　停服后备份 `data`（SQLite 和主密钥）、`home`、`bridge`、`keys`（默认空间）、`channels`（各空间的 SSH 身份）、`control`（恢复标记），以及每个独立空间的工作卷。请保存原项目名、部署文件和 `.env`。`docker compose config --volumes` 只显示逻辑名，例如 `data`。以下命令分别列出实际的 Compose 卷和独立工作卷，请将项目名 `aissh` 替换为实际值。

```sh
docker volume ls --filter label=com.docker.compose.project=aissh
docker volume ls --filter label=io.aissh.project=aissh
```

**恢复**　保留原项目名、卷名、标签、所有者和权限。`data` 卷中的 `aissh.db`、SQLite 辅助文件、`master.key` 和 `logs/` 应来自同一次停服备份。丢失 `master.key` 将无法解密原凭据和历史输出。工作卷标签包含创建参数与绝对到期时间，恢复数据不会延长时限。

恢复后用原管理员登录，按已知任务编号核对输出和退出码，并检查持久空间中的文件。若出现首次初始化页面，请先停服核对项目名和数据卷。若启动时提示无法识别数据库或校验失败，请保留现有卷，核对备份来源和完整性。

迁移到新主机时，单独恢复卷不会带回独立空间的容器。若显示「空间缺失」，先核对工作卷、标签和 `channels` 中的身份文件，再从空间旁的 `…` 选择「重建」。重建会沿用工作卷并启动空间，原先停用的空间可再手动停止。

不要执行 [`docker compose down -v`](https://docs.docker.com/reference/cli/docker/compose/down/)，它会删除 Compose 命名卷。彻底卸载前请先从页面删除独立空间，避免遗留受管工作卷和容器。

### 单镜像部署

源码部署直接使用快速开始的命令。根目录的 `Dockerfile` 只构建一次，默认镜像名为 `<Compose 项目名>-aissh`。使用现成镜像时，在源码目录执行第一行生成 `compose.images.yaml`，将它复制到服务器的部署目录，再在那里执行后续命令。维护此部署时也要加上 `-f compose.images.yaml`。在初始化页的 Docker Compose 一栏选择「镜像」，即可复制带文件名的命令。将示例镜像换成实际标签，正式部署建议固定版本或摘要。

```sh
sh deploy/image-compose.sh cppla/aissh:latest > compose.images.yaml
# 使用仓库镜像时先拉取，本机已构建或加载目标镜像时跳过下一行
docker compose -f compose.images.yaml pull
docker compose -f compose.images.yaml up -d --pull never --wait
docker compose -f compose.images.yaml exec aissh aissh version
docker compose -f compose.images.yaml exec aissh aissh setup-code
```

从双镜像版或旧版统一镜像升级时，用新版脚本重新生成部署文件，按[原地升级说明](#维护和备份)保留原项目和数据。已初始化的实例无需再次获取初始化码。请在所有旧空间完成迁移后再清理旧镜像。
