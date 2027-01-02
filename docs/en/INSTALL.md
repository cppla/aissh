# Install the AiSSH CLI

Use the CLI to inspect authorized hosts and manage tasks from a terminal. For Codex or Claude Code, you can connect to the server's **remote MCP** endpoint without installing the CLI.

[Read this guide in Chinese](https://github.com/cppla/aissh/blob/main/docs/INSTALL.md)

## Download and verify

Run `uname -sm` on the computer where you will use the CLI. Open [GitHub Releases](https://github.com/cppla/aissh/releases/latest) and save the matching archive and `SHA256SUMS` from the same release in an empty directory. Keep the original filenames.

| Output | Archive |
| --- | --- |
| `Darwin arm64` | `aissh-cli-macos-arm64.tar.gz` |
| `Darwin x86_64` | `aissh-cli-macos-amd64.tar.gz` |
| `Linux x86_64` | `aissh-cli-linux-amd64.tar.gz` |
| `Linux aarch64` or `Linux arm64` | `aissh-cli-linux-arm64.tar.gz` |
| `Linux armv7l` | `aissh-cli-linux-armv7.tar.gz` |

Open the directory containing the archive in Bash or Zsh. The following commands verify the checksum before extracting the archive and replacing `~/.local/bin/aissh`. Check that the reported version matches the release.

```sh
(
  set -e
  set -- aissh-cli-*.tar.gz
  [ "$#" -eq 1 ] && [ -f "$1" ] || { echo "Expected one CLI archive" >&2; exit 1; }
  file=$1
  expected=$(awk -v f="$file" '$2 == f {print $1}' SHA256SUMS)
  if [ "$(uname -s)" = Darwin ]; then
    actual=$(shasum -a 256 "$file")
  else
    actual=$(sha256sum "$file")
  fi
  if [ -z "$expected" ] || [ "${actual%% *}" != "$expected" ]; then
    echo "SHA-256 verification failed" >&2
    exit 1
  fi
  tar -xzf "$file"
  mkdir -p "$HOME/.local/bin"
  install -m 755 "${file%.tar.gz}/aissh" "$HOME/.local/bin/aissh"
  "$HOME/.local/bin/aissh" version
)
```

The macOS builds lack Apple Developer ID signing and notarization. If macOS blocks the binary, leave your security settings in place and use remote MCP.

## Install with Go instead

With Go 1.26 or newer, you can skip the archive and install the latest v2 release directly. Keep `/v2` in the module path. Omitting it selects the older v1 release. The executable is still named `aissh`.

```sh
GOBIN="$HOME/.local/bin" go install github.com/cppla/aissh/v2@latest &&
  "$HOME/.local/bin/aissh" version
```

To pin a release, replace `@latest` with a specific version such as `@v2.1.0`.

## Check inspection support before signing in

Skip this step if you only manage tasks. This command prints local help without using a token or connecting to a host.

```sh
"$HOME/.local/bin/aissh" inspect -h
```

The CLI includes `inspect` starting with v2.1.0. If the command is unknown, upgrade the CLI using the steps above. The v2.0.1 client can also report incomplete server information for a valid read-only token. Keep the token read-only. You can also inspect hosts through remote MCP or the HTTP API.

To build from source, use Go 1.26 or later in the root directory of AiSSH v2.1.0 or newer. This replaces the installed executable.

```sh
mkdir -p "$HOME/.local/bin" &&
  go build -trimpath -o "$HOME/.local/bin/aissh" . &&
  "$HOME/.local/bin/aissh" inspect -h
```

## Sign in and check access

In the web app, open **AI Access**, create a dedicated token, select only the hosts you need and choose **Read-only inspection** for Linux metrics. Keep manual approval enabled if you need to run commands. Replace the example with your server's HTTPS base URL, including any port. Leave off `/api` and `/mcp`.

Run this line on its own. Paste the token only at the hidden prompt.

```sh
"$HOME/.local/bin/aissh" login https://ssh.example.com:8444
```

By default, the CLI saves the token in plain text in `~/.config/aissh/profile.json` with file mode `0600`. Keep it out of chat, command history and synced folders. Set `AISSH_PROFILE` to use a separate file. If set together, `AISSH_URL` and `AISSH_TOKEN` take precedence over the profile.

These checks do not run SSH commands.

```sh
"$HOME/.local/bin/aissh" doctor
"$HOME/.local/bin/aissh" hosts
```

## Inspect Linux hosts

Check that the output of `doctor` confirms support for `inspect`. If the confirmation is missing, check both the CLI and server versions. Replace the examples with 1 to 10 distinct Linux SSH host IDs from `hosts`. Match them to the target IDs shown in the expanded token details in the web app.

```sh
"$HOME/.local/bin/aissh" inspect ID1 ID2
```

Check the `state` of each entry in `results`. Missing metrics are unknown. For `host_key_mismatch`, stop and ask the administrator to verify the host fingerprint. With manual approval, use the returned `task_id` to retrieve the result after approval. Read-only inspection tokens expose only the selected hosts’ IDs, names and metrics.

## Search shared tags with a command token

```sh
"$HOME/.local/bin/aissh" hosts -q '#production'
```

On servers that support shared host notes, v2.0.1 and later show `memo.note` and `memo.tags` only when an administrator shares them for an authorized host. Quote the tag so the shell passes the `#` to AiSSH. Tag search is case-insensitive and matches parts of shared tags. Always check the host ID before submitting a command.
