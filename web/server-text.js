import { language } from './i18n.js'

// The service and stored audit records keep their original text. Translate only
// known status/error fields and system events at the point of display.
const messages = {
  '修改密码，已注销所有浏览器': 'Changed the password and signed out all browsers',
  '初始化管理员': 'Initialized the administrator account',
  '登录工作台': 'Signed in',
  '尝试次数过多，请一分钟后重试': 'Too many attempts. Try again in a minute.',
  '登录失败': 'Sign-in failed',
  '账号、密码或初始化码错误': 'Incorrect username, password or setup code.',
  '请设置至少 12 位密码': 'Choose a password of at least 12 characters.',
  '退出工作台': 'Signed out',
  '请一分钟后重试': 'Try again in a minute.',
  '当前密码错误': 'The current password is incorrect.',
  '新密码至少 12 位，最多 256 字节': 'The new password must be at least 12 characters and at most 256 bytes.',
  '访问令牌格式错误': 'Invalid access token format.',
  '请重新登录': 'Please sign in again.',
  '令牌无效、已过期或已撤销': 'The token is invalid, expired or revoked.',
  '令牌已撤销': 'The token was revoked.',
  '请求标识最长 100 字节，首尾不能有空白': 'The request ID cannot exceed 100 bytes or start or end with whitespace.',
  '每个令牌最多可授权 200 个目标，请减少所选数量': 'Each token can access up to 200 targets. Select fewer targets.',
  '请填写名称、有效期并选择目标': 'Enter a name, set an expiration date and select targets.',
  '该请求标识已用于不同的令牌申请': 'This request ID was already used for a different token request.',
  '逐条审批': 'Review each command',
  '自动执行': 'Run automatically',
  '找不到有效令牌': 'No active token found.',
  '服务内部错误': 'Internal server error.',
  '请求内容错误或过长': 'Invalid request or request too large.',
  '仅允许管理员网页登录': 'Sign in to the web console as an administrator.',
  '无效的记录编号': 'Invalid record ID.',
  '无效的分页位置': 'Invalid page cursor.',
  '找不到任务': 'Task not found.',
  '请单独指定尾部行数': 'Specify the number of tail lines on its own.',
  '无效的输出位置，请使用上一页的 offset': 'Invalid output position. Use the offset from the previous page.',
  '无效的输出位置，请使用上页的 next_offset': 'Invalid output position. Use next_offset from the previous page.',
  '无效的回放起始位置': 'Invalid replay start position.',
  '每次可查询 1 至 200 条记录的状态': 'Check the status of 1 to 200 records at a time.',
  '接口不存在': 'Endpoint not found.',
  '远程访问需要配置 AISSH_ORIGIN 和 HTTPS': 'Remote access requires AISSH_ORIGIN and HTTPS.',
  '请求域名与 AISSH_ORIGIN 不匹配': 'The request host does not match AISSH_ORIGIN.',
  '来源不匹配': 'Origin mismatch.',
  '需要同源 JSON 请求或访问令牌': 'Use a same-origin JSON request or an access token.',
  '无法读取 HTTPS 启动配置': 'Could not read HTTPS startup settings.',
  '无效的收藏筛选': 'Invalid favorites filter.',
  '无效的发起方筛选': 'Invalid actor filter.',
  '导出审计记录': 'Exported audit records',
  '备注最多 2000 个字符，不能包含特殊控制字符': 'Notes are limited to 2,000 characters and cannot include control characters.',
  '标签须为 1 到 24 个字符，不能包含 # 或逗号': 'Tags must be 1–24 characters long and cannot contain # or commas.',
  '每台主机最多添加 12 个标签': 'Each host can have up to 12 tags.',
  '内容可能含有敏感信息，请移除后再向 AI 开放': 'Remove any potentially sensitive information before sharing with AI.',
  '仅 SSH 主机支持此操作': 'Only SSH hosts support this action.',
  '这台主机已被移除': 'This host has been removed.',
  '缺少备注版本，请重新打开主机备注': 'Missing note version. Reopen the host notes.',
  '备注已在其他窗口修改。请保留草稿，重新打开后核对。': 'Another window changed these notes. Save a copy of your draft, then reopen the notes and compare.',
  '更新主机备注': 'Updated host notes',
  '请选择是否置顶': 'Choose whether to pin this host.',
  '请选择是否收藏': 'Choose whether to favorite this command.',
  '找不到可收藏的命令': 'No command available to favorite.',
  '命令不完整或含敏感信息，无法收藏': 'This command is incomplete or contains sensitive information and cannot be saved to favorites.',
  '缺少登录凭据': 'Missing credentials.',
  '无法读取 SSH 私钥，请检查内容与私钥口令': 'Could not read the SSH private key. Check the key and its passphrase.',
  'CloudShell 用户信息无效': 'Invalid CloudShell user information.',
  'CloudShell 主机指纹已变化，连接已中止': 'The CloudShell host key has changed. Connection stopped.',
  '目标不存在或未配置': 'Target not found or not configured.',
  '工作空间未配置': 'Workspace not configured.',
  '临时 CloudShell 已到期': 'Temporary CloudShell has expired.',
  '请先在网页启动 CloudShell': 'Start CloudShell in the web console first.',
  '主机指纹不匹配，已停止连接。请在服务器控制台核实': 'Host key mismatch. Connection stopped. Verify the fingerprint in the server console.',
  'SSH 连接失败，请检查地址、端口和网络': 'SSH connection failed. Check the address, port and network.',
  'SSH 握手或身份验证失败，请核对账号和凭据': 'SSH handshake or authentication failed. Check the username and credentials.',
  '无法读取 SSH 主机指纹': 'Could not read the SSH host key fingerprint.',
  '未收到 SSH 执行确认，命令可能已执行，请先核实远端状态': 'SSH did not confirm execution. The command may have run. Check the remote host before retrying.',
  'SSH 服务未接受执行请求': 'The SSH server did not accept the execution request.',
  '远端进程被信号终止，未收到退出码': 'A signal terminated the remote process. No exit code was received.',
  'SSH 连接中断，未收到退出码，请核实远端执行状态': 'SSH disconnected before returning an exit code. Check the remote host to confirm the result.',
  '连接等待超时': 'Connection timed out.',
  '连接已取消': 'Connection canceled.',
  'SSH 登录': 'SSH sign-in',
  '无法保存 SSH 登录记录，已断开': 'Disconnected because the SSH sign-in could not be logged.',
  '请检查名称、地址、端口和 SSH 用户名，CloudShell 为保留名称': 'Check the name, address, port and SSH username. CloudShell is a reserved name.',
  '该名称已用于主机或工作空间': 'A host or workspace already uses this name.',
  '添加主机': 'Added host',
  '这台主机已被修改，本次编辑未保存。请重新打开主机，核对后再编辑。': 'This host changed. Your edits were not saved. Reopen the host and review it before editing.',
  '不能替换授权目标，请新增主机': 'Cannot replace a target that has been granted access. Add a new host instead.',
  '更新主机': 'Updated host',
  '请先核验 SSH 指纹': 'Verify the SSH host key fingerprint first.',
  '主机已被修改或移除，请刷新后重试': 'The host was modified or removed. Refresh and try again.',
  '请在工作空间管理中删除 CloudShell': 'Remove CloudShell in workspace settings.',
  '内置 CloudShell 不能删除': 'The built-in CloudShell cannot be deleted.',
  '这台主机已被修改，未执行删除。请重新打开主机并核对。': 'The host changed. It was not deleted. Reopen it to review the changes.',
  '请先关闭终端并结束此主机的待处理任务': 'Close all terminals and finish pending tasks on this host first.',
  '删除主机': 'Deleted host',
  '主机信息已变化，未执行。请重新选择目标。': 'Host details changed. Nothing ran. Select the target again.',
  '批量请求标识已使用，请在任务页核对原记录。': 'This batch request ID has already been used. Check the original records in Tasks.',
  '批量请求标识无效': 'Invalid batch request ID.',
  '尚未查到这批任务，请稍后再核对。': 'No tasks found for this batch yet. Check again in a moment.',
  '请选择 1 至 16 台已连接的主机并提供批量请求标识': 'Select 1–16 connected hosts and provide a batch request ID.',
  '命令含脱敏占位符或特殊换行符，请检查原文。': 'The command contains redaction markers or unusual line breaks. Check the original.',
  '同一 SSH 账号和地址只能选择一次，请取消重复的主机。': 'You can only select each SSH account and address once. Deselect duplicate hosts.',
  '所选连接已变化，整批未提交。请重新选择目标。': 'Selected connections changed. The entire batch was withheld. Select the targets again.',
  '未收到退出码': 'No exit code was received.',
  '无法创建审计记录': 'Could not create the audit record.',
  '浏览器连接意外中断': 'Browser connection lost unexpectedly.',
  '无法启动远端终端': 'Could not start the remote terminal.',
  '登录会话或临时空间已到期': 'The sign-in session or temporary workspace has expired.',
  '终端已关闭，未收到退出码': 'Terminal closed without returning an exit code.',
  '保存终端审计失败': 'Could not save the terminal audit record.',
  '终端连接已结束': 'Terminal session ended.',
  '终端已关闭': 'Terminal closed',
  '审计存储失败，已断开': 'Disconnected because audit storage failed.',
  '此会话的输出回放已达 8 MiB 上限': 'Replay output for this session has reached the 8 MiB limit.',
  '审计写入失败，已断开': 'Disconnected because the audit record could not be written.',
  '终端已退出': 'Terminal exited',
  '终端状态已变化，请重新选择。': 'The terminal state changed. Select it again.',
  '目标或命令不符合发送条件。': 'The target or command is not eligible for direct send.',
  '无法确认命令行为空，请检查原终端。': 'Could not confirm that the command line was empty. Check the original terminal.',
  '未收到空闲确认，请检查原终端。': 'No idle confirmation received. Check the original terminal.',
  '未能核对主机，请刷新后重新选择。': 'Could not verify the host. Refresh and select it again.',
  '请指定有效目标': 'Choose a valid target.',
  '请输入有效命令（不含隐藏控制字符，最长 16 KiB）': 'Enter a valid command without hidden control characters (up to 16 KiB).',
  '超时范围 1 至 86400 秒，请求标识最长 100 字节': 'The timeout must be 1–86,400 seconds and the request ID at most 100 bytes.',
  '令牌没有此目标的访问权限': 'This token cannot access that target.',
  '请求标识已用于其他任务': 'The request ID has been used for another task.',
  '等待中的任务过多，请稍后重试': 'Too many tasks are waiting. Try again later.',
  '已提交，暂时无法读取最新状态。请按编号查询，无需重新提交。': 'Submitted. The latest status is unavailable. Look up the task by ID without resubmitting.',
  '需要管理员审批': 'Administrator approval required.',
  '任务队列已满，请稍后再批准': 'The task queue is full. Try approving later.',
  '此任务已处理': 'This task has already been handled.',
  '原令牌已失效，请拒绝该任务': 'The original token is no longer valid. Reject this task.',
  '此任务无法再取消或拒绝': 'This task can no longer be canceled or rejected.',
  '操作不存在': 'Unknown action.',
  '任务状态已变化，请刷新后重试': 'Task status changed. Refresh and try again.',
  '已取消排队': 'Removed from the queue.',
  '原令牌已失效': 'The original token is no longer valid.',
  '已停止等待并请求中断。已派生的远端进程可能继续运行，请核实。': 'Stopped waiting and requested interruption. Check whether child processes are still running on the remote host.',
  'SSH 任务启动失败': 'Could not start the SSH task.',
  '找不到记录': 'Record not found.',
  '历史保留设置无效，已暂停自动清理': 'Invalid retention settings. Automatic cleanup is paused.',
  '无法识别历史保留期限，已暂停自动清理': 'Unrecognized retention period. Automatic cleanup is paused.',
  '请选择有效的历史保留期限': 'Select a valid retention period.',
  '其他窗口已修改保留期限，请重新读取并核对': 'Another window changed the retention period. Reload and review it.',
  '请重新核对清理日期，再确认缩短保留期限': 'Recheck the cleanup date before confirming a shorter retention period.',
  '历史保留设置已改变': 'Retention settings have changed.',
  '请输入 1 至 40 个字符的工作空间名称，不能使用保留名称或路径': 'Enter a workspace name of 1–40 characters. Reserved names and paths are not allowed.',
  '持久空间不能设置到期时间': 'Persistent workspaces cannot have an expiration time.',
  '临时空间有效期为 1 分钟至 7 天': 'Temporary workspaces can last 1 minute to 7 days.',
  '请选择持久空间或临时空间': 'Choose a persistent or temporary workspace.',
  '请选择支持的 CPU 和内存上限': 'Choose supported CPU and memory limits.',
  '无效的工作空间 ID': 'Invalid workspace ID.',
  'CloudShell 尚未就绪，请稍后重试': 'CloudShell is not ready. Try again later.',
  '找不到工作空间': 'Workspace not found.',
  '请启用 CloudShell 管理服务': 'Enable the CloudShell management service.',
  '单容器模式支持 1、2 或 4 个逻辑核': 'Single-container mode supports 1, 2 or 4 logical CPUs.',
  '关闭网络': 'Network off',
  '允许联网': 'Network on',
  '上次操作仍在处理中，请稍后查看工作空间状态': 'The previous action is still in progress. Check the workspace status later.',
  '该请求标识已用于其他工作空间操作': 'This request ID was used for a different workspace action.',
  '上次操作已完成，但工作空间当前未运行': 'The previous action completed, but the workspace is no longer running.',
  '上次操作失败，未重复执行，请检查工作空间状态后重新确认': 'The previous action failed and was not repeated. Check the workspace status and confirm again.',
  '上次操作已中断，结果未知，未重复执行，请检查工作空间状态': 'The previous action was interrupted. Its outcome is unknown and it was not repeated. Check the workspace status.',
  '未配置 CloudShell 管理服务': 'CloudShell management is not configured.',
  '请使用删除接口并确认名称': 'Use the delete endpoint and confirm the name.',
  '未知工作空间操作': 'Unknown workspace action.',
  '仅重启和重建支持请求标识': 'Only restart and rebuild accept a request ID.',
  '请输入完整的工作空间名称以确认永久删除': 'Type the full workspace name to confirm permanent deletion.',
  '工作空间已到期或正在删除': 'The workspace has expired or is being deleted.',
  '请先结束后台任务，并处理待审批的请求': 'Finish background tasks and review pending requests first.',
  '工作空间操作已执行，结果尚未保存，请用原请求确认': 'The workspace action ran, but the result has not been saved. Check using the original request.',
  '未找到工作空间，请检查 CloudShell 管理服务': 'Workspace not found. Check the CloudShell management service.',
  '连接身份缺失，请检查 CloudShell 日志': 'Missing connection identity. Check the CloudShell logs.',
  '完成 CloudShell 清理': 'Completed CloudShell cleanup',
  '临时 CloudShell 到期，自动清理空间和文件': 'Temporary CloudShell expired. Cleaning up the workspace and files automatically.',
  '恢复未完成的 CloudShell 创建': 'Resumed unfinished CloudShell creation',
  '工作空间未运行，无法重启': 'Cannot restart a workspace that is not running.',
  '无效的工作空间操作或资源配置': 'Invalid workspace action or resource settings.',
  'CloudShell 管理服务不可用，请检查 manager 服务': 'CloudShell management is unavailable. Check the manager service.',
  'CloudShell 管理服务响应异常': 'Unexpected response from the CloudShell management service.',
  '无法读取 CloudShell 状态': 'Could not read CloudShell status.',
  '本地缺少 AiSSH 镜像，请重新构建或加载离线包': 'The local AiSSH image is missing. Rebuild it or load the offline package.',
  '需要支持 cloud 启动命令的 AiSSH 统一镜像，请更新部署': 'Update the deployment to a unified AiSSH image with support for the cloud command.',
  '同名网络不属于当前工作空间': 'A network with that name does not belong to this workspace.',
  '同名数据卷不属于当前工作空间': 'A volume with that name does not belong to this workspace.',
  '工作空间通道标记异常，请检查备份': 'Invalid workspace channel marker. Check the backup.',
  '工作空间通道标记不匹配，请检查备份': 'Workspace channel marker mismatch. Check the backup.',
  '工作空间 ID 已存在': 'That workspace ID is already in use.',
  '工作空间数量已达上限': 'Workspace limit reached.',
  '工作空间数据卷缺失或配置不匹配，请检查备份': 'Workspace volume missing or configured incorrectly. Check the backup.',
  '临时空间已到期': 'The temporary workspace has expired.',
  '容器已移除，请重建工作空间': 'The container was removed. Rebuild the workspace.',
  'CloudShell 操作失败，请查看管理服务日志': 'CloudShell action failed. Check the management service logs.',
  'CloudShell 目录已存在，请核对备份': 'The CloudShell directory already exists. Check the backup.',
  '缺少默认 CloudShell 身份，请恢复完整的 /config': 'Default CloudShell identity missing. Restore the entire /config directory.',
  '不能删除默认空间': 'The default workspace cannot be deleted.',
  '无效的单容器工作空间配置': 'Invalid workspace settings for single-container mode.',
  '缺少工作空间配置，请核对备份': 'Missing workspace configuration. Check the backup.',
  '请指定正数行数，向前翻页时使用上一页的 offset': 'Specify a positive line count. Use the previous page’s offset to move back.',
  '空间会话数已达上限': 'Workspace session limit reached.',
  '仍有工作空间进程未退出，已保留文件与用户': 'Some workspace processes are still running. Files and users have been retained.',
  '删除主机并移除该主机的 AI 授权': 'Deleted host and removed AI access to it',
  '更新主机备注 · 已对授权 AI 开放': 'Updated host notes · Shared with authorized AI tools',
  '更新主机备注 · 已关闭 AI 读取': 'Updated host notes · Disabled AI access to notes',
  '启动 CloudShell': 'Started CloudShell',
  '停止 CloudShell': 'Stopped CloudShell',
  '重启 CloudShell': 'Restarted CloudShell',
  '重建 CloudShell': 'Rebuilt CloudShell',
  '删除 CloudShell': 'Deleted CloudShell',
  '功能已移除，未执行': 'The feature was removed. Nothing ran.',
  '服务已重启，将按当前保留期限重新检查过期记录': 'The service restarted. It will check for expired records again using the current retention period.',
  '服务已重启，请检查导出文件是否完整，必要时重新导出': 'The service restarted. Check that the export is complete and export again if needed.',
  '服务已重启，请核实工作空间当前状态': 'The service restarted. Check the current workspace status.',
  '服务已重启，请核实远端执行状态': 'The service restarted. Check whether the command ran on the remote host.',
  '存储异常，未能保存完整输出': 'Storage error. Some output could not be saved.',
}

