# AiSSH 离线部署

请按 Linux 主机架构选择 `amd64`、`arm64` 或 `armv7` 离线包，准备 Docker Engine 26+（支持 [API 1.45](https://docs.docker.com/reference/api/engine/)）和支持 `up --wait --pull never` 的 [Docker Compose 插件](https://docs.docker.com/compose/install/linux/)。包内只有一份 AiSSH 镜像，不含数据卷、账号、密码或服务器配置。Web、管理服务和每个 CloudShell 各自运行在独立容器里。

## 安装与升级

**同一台 Docker 主机安装第二套实例**　两个名为 `aissh` 的目录默认使用相同项目名，即使端口不同也会复用服务和数据卷。请在第二套实例首次启动前，在它的 `.env` 中设置独立的项目名和端口，例如 `COMPOSE_PROJECT_NAME=aissh2` 和 `AISSH_PORT=8023`，每行一项。升级原实例时务必沿用原项目名，原先通过 `-p` 指定的名称也要写入 `.env`。

1. 解压后进入 `aissh`，执行 `sh start.sh`。只绑定服务端 `127.0.0.1:8022`，如有冲突可在此目录的 `.env` 内设置 `AISSH_PORT=其他端口`。
2. 首次使用时在部署目录运行 `docker compose -f compose.yaml exec aissh aissh setup-code`，仅在本人终端读取一次性初始化码。
3. 在 Mac 建立 SSH 本地转发，例如 `ssh -N -L 127.0.0.1:18022:127.0.0.1:8022 user@server`，替换账号、服务器地址和对应端口。打开 [转发后的工作台](http://127.0.0.1:18022) 并设置至少 12 位的管理员密码。
4. 在「终端」左侧的「工作空间」点「＋ 新建」，选择持久或临时空间。标签栏的 `+` 可以在同一环境中多开终端。长任务请用「后台执行」，关闭网页后服务端继续运行。
5. 点空间旁的 `…` 可停止、启动、重启、重建、授权 AI 或永久删除。

启动脚本固定使用包内的 `compose.yaml`，仍读取同目录的 `.env`。如果旧部署通过 `COMPOSE_FILE` 或 `compose.override.yaml` 自定义过配置，请先核对原项目名、卷名和端口，脚本不会自动合并这些文件。已配置 `AISSH_ORIGIN` 时请从对应的 HTTPS 域名访问。

升级时保留原目录、项目名和 `.env`，停服并备份后用**同一个离线包**一并更新 `compose.yaml`、`images.tar` 和 `start.sh`，再执行 `sh start.sh`。从旧的双镜像部署升级也使用同样的步骤。启动脚本在导入前检查镜像标签和 `images.tar` 的 `cksum` 校验值。若提示文件不匹配，请重新解压这三个文件。每次打包都有独立的镜像标签，请保留各项目在用的标签，管理服务新建或重建空间时还会用到它。

升级后，默认空间和新建空间使用 Debian 13。已有独立空间沿用原容器，需在网页逐个点「重建」才会切换到新镜像。重建会中断当前会话，保留工作卷、SSH 身份、授权和原到期时间。若原空间使用 Alpine，请检查自定义脚本中的 `apk` 命令和依赖 Alpine 的程序。

## 数据与权限

- 默认空间兼容旧版。额外的 12 个空间各自独立，默认限制为 1 核 CPU、512 MiB 内存、256 个进程。新空间默认关闭网络，开启后可能访问宿主机服务和内网。请监测磁盘和主机资源用量。
- 持久空间的 `/home/shell` 在停止、重启或重建后保留。临时空间从创建起计时，停止也不会续期，到期会断开终端、中断任务和删除文件。管理服务离线期间延迟的清理会在恢复后重试。历史审计和任务输出按[历史记录保留期限](../README.md#历史记录保留期限)清理，已有备份不受影响。
- 仅 `manager` 需要访问 Docker 套接字，它不连接网络。Web 和工作空间没有 Docker 套接字。请信任部署主机与镜像，了解 [Docker 管理权限](https://docs.docker.com/engine/security/)。非标准套接字路径可在 `.env` 中设置 `AISSH_DOCKER_SOCKET`。
- 授权 AI 后，令牌可在指定空间内提交命令，默认逐条审批。请区分不同 AI 的令牌。删除或到期清理时会移除此空间的授权，并撤销不再拥有任何目标的令牌。不要将生产密钥和管理员令牌放入工作空间。
- 后台任务输出最多 1 MiB。交互会话保存前 8 MiB 终端输出，Bash 4.4+ 集成正常时另记命令行。回放可能含敏感输出。应用审计无法覆盖绕过 AiSSH 的访问或脚本内部所有命令。

## 维护

在部署目录运行以下命令。正常停服会停止受管空间，恢复时保留手动停止状态。

```sh
docker compose -f compose.yaml ps
docker compose -f compose.yaml logs --tail=60
docker compose -f compose.yaml exec aissh aissh version
docker compose -f compose.yaml stop
docker compose -f compose.yaml start
```

备份前处理待审批请求、结束后台任务并停止服务。一起备份 `data`、`home`、`keys`、`bridge`、`channels`、`control` 以及各个空间的独立工作卷。按实际项目名替换下列命令中的 `aissh`，分别查找两类卷。

```sh
docker volume ls --filter label=com.docker.compose.project=aissh
docker volume ls --filter label=io.aissh.project=aissh
```

恢复时保留原项目名、卷名、卷标签、文件权限与所有者。`data` 卷中的 `aissh.db`、SQLite 辅助文件、`master.key` 和 `logs/` 应来自同一次停服备份。恢复后按已知任务编号核对输出和退出码。若已有实例出现首次初始化页面，请先停服核对项目名和数据卷。

新主机上只恢复卷时，原独立容器尚不存在。若显示「空间缺失」，先核对工作卷、标签和 `channels` 身份文件，再从空间旁的 `…` 选择「重建」。重建会复用工作卷并启动空间，原先停用的空间可再手动停止。

请勿执行 `docker compose down -v`，这会删除持久化数据。卸载前先在网页删除独立空间。
