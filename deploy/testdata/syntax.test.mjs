import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const file = new URL('../../web/syntax.js', import.meta.url)
const { scanLine, outputMode, contextHint } = await import('data:text/javascript;base64,' + readFileSync(file).toString('base64'))
function parts(text, mode) {
  let offset = 0
  return scanLine(text, mode).ranges.map(([a, b, kind]) => {
    assert.ok(a >= offset && b > a && b <= text.length, 'ordered, non-overlapping ranges')
    offset = b
    return [text.slice(a, b), kind]
  })
}

test('prompts, typed options and quoted data are distinct from actual log output', () => {
  assert.deepEqual(parts('ops@web-01:/srv/app$ sudo tail -n 4 /var/log/error.log | grep "ERROR"'), [
    ['ops@web-01', 'host'], ['/srv/app', 'path'], ['sudo', 'command'], ['tail', 'command'],
    ['-n', 'flag'], ['/var/log/error.log', 'path'], ['|', 'operator'], ['grep', 'command'], ['"ERROR"', 'string'],
  ])
  assert.deepEqual(parts('[root@us15 ~]# ls -al'), [
    ['root@us15', 'host'], ['~', 'path'], ['ls', 'command'], ['-al', 'flag'],
  ])
  assert.deepEqual(parts('root@测试机:~# pwd'), [['root@测试机', 'host'], ['~', 'path'], ['pwd', 'command']])
  assert.deepEqual(parts('alpine:/etc# ls'), [['alpine', 'host'], ['/etc', 'path'], ['ls', 'command']])
  assert.deepEqual(parts('li@mac 项目 % echo "中文'), [
    ['li@mac', 'host'], ['项目', 'path'], ['echo', 'command'], ['"中文', 'string'],
  ])
  assert.deepEqual(parts('$ echo ERROR'), [['echo', 'command']])
  assert.deepEqual(parts('bash-5.2$ cat --help'), [['cat', 'command'], ['--help', 'flag']])
  assert.deepEqual(parts('LANG="zh_CN" ls --ignore=/tmp', 'command'), [
    ['LANG', 'key'], ['"zh_CN"', 'string'], ['ls', 'command'], ['--ignore', 'flag'], ['/tmp', 'path'],
  ])
  assert.deepEqual(parts("NAME=app echo '$NAME' && echo $NAME # OK", 'command'), [
    ['NAME', 'key'], ['echo', 'command'], ["'$NAME'", 'string'], ['&&', 'operator'],
    ['echo', 'command'], ['$NAME', 'value'], ['# OK', 'comment'],
  ])
})

test('recognized listings use permission bits or explicit classification suffixes', () => {
  const { mode } = scanLine('root@us15:~# ls -F')
  assert.equal(mode, 'list')
  assert.deepEqual(parts('config/   deploy*   README.md   plain', mode), [
    ['config/', 'path'], ['deploy*', 'exec'], ['README.md', 'flag'],
  ])
  assert.deepEqual(parts('-rw-r--r-- 1 ops staff 10 2026-12-28 12:30 app.json', mode), [['app.json', 'flag']])
  for (const [bits, kind] of [['drwxr-xr-x','path'], ['-rwxr-xr-x','exec'], ['-rw-r--r--','']]) {
    assert.deepEqual(parts(bits + ' 1 ops staff 10 Jun 10 12:30 file with spaces'),
      kind ? [['file with spaces', kind]] : [])
  }
  assert.equal(scanLine('root@us15:~# tail app.log', mode).mode, '')
})