function period(n, unit) {
  return n + ' ' + (unit === '天' ? 'day' : 'year') + (n === '1' ? '' : 's')
}

function statusText(value) {
  if (Object.hasOwn(messages, value)) return messages[value]
  let m
  if ((m = /^退出码 (-?\d+)$/.exec(value))) return 'Exit code ' + m[1]
  if ((m = /^最多创建 (\d+) 个工作空间，请先删除不再使用的空间$/.exec(value)))
    return `The workspace limit is ${m[1]}. Delete a workspace you no longer need.`
  if ((m = /^任务 #(\d+) 已提交，当前无法读取结果，请在工作台核对$/.exec(value)))
    return `Task #${m[1]} was submitted. Results are unavailable. Check Tasks for updates.`
  if ((m = /^已清理 (\d+) 条操作记录和 (\d+) 份审计归档(，保留期限已更改|，服务已停止|，清理未完成，将自动重试)?$/.exec(value))) {
    const suffix = {
      '，保留期限已更改': ' The retention period changed.',
      '，服务已停止': ' The service stopped.',
      '，清理未完成，将自动重试': ' Cleanup is incomplete and will retry automatically.',
    }
    return `Records removed: ${m[1]} · Audit archives removed: ${m[2]}.${suffix[m[3]] || ''}`
  }
  return value
}

export function serviceText(value) {
  if (language !== 'en' || !value || typeof value !== 'string') return value
  // Terminal and storage status suffixes may be combined in a single event.
  const storage = ' 存储异常，未能保存完整输出'
  const limit = ' · 仅保留前 8 MiB 终端输出'
  const exit = '终端已退出，'
  let tail = ''
  if (value.endsWith(storage)) {
    value = value.slice(0, -storage.length)
    tail = ' ' + messages[storage.trim()]
  }
  if (value.endsWith(limit)) {
    value = value.slice(0, -limit.length)
    tail = ' · Only the first 8 MiB of terminal output was saved.' + tail
  }
  if (value.startsWith(exit)) return 'Terminal exited · ' + statusText(value.slice(exit.length)) + tail
  return statusText(value) + tail
}

export function actorName({ owner, actor }) {
  if (language === 'en') {
    if (owner === 'system' && actor === '系统') return 'System'
    if (owner === 'admin' && actor === '管理员') return 'Administrator'
  }
  return actor
}

export function recordDetail({ kind, detail }) {
  if (language !== 'en' || !detail) return detail
  // Never treat command text, task payloads or unknown event kinds as UI copy.
  let m
  switch (kind) {
    case 'terminal':
      if ((m = /^终端回放 · (\d+ × \d+)( · Bash 命令)?$/.exec(detail)))
        return 'Terminal replay · ' + m[1] + (m[2] ? ' · Bash commands' : '')
      break
    case 'host':
      if ((m = /^(添加主机|更新主机) · (.*)$/.exec(detail))) return messages[m[1]] + ' · ' + m[2]
      break
    case 'workspace':
      if ((m = /^创建(持久|临时 · (\d+) 分钟) CloudShell · ([\d.]+ CPU · \d+ MiB) · (允许联网|关闭网络)$/.exec(detail)))
        return `Created ${m[2] ? 'temporary' : 'persistent'} CloudShell${m[2] ? ' · ' + m[2] + ' min' : ''} · ${m[3]} · ${messages[m[4]]}`
      if (detail.endsWith(' · 等待重试')) return serviceText(detail.slice(0, -' · 等待重试'.length)) + ' · Waiting to retry'
      break
    case 'access':
      if ((m = /^创建令牌 (.+ \[[\w-]+\]) · (逐条审批|自动执行) · (.+)$/s.exec(detail)))
        return `Created token ${m[1]} · ${messages[m[2]]} · ${m[3]}`
      if (detail.startsWith('撤销令牌 ')) return 'Revoked token ' + detail.slice('撤销令牌 '.length)
      if ((m = /^批准任务 #(\d+)$/.exec(detail))) return 'Approved task #' + m[1]
      if ((m = /^终止任务 #(\d+) · (reject|cancel)$/.exec(detail)))
        return (m[2] === 'reject' ? 'Rejected' : 'Canceled') + ' task #' + m[1]
      if ((m = /^历史记录保留期限由 (\d+) (天|年) 改为 (\d+) (天|年)$/.exec(detail)))
        return `Changed history retention from ${period(m[1], m[2])} to ${period(m[3], m[4])}`
      if ((m = /^按保留期限清理 ([\d-]+) 之前已结束的操作记录和审计归档$/.exec(detail)))
        return 'Retention cleanup of completed records and audit archives before ' + m[1]
      break
    case 'login':
    case 'ssh':
      break
    default:
      return detail
  }
  return serviceText(detail)
}
