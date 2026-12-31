import { test } from 'node:test'
import assert from 'node:assert/strict'
import { isNumber, metricTone, samplePhase, usage } from '../../src/shared/ui/metrics.ts'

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
