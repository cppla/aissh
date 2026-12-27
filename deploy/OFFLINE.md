# AiSSH 离线部署

压缩包对应的 Linux 主机架构必须与文件名一致。需要 Docker Engine 和 Docker Compose v2，镜像已经包含前端与 CloudShell。包内没有数据卷、用户账号、密码或服务器配置。

1. 解压后进入 `aissh` 目录，执行 `sh start.sh`。默认只绑定服务端 `127.0.0.1:8022`，端口被占用时可在此目录的 `.env` 中写 `AISSH_PORT=其他端口`。
2. 首次在该目录执行 `docker compose exec aissh aissh setup-code`，仅在本人终端读取一次性初始化码。
3. 在 Mac 上用自己的 SSH 登录方式建立转发，示例为 `ssh -N -L 127.0.0.1:18022:127.0.0.1:8022 user@server`。浏览器打开 `http://127.0.0.1:18022` 并自行设置管理员密码。若修改服务端端口，转发目标也要相应更新。
4. 在「终端」进入 CloudShell 或添加 SSH 主机。录入时在可信服务器控制台核对指纹。使用「后台执行」提交长任务，关掉网页或转发后任务仍由服务器执行。普通终端在断开后关闭。
5. 可选的 AI 令牌在「AI 接入」创建。先使用逐次审批。自动执行令牌拥有所选远端账号的全部命令权限。不要把令牌交给模型或存入仓库。

`docker compose ps` 检查状态，`docker compose logs --tail=60` 查看服务日志，`docker compose stop` 停止。更新时在相同目录、相同项目名下重新执行 `sh start.sh`。维护前先结束任务并备份 data、home、keys、bridge 四个卷。请勿执行 `docker compose down -v`，这会删除持久化数据。

后台任务逐条留痕，输出最多 1 MiB。交互会话保存前 8 MiB 终端输出，Bash 4.4+ 集成正常时额外记录命令行。回放可能含敏感输出，管理员须保管好数据卷和备份。应用日志不能覆盖绕过 AiSSH 的访问、脚本内部所有命令或防范有宿主机权限的人修改记录。