test('levels, time stamps, plain filenames and unrelated prose', () => {
  assert.deepEqual(parts('[2026-01-21T12:01:02.031Z] ERROR: timeout'), [
    ['[2026-01-21T12:01:02.031Z]', 'time'], ['ERROR', 'error'],
  ])
  assert.deepEqual(parts('09:41:04 WARN   slow'), [['09:41:04', 'time'], ['WARN', 'warn']])
  assert.deepEqual(parts('FAILED FATAL [WARNING] SUCCESS OK'), [
    ['FAILED', 'error'], ['FATAL', 'error'], ['WARNING', 'warn'], ['SUCCESS', 'success'], ['OK', 'success'],
  ])
  assert.deepEqual(parts('error: connection lost'), [['error', 'error']])
  assert.deepEqual(parts('{"level":"ERROR","message":"OK"}'), [
    ['"level"', 'key'], ['"ERROR"', 'error'], ['"message"', 'key'], ['"OK"', 'string'],
  ])
  assert.deepEqual(parts('error.log /var/log/warn SUCCESS.txt failed_jobs BOOK 0 errors'), [])
  assert.deepEqual(parts('0 failed, 14 OK, no error'), [['OK', 'success']])
  assert.deepEqual(parts('failed=0 warn=0 error: false'), [])
  assert.deepEqual(parts('10 failed, 1 warning, failed=1'), [
    ['failed', 'error'], ['warning', 'warn'], ['failed', 'error'],
  ])
  assert.deepEqual(parts('09:41:04 [警告] 请求超时'), [['09:41:04', 'time'], ['警告', 'warn']])
  assert.deepEqual(parts('09:41:04.0 ERROR timeout'), [['09:41:04.0', 'time'], ['ERROR', 'error']])
  assert.deepEqual(parts('错误：连接中断'), [['错误', 'error']])
  assert.deepEqual(parts('【成功】已保存'), [['成功', 'success']])
  assert.deepEqual(parts('部署成功，没有错误，0 失败'), [])
  assert.deepEqual(parts('这一行是普通的终端输出'), [])
})

test('file context stops at the following prompt, including a change of file type', () => {
  const config = scanLine('ops@host:~$ cat "应用配置.yaml"').mode
  assert.equal(config, 'config')
  assert.deepEqual(parts('  enabled: true # active', config), [
    ['enabled', 'key'], ['true', 'value'], ['# active', 'comment'],
  ])
  assert.deepEqual(parts('{"name":"a\\"b","port":8000,"debug":false}'), [
    ['"name"', 'key'], ['"a\\"b"', 'string'], ['"port"', 'key'], ['8000', 'value'],
    ['"debug"', 'key'], ['false', 'value'],
  ])
  const shell = scanLine('ops@host:~$ head -n 20 start.sh', config).mode
  assert.equal(shell, 'shell')
  assert.deepEqual(parts('# do not treat as a root prompt', shell), [['# do not treat as a root prompt', 'comment']])
  assert.deepEqual(parts('  echo "ready"', shell), [['echo', 'command'], ['"ready"', 'string']])
  assert.equal(scanLine('ops@host:~$ ', shell).mode, '')
  assert.equal(outputMode('cat data.yaml | wc -l'), '')
  assert.equal(outputMode('sudo /bin/cat ./app.json'), 'config')
  assert.deepEqual(parts('  listen 8080;', outputMode('cat nginx.conf')), [['listen', 'key'], ['8080', 'value']])
  assert.deepEqual(parts('x'.repeat(100000) + ' ERROR'), [])
})

test('file output distinguishes addresses, diagnostics and a bare root prompt from comments', () => {
  const mode = scanLine('# cat app.yaml').mode
  assert.equal(contextHint('# cat app.yaml'), mode)
  assert.deepEqual(parts('url: https://example.com:8443/v1', mode), [
    ['url', 'key'], ['https://example.com:8443/v1', 'path'],
  ])
  assert.deepEqual(parts('path: /var/lib/data # mount', mode), [
    ['path', 'key'], ['/var/lib/data', 'path'], ['# mount', 'comment'],
  ])
  assert.deepEqual(parts('cat: app.yaml: No such file or directory', mode), [['No such file or directory', 'error']])
  assert.deepEqual(parts('ls: cannot open directory /app: Permission denied', 'list'), [['Permission denied', 'error']])
  assert.deepEqual(parts('message: "Permission denied"', mode), [['message', 'key'], ['"Permission denied"', 'string']])
  assert.deepEqual(parts('# sample config', mode), [['# sample config', 'comment']])
  assert.equal(contextHint('# sample config'), undefined)
  const next = scanLine('# tail -f app.log', mode)
  assert.equal(next.mode, '')
  assert.equal(contextHint('# tail -f app.log'), next.mode)
  assert.deepEqual(parts('09:41:02 ERROR closed', next.mode), [['09:41:02', 'time'], ['ERROR', 'error']])
})

