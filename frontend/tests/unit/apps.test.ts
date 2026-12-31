import { test } from 'node:test'
import assert from 'node:assert/strict'
import type { Site } from '../../src/api/resources.ts'
import { dockerPortLabels } from '../../src/utils/dockerPorts.ts'
import { sortSites } from '../../src/utils/siteOrder.ts'

test('Docker 双栈通配映射合并，保留指定网卡和协议并稳定排序', () => {
  const base = { publicPort: 8080, privatePort: 80, type: 'tcp' }
  const ports = [
    { ...base, ip: '::' }, { ...base, ip: '0.0.0.0' }, { ...base, ip: '127.0.0.1' },
    { ...base, ip: '::1' }, { ...base, ip: '', type: 'udp' }, { ...base, ip: '', publicPort: 0 },
  ]
  const labels = dockerPortLabels(ports)
  assert.deepEqual(labels, dockerPortLabels([...ports].reverse()))
  assert.equal(labels.length, 5)
  assert.deepEqual(new Set(labels.map(x => x.label)), new Set([
    '8080→80(tcp)', '8080→80(udp)', '127.0.0.1:8080→80(tcp)', '[::1]:8080→80(tcp)', '→80(tcp)',
  ]))
  assert.deepEqual(dockerPortLabels(), [])
})

test('全部网站保持维护优先、同级稳定排序，不改动接口返回顺序', () => {
  const rows = [
    { id: 1, disabled: true }, { id: 2, check: { status: 'online' } },
    { id: 3, check: { status: 'offline' } }, { id: 4, maintenance: true }, { id: 5 }, { id: 6, enabled: false },
  ] as Site[]
  assert.deepEqual(sortSites(rows).map(r => r.id), [4, 3, 5, 2, 1, 6])
  assert.deepEqual(rows.map(r => r.id), [1, 2, 3, 4, 5, 6])
})
