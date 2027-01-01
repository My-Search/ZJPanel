import { test } from 'node:test'
import assert from 'node:assert/strict'
import { terminalHosts } from '../../src/features/hosts/hostList.ts'

const host = (patch: Record<string, unknown>) => ({ id: 1, name: 'h', local: false, online: false, host: '', ...patch }) as any

test('终端与证书页主机清单排除本机和无地址的离线占位主机', () => {
  const list = [
    host({ id: 1, local: true, host: '127.0.0.1', online: true }),
    host({ id: 2, host: '10.0.0.2', online: false }),
    host({ id: 3, host: '', online: true }),
    host({ id: 4, host: '   ', online: false }),
  ]
  assert.deepEqual(terminalHosts(list).map(h => h.id), [2, 3])
  assert.deepEqual(terminalHosts(null), [])
})