test('service state, log time and zero counters stay distinct', () => {
  const mode = outputMode('systemctl status api')
  assert.equal(outputMode('systemctl-wrapper status api'), '')
  assert.deepEqual(parts('     Active: active (running) since Tue 2026-12-29 10:15:08 CST', mode), [
    ['Active', 'key'], ['active', 'success'], ['2026-12-29 10:15:08', 'time'],
  ])
  assert.deepEqual(parts(' Active: failed (Result: exit-code)', mode), [['Active', 'key'], ['failed', 'error']])
  assert.deepEqual(parts(' Active: inactive (dead)', mode), [['Active', 'key'], ['inactive', 'value']])
  assert.deepEqual(parts('Dec  9 10:16:02 web-01 api[231]: WARN slow', mode), [
    ['Dec  9 10:16:02', 'time'], ['WARN', 'warn'],
  ])
  assert.deepEqual(parts('2026/12/29 10:16:02 ERROR timeout'), [['2026/12/29 10:16:02', 'time'], ['ERROR', 'error']])
  assert.deepEqual(parts('failed: 0.0 warning=0.00 0.0 failed'), [])
  assert.deepEqual(parts('failed: 0.03 error=0.001'), [['failed', 'error'], ['error', 'error']])
})

test('ping and df label only the relevant fields of their own output', () => {
  const ping = outputMode('ping -c 3 edge.example')
  assert.equal(scanLine('# ping -c 2 edge.example', 'config').mode, 'ping')
  assert.equal(contextHint('# df -h'), 'disk')
  const reply = '64 bytes from edge.example (192.0.2.15): icmp_seq=1 ttl=56 time=8.94 ms'
  assert.deepEqual(parts(reply, ping), [['8.94 ms', 'value']])
  assert.deepEqual(parts('64 bytes from localhost: icmp_seq=0 ttl=64 time<1 ms', ping), [['1 ms', 'value']])
  for (const [loss, kind] of [['0', 'success'], ['0.0', 'success'], ['33.3', 'warn'], ['100', 'error']]) {
    const label = loss + '% packet loss'
    assert.deepEqual(parts('3 packets transmitted, 2 received, ' + label + ', time 2032ms', ping), [[label, kind]])
  }
  const disk = outputMode('LANG=C df -h')
  const line = '/dev/vda1        80G   31G   49G  39% /srv/user data'
  assert.deepEqual(parts(line, disk), [['39%', 'value'], ['/srv/user data', 'path']])
  assert.deepEqual(parts('/dev/vda1 ext4 80G 31G 49G 39% /srv/user data', outputMode('df -hT')),
    [['39%', 'value'], ['/srv/user data', 'path']])
  assert.deepEqual(parts(line), [])
  assert.deepEqual(parts(reply, scanLine('ops@host:~$ echo ok', ping).mode), [])
  assert.deepEqual(parts('normal update time=0.1ms', ping), [])
  assert.equal(outputMode('df -h | tail'), '')
})

test('ping summaries pair the average with its value and distinguish missed replies', () => {
  const ping = outputMode('ping6 -c 3 edge.example')
  for (const [summary, avg] of [
    ['rtt min/avg/max/mdev = 8.893/8.916/8.939/0.023 ms', '8.916'],
    ['round-trip min/avg/max/stddev = 0.050/0.057/0.063/0.007 ms', '0.057'],
    ['round-trip min/avg/max = 10,25/10,36/11,01 ms', '10,36'],
  ]) {
    assert.deepEqual(parts(summary, ping), [['avg', 'key'], [avg, 'value']])
    assert.deepEqual(parts(summary), [])
  }
  assert.deepEqual(parts('rtt min/avg/max/mdev = 1/2', ping), [])
  assert.deepEqual(parts('Request timeout for icmp_seq 3', ping), [['Request timeout', 'warn']])
  const unreachable = 'From 192.0.2.1 icmp_seq=3 Destination Host Unreachable'
  assert.deepEqual(parts(unreachable, ping), [['Destination Host Unreachable', 'error']])
  assert.deepEqual(parts(unreachable), [])
  assert.deepEqual(parts('Request timeout for upload', ping), [])
})

test('configuration keys support Unicode and file timestamps stay outside filenames', () => {
  const mode = outputMode('cat service.yaml')
  assert.deepEqual(parts('  数据库:', mode), [['数据库', 'key']])
  assert.deepEqual(parts('  只读: true', mode), [['只读', 'key'], ['true', 'value']])
  assert.deepEqual(parts('  只读: true'), [['只读', 'key'], ['true', 'value']])
  assert.deepEqual(parts('提示：任务成功'), [])
  assert.deepEqual(parts('服务.名称: "开发环境"', mode), [['服务.名称', 'key'], ['"开发环境"', 'string']])
  assert.deepEqual(parts('设置时间: 09:40:03', mode), [['设置时间', 'key'], ['09:40:03', 'time']])
  assert.deepEqual(parts('bind: 127.0.0.1:8080', mode), [['bind', 'key'], ['127.0.0.1:8080', 'value']])
  assert.deepEqual(parts('-rwxr-xr-x 1 demo demo 273 2026-12-29 10:54:03.121 +0800 deploy.sh', 'list'),
    [['deploy.sh', 'exec']])
})

