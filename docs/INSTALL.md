# 安装 AiSSH 命令行

[English installation guide](en/INSTALL.md)

本指南用于安装命令行工具（CLI）。Codex 和 Claude Code 可直接连接[远程 MCP](https://github.com/cppla/aissh/blob/main/docs/ACCESS.md)，脚本可调用 [HTTP API](https://github.com/cppla/aissh/blob/main/docs/API.md)，两者均无需安装 CLI。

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

在这两个文件所在的文件夹打开终端，整段复制到 Bash 或 Zsh 中执行。校验通过后才会解压并安装到 `~/.local/bin/aissh`，同名程序会被替换。无需管理员权限、Go 或 Docker。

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

核对版本号是否与下载页一致。下文使用绝对路径，无需修改 `PATH`。

如果已安装 Go 1.26 或更高版本，也可跳过下载包，直接安装最新的 v2 版。请保留 `/v2`，省略它会安装旧版。需要指定版本时可把 `@latest` 换成 `@v2.1.0`。

```sh
GOBIN="$HOME/.local/bin" go install github.com/cppla/aissh/v2@latest &&
  "$HOME/.local/bin/aissh" version
```

### 巡检前检查客户端

只管理任务时可以跳过。以下命令只显示本机帮助，无需登录或连接主机。

```sh
"$HOME/.local/bin/aissh" inspect -h
```

v2.1.0 起的安装包包含 `inspect`。如果提示「未知命令」，请按上面的步骤更新 CLI。v2.0.1 使用只读令牌时，`doctor` 还可能误报「服务端自检信息不完整」。可继续使用只读权限，通过[远程 MCP](ACCESS.md) 或 [HTTP API](API.md#批量巡检) 巡检。

如需从源码构建，请在 AiSSH v2.1.0 或更新版本的源码根目录使用 Go 1.26 或更高版本。下方命令会替换已安装的客户端。

```sh
mkdir -p "$HOME/.local/bin" &&
  go build -trimpath -o "$HOME/.local/bin/aissh" . &&
  "$HOME/.local/bin/aissh" inspect -h
```

## 3. 首次登录与自检

已有有效配置可直接自检。首次使用时，在工作台「AI 接入」为 CLI 创建专用令牌，只选所需目标。只查看 Linux 主机指标时选「只读巡检」，需要下发命令时建议保留「逐条审批」。令牌只显示一次，请用密码管理器保存。

把示例换成自己的 HTTPS 工作台根地址，保留端口，省略 `/mcp` 和 `/api`。**单独执行这一行**，看到提示后粘贴令牌并回车，输入不会显示。

```sh
"$HOME/.local/bin/aissh" login https://ssh.example.com:8444
```

CLI 默认将令牌以明文保存在 `~/.config/aissh/profile.json`（权限 `0600`）。如需独立配置，请在登录和后续命令中让 `AISSH_PROFILE` 指向同一个文件。请勿分享或同步配置文件，也不要把令牌写进命令、网址或对话。

接着运行自检并查看授权目标。

```sh
"$HOME/.local/bin/aissh" doctor
"$HOME/.local/bin/aissh" hosts
```

`doctor` 检查连接、授权和有效期，`hosts` 列出允许访问的目标。两者都不会执行 SSH 命令。请先核对工作台地址和目标 ID。

## 巡检 Linux 主机

确认 `doctor` 输出包含「支持主机巡检（inspect）」。若没有这条提示，请先核对 CLI 和服务端版本。把示例中的 ID 换成上一步核对过的主机 ID，每批 1 至 10 个，不能重复。

```sh
"$HOME/.local/bin/aissh" inspect ID1 ID2
```

逐台检查 `results` 中的 `state`。缺失的指标表示未知。遇到 `host_key_mismatch` 时请停止重试，先请管理员核实主机指纹。逐条审批模式下，按回执中的 `task_id` 查看审批后的结果。只读巡检令牌只能查看所选主机的 ID、名称和指标。

## 搜索共享标签

从 v2.0.1 起，若使用命令权限令牌、工作台支持共享备注且管理员已开启共享，可用 `"$HOME/.local/bin/aissh" hosts -q '#生产'` 查找带有该标签的授权主机。标签要加引号，避免被 shell 当成注释。

## 常见问题

- **校验失败或找不到文件？** 请停止安装。确认终端所在目录、文件名和版本一致。若浏览器已自动解压，请重新下载并保留原始 `.tar.gz` 文件。
- **macOS 阻止运行？** 当前包没有 Apple Developer ID 签名或公证。请保留系统安全设置，可改用免安装的远程 MCP。
- **授权与预期不符？** 核对令牌是否过期、已撤销或缺少目标。若同时设置了 `AISSH_URL` 和 `AISSH_TOKEN`，它们优先于配置文件。
