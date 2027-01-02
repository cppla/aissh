import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const file = new URL('../../web/metrics.js', import.meta.url)
const { hostUsage } = await import('data:text/javascript;base64,' + readFileSync(file).toString('base64'))

test('SSH resource colors require two consecutive readings over each threshold', () => {
  let previous
  for (const [value, expected] of [
    [80, ''], [81, ''], [95, 'medium'], [96, 'medium'], [100, 'high'], [95, 'medium'],
    [80, ''], [100, ''], [null, null], [100, ''], [100, 'high'], [0, ''],
  ]) {
    const reading = value === null ? {} : { cpu: value, total_kib: 102400, available_kib: (100 - value) * 1024 }
    previous = hostUsage(reading, previous)
    assert.equal(previous.cpu?.level ?? null, expected)
    assert.equal(previous.memory?.level ?? null, expected)
  }
})

test('missing SSH metrics are independent of valid zeroes and never turn into false readings', () => {
  for (const cpu of [undefined, null, -1, 101, 3.5, '50']) {
    const data = hostUsage({ cpu, total_kib: 524288, available_kib: 524288 })
    assert.equal(data.cpu, null)
    assert.equal(data.memory.value, 0)
    assert.match(data.memory.detail, /0 MiB \/ 512 MiB/)
  }
  for (const [total_kib, available_kib] of [[0, 0], [5, -1], [5, 6], [5, null], [5, 2.5], [2 ** 53, 0]]) {
    const data = hostUsage({ cpu: 0, total_kib, available_kib })
    assert.equal(data.cpu.value, 0)
    assert.equal(data.memory, null)
  }
  const full = hostUsage({ total_kib: 2 ** 30, available_kib: 0 })
  assert.equal(full.memory.value, 100)
  assert.match(full.memory.detail, /1 TiB \/ 1 TiB/)
})
