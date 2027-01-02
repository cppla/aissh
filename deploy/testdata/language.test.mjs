import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readdirSync, readFileSync } from 'node:fs'
import { language, periodLabel, setLanguage, tr } from '../../web/i18n.js'
import { english } from '../../web/en.js'
import { actorName, recordDetail, serviceText } from '../../web/server-text.js'
import { clientGuide } from '../../web/client-guide.js'

test('the English catalog covers literal interface messages and preserves their arguments', () => {
  const web = new URL('../../web/', import.meta.url)
  const used = new Set()
  for (const file of readdirSync(web).filter((name) => name.endsWith('.js'))) {
    const js = readFileSync(new URL(file, web), 'utf8')
    for (const [, key] of js.matchAll(/\btr\('((?:[^'\\]|\\.)*)'/g)) {
      const source = key.replaceAll('\\n', '\n').replaceAll("\\'", "'")
      assert.ok(Object.hasOwn(english, source), file + ' missing ' + source)
      used.add(source)
    }
  }
  const fields = (text) => (text.match(/\{\d+\}/g) || []).sort()
  for (const [key, value] of Object.entries(english)) {
    assert.ok(used.has(key), 'unused: ' + key)
    assert.ok(value.length)
    assert.doesNotMatch(value, /\p{Script=Han}/u)
    assert.deepEqual(fields(value), fields(key), key)
  }
})

test('language uses a closed list and substitutes user content exactly once', () => {
  assert.equal(language, 'zh-CN')
  const input = '终端 {0} {1} $& <script>'
  const text = '{0} 已关闭，请选中终端后继续输入'
  assert.equal(tr(text, input), input + ' 已关闭，请选中终端后继续输入')
  setLanguage('en')
  try {
    setLanguage('invalid')
    assert.equal(language, 'en')
    assert.equal(tr('constructor'), 'constructor')
    assert.equal(tr(text, input), input + ' closed. Select a terminal before typing.')
    assert.equal(periodLabel({ value: '1d' }), '1 day')
    assert.equal(periodLabel({ value: '5y' }), '5 years')
    assert.equal(periodLabel({ value: 'future', label: 'unknown' }), 'unknown')
  } finally {
    setLanguage('zh-CN')
  }
})

test('only known service fields are translated, never a command or token name', () => {
  const access = { kind: 'access', detail: '创建令牌 登录工作台 [demo_1] · 自动执行 · cloud, east' }
  assert.equal(recordDetail(access), access.detail)
  setLanguage('en')
  try {
    assert.equal(recordDetail(access), 'Created token 登录工作台 [demo_1] · Run automatically · cloud, east')
    for (const kind of ['task', 'command', 'unknown']) {
      assert.equal(recordDetail({ kind, detail: '登录工作台' }), '登录工作台')
      assert.equal(recordDetail({ kind, detail: access.detail }), access.detail)
    }
    assert.equal(recordDetail({ kind: 'terminal', detail: '终端回放 · 80 × 24 · Bash 命令' }), 'Terminal replay · 80 × 24 · Bash commands')
    assert.equal(recordDetail({ kind: 'access', detail: '历史记录保留期限由 5 年 改为 1 天' }), 'Changed history retention from 5 years to 1 day')
    assert.equal(actorName({ actor: '系统', owner: 'token' }), '系统')
    assert.equal(actorName({ actor: '系统', owner: 'system' }), 'System')
    assert.equal(serviceText('终端已退出，退出码 7 · 仅保留前 8 MiB 终端输出'),
      'Terminal exited · Exit code 7 · Only the first 8 MiB of terminal output was saved.')
    assert.equal(serviceText('令牌已撤销'), 'The token was revoked.')
    assert.match(serviceText('服务已重启，请核实远端执行状态'), /Check whether the command ran/)
    assert.match(serviceText('服务已重启，请检查导出文件是否完整，必要时重新导出'), /export again/)
    assert.equal(recordDetail({ kind: 'command', detail: '令牌已撤销' }), '令牌已撤销')
    assert.equal(serviceText('未知错误'), '未知错误')
  } finally {
    setLanguage('zh-CN')
  }
})

test('English guide preserves endpoint URLs, tool flags and token handling', () => {
  const origin = 'https://example.com:8444'
  setLanguage('en')
  try {
    for (const [mode, tool] of [['remote', 'codex'], ['remote', 'claude'], ['remote', 'manual'], ['api']]) {
      const guide = clientGuide(origin, mode, tool)
      assert.doesNotMatch(JSON.stringify(guide), /\p{Script=Han}/u)
      assert.equal(guide.endpoint, origin + (mode === 'api' ? '/api/doctor' : '/mcp'))
      assert.match(guide.prompt, /token/i)
      if (tool === 'codex') assert.match(guide.steps[0].command, /--bearer-token-env-var=AISSH_MCP_TOKEN/)
    }
  } finally {
    setLanguage('zh-CN')
  }
})
