# 安装 AiSSH 命令行

**只想让 Codex 或 Claude Code 连接工作台？** 首选[远程 MCP](https://github.com/cppla/aissh/blob/main/docs/ACCESS.md)，无需安装。需要在终端使用 CLI 或运行本地 stdio MCP 时，再按以下步骤操作。

## 1. 选对下载包

在运行客户端的电脑上打开终端，执行 `uname -sm`。从 [GitHub Releases](https://github.com/cppla/aissh/releases/latest) 的同一版本下载下表中**匹配的一份压缩包**和 **`SHA256SUMS`**，放进同一个空文件夹，保留原始文件名。

| 电脑 | `uname -sm` 输出 | 下载文件 |
| --- | --- | --- |
| Mac，Apple 芯片 | `Darwin arm64` | `aissh-cli-macos-arm64.tar.gz` |
| Mac，Intel 芯片 | `Darwin x86_64` | `aissh-cli-macos-amd64.tar.gz` |
| Linux，64 位 Intel / AMD | `Linux x86_64` | `aissh-cli-linux-amd64.tar.gz` |
| Linux，64 位 ARM | `Linux aarch64` 或 `Linux arm64` | `aissh-cli-linux-arm64.tar.gz` |
| Linux，32 位 ARMv7 | `Linux armv7l` | `aissh-cli-linux-armv7.tar.gz` |

`aissh-cli-` 开头的是客户端包。部署工作台需要的 `aissh-linux-*.tar.gz` 是另一种 [Docker 离线包](https://github.com/cppla/aissh/blob/main/deploy/OFFLINE.md)。

## 2. 校验并安装

在这两个文件所在的文件夹打开终端，整段复制到 Bash 或 Zsh 中执行。校验通过后才会解压并安装到 `~/.local/bin/aissh`，替换该位置的旧程序。无需管理员权限、Go 或 Docker。

```sh
(
  set -e
  case "$(uname -sm)" in
    "Darwin arm64") platform=macos-arm64 ;;
    "Darwin x86_64") platform=macos-amd64 ;;
    "Linux x86_64") platform=linux-amd64 ;;
    "Linux aarch64"|"Linux arm64") platform=linux-arm64 ;;
    "Linux armv7l") platform=linux-armv7 ;;
    *) echo "没有匹配的安装包" >&2; exit 1 ;;
  esac
  name="aissh-cli-$platform"
  file="$name.tar.gz"
  expected=$(awk -v f="$file" '$2 == f || $2 == "*" f { print $1 }' SHA256SUMS)
  if [ "$(uname -s)" = Darwin ]; then
    actual=$(shasum -a 256 "$file")
  else
    actual=$(sha256sum "$file")
  fi
  if [ -z "$expected" ] || [ "${actual%% *}" != "$expected" ]; then
    echo "SHA-256 校验失败，已停止安装" >&2
    exit 1
  fi
  echo "SHA-256 校验通过"
  tar -xzf "$file"
  mkdir -p "$HOME/.local/bin"
  install -m 755 "$name/aissh" "$HOME/.local/bin/aissh"
  "$HOME/.local/bin/aissh" version
)
```

核对版本号是否与下载页一致。下文使用绝对路径，无需修改 `PATH`。只用本地 MCP 时，可直接跳到「本地 stdio MCP」。

## 3. 首次登录与自检

在工作台「AI 接入」为 CLI 创建专用令牌，只选所需目标，建议逐条审批。令牌只显示一次，请用密码管理器保存。已有有效配置可直接自检。

把示例换成自己的 HTTPS 工作台根地址，保留端口，省略 `/mcp` 和 `/api`。**单独执行这一行**，看到提示后粘贴令牌并回车，输入不会显示。

```sh
"$HOME/.local/bin/aissh" login https://ssh.example.com:8444
```

登录成功后，令牌以明文保存在 `~/.config/aissh/profile.json`（权限 `0600`）。请勿分享或同步此文件，也不要把令牌写进命令、网址或对话。接着运行自检并查看授权目标。

```sh
"$HOME/.local/bin/aissh" doctor
"$HOME/.local/bin/aissh" hosts
```

`doctor` 检查连接、授权和有效期，`hosts` 列出允许访问的目标。两者都不会执行 SSH 命令。请先核对工作台地址和目标 ID。

## 本地 stdio MCP（可选）

在工作台「AI 接入 → 连接工具」选择「本地 MCP」和对应客户端。跳过安装，依次单独执行登录和注册命令。每个客户端使用专用令牌，`AISSH_PROFILE` 指向各自的配置文件。重启客户端后，先让 AI 只调用 `list_hosts`，确认目标和命令后再执行。[查看 Codex 和 Claude Code 命令](https://github.com/cppla/aissh/blob/main/docs/ACCESS.md#本地-stdio-mcp)

## 常见问题

- **校验失败或找不到文件？** 请停止安装。确认终端所在目录、文件名和版本一致。若浏览器已自动解压，请重新下载并保留原始 `.tar.gz` 文件。
- **macOS 阻止运行？** 当前包没有 Apple Developer ID 签名或公证。请保留系统安全设置，可改用免安装的远程 MCP。
- **授权与预期不符？** 核对令牌是否过期、已撤销或缺少目标。若同时设置了 `AISSH_URL` 和 `AISSH_TOKEN`，它们优先于配置文件。