test('HTTP outcomes use the status field, not words in a URL or a user agent', () => {
  const stamp = '[29/Dec/2026:09:40:01 +0800]'
  const log = '2001:db8::3 - - ' + stamp + ' "GET /search?q=ERROR HTTP/1.1" 200 91 "-" "WARN"'
  assert.deepEqual(parts(log), [[stamp, 'time'], ['200', 'success']])
  for (const [code, kind] of [['101', 'key'], ['204', 'success'], ['304', 'key'], ['429', 'warn'], ['502', 'error']]) {
    assert.deepEqual(parts('HTTP/2 ' + code), [[code, kind]])
    assert.deepEqual(parts('< HTTP/1.1 ' + code + ' reason'), [[code, kind]])
  }
  assert.deepEqual(parts('HTTP/2 5020'), [])
  assert.deepEqual(parts('request took 503 ms'), [])
  assert.deepEqual(parts('curl: (28) Operation timed out'), [['curl: (28)', 'error']])
  assert.deepEqual(parts('message: "HTTP/2 502"', 'config'), [['message', 'key'], ['"HTTP/2 502"', 'string']])
})

test('informational levels stay subtle and only mark a log label', () => {
  assert.deepEqual(parts('09:40:05 INFO  正在连接'), [['09:40:05', 'time'], ['INFO', 'key']])
  assert.deepEqual(parts('[DEBUG] request'), [['DEBUG', 'comment']])
  assert.deepEqual(parts('2026-12-29T09:40:05Z [INFO] ready'), [['2026-12-29T09:40:05Z', 'time'], ['INFO', 'key']])
  assert.deepEqual(parts('INFO.txt debug.log /etc/info'), [])
  assert.deepEqual(parts('see INFO for details'), [])
  assert.deepEqual(parts('DEBUG: false', 'config'), [['DEBUG', 'key'], ['false', 'value']])
})

test('sudo arguments and environment wrappers keep the actual command and output type', () => {
  const cmd = 'sudo -n -u app cat /etc/service.env'
  assert.deepEqual(parts(cmd, 'command'), [['sudo', 'command'], ['-n', 'flag'], ['-u', 'flag'],
    ['app', 'value'], ['cat', 'command'], ['/etc/service.env', 'path']])
  for (const [text, mode] of [
    [cmd, 'config'], ['sudo --user=root /bin/df -h', 'disk'], ['sudo -E systemctl status api', 'service'],
    ['/usr/bin/env -u DEBUG LANG=C /bin/ls -l', 'list'], ["sudo --user 'app' cat .env", 'config'],
    ['env LOG_LEVEL=debug sudo -n ping -c 2 host', 'ping'], ['sudo -u cat echo OK', ''],
    ['command -v ls', ''], ['sudo -u web cat x.sh | head', ''],
  ]) {
    assert.equal(outputMode(text), mode, text)
    assert.equal(scanLine('$ ' + text).mode, mode, text)
    assert.equal(contextHint('$ ' + text), mode, text)
  }
  assert.deepEqual(parts('/usr/bin/env LANG=C /bin/ls -la', 'command'),
    [['/usr/bin/env', 'command'], ['LANG', 'key'], ['/bin/ls', 'command'], ['-la', 'flag']])
})

test('configuration values keep relative paths and media types in one piece', () => {
  assert.deepEqual(parts('path: 日志/api/server.log', 'config'), [['path', 'key'], ['日志/api/server.log', 'path']])
  assert.deepEqual(parts('Content-Type: application/json'), [['Content-Type', 'key'], ['application/json', 'value']])
  assert.deepEqual(parts('image: registry.example.org:5000/team/api:2.0', 'config'),
    [['image', 'key'], ['registry.example.org:5000/team/api:2.0', 'path']])
  assert.deepEqual(parts('level: INFO', 'config'), [['level', 'key'], ['INFO', 'key']])
  assert.deepEqual(parts('{"level":"DEBUG","message":"INFO"}'),
    [['"level"', 'key'], ['"DEBUG"', 'comment'], ['"message"', 'key'], ['"INFO"', 'string']])
})
