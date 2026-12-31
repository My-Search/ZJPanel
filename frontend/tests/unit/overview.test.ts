import { test } from 'node:test'
import assert from 'node:assert/strict'
import { certificateDays, expiring, failedSite, monitored, offline, priority } from '../../src/features/dashboard/health.ts'
import { isNumber, metricTone, samplePhase, usage } from '../../src/shared/ui/metrics.ts'
import type { Host, Site } from '../../src/api/resources.ts'

const site = (data: Partial<Site>): Site => ({ ssl: true, enabled: true, checkEnabled: true, ...data }) as Site

test('首帧缺失、无效采样和过期数据不能显示为当前值', () => {
  const now = Date.parse('2026-01-01T10:00:00Z')
  const time = new Date(now - 15000).toISOString()
  assert.equal(samplePhase(undefined, now, 15000, false), 'empty')
  assert.equal(samplePhase('invalid', now, 15000, true), 'error')
  assert.equal(samplePhase(time, now, 15000, false), 'ready')
  assert.equal(samplePhase(time, now + 1, 15000, false), 'stale')
  assert.equal(samplePhase(time, now, 15000, true), 'stale')
})

test('保留有效的零读数，缺测和无效总量不产生 0% 或 NaN', () => {
  assert.equal(usage(0, 100), 0)
  assert.equal(usage(1, 3), 33)
  for (const value of [undefined, NaN, Infinity, -1]) assert.equal(usage(value, 100), null)
  for (const value of [undefined, NaN, Infinity, 0, -1]) assert.equal(usage(10, value), null)
  assert.equal(isNumber('0'), false)
  assert.deepEqual([null, 0, 69.9, 70, 84.9, 85].map(metricTone), ['muted', 'ok', 'ok', 'warn', 'warn', 'critical'])
})

test('维护、停用和未开启探测的站点不计入异常及过期提醒', () => {
  const check = { status: 'offline', certDaysLeft: 0 }
  for (const account of [{ maintenance: true }, { enabled: false }, { disabled: true }, { checkEnabled: false }]) {
    const entry = site({ check, ...account })
    assert.equal(monitored(entry), false)
    assert.equal(failedSite(entry), false)
    assert.equal(expiring(entry), false)
  }
  for (const status of [undefined, 'checking', 'pending', 'unknown', 'online']) {
    assert.equal(failedSite(site({ check: { status } })), false)
  }
})

test('证书缺测、当天到期和 30 天边界；故障优先于证书提醒和维护', () => {
  const cert = (certDaysLeft?: number) => site({ check: { status: 'online', certDaysLeft } })
  assert.equal(certificateDays(cert(-1)), null)
  assert.equal(certificateDays(cert()), null)
  assert.equal(certificateDays(cert(0)), 0)
  assert.equal(certificateDays({ ...cert(1), ssl: false }), null)
  assert.equal(expiring(cert(30)), true)
  assert.equal(expiring(cert(31)), false)
  const failed = site({ check: { status: 'offline' } })
  const maintenance = site({ maintenance: true })
  const rows = [cert(31), maintenance, cert(0), failed]
  assert.deepEqual(rows.sort((a, b) => priority(a) - priority(b)), [failed, cert(0), maintenance, cert(31)])
})

test('只统计已认领且明确离线的远程主机', () => {
  const host = { claimed: true, online: false, agentStatus: 'offline', local: false } as Host
  assert.equal(offline(host), true)
  for (const values of [{ claimed: false }, { local: true }, { online: true }, { agentStatus: 'none' }, { agentStatus: 'pending' }, { agentStatus: 'uninstalled' }]) {
    assert.equal(offline({ ...host, ...values }), false)
  }
})
