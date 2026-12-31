import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  accessChanged, affectedBindings, copyBundle, defaults, effectiveRules, forwardAllow, subtractRules, type Effective,
} from '../../src/components/firewall/policy.ts'

const policy = { enabled: true, confirmTimeoutSec: 180, settings: defaults() }
const rule = { id: 6, portSpec: '8000-8010', protocol: 'both', enabled: true, sourceCidr: '192.0.2.1, 192.0.2.2', comment: 'demo' }

test('预览不修改原策略，按管理入口、协议和端口段边界计算影响', () => {
  const before = copyBundle(policy, [rule])
  const draft = copyBundle(policy, [rule])
  draft.rules[0]!.enabled = false
  draft.policy.settings.ssh.mode = 'internal'
  assert.equal(policy.settings.ssh.mode, '')
  assert.equal(rule.enabled, true)
  assert.ok(accessChanged(before.policy.settings, draft.policy.settings))
  const bound = { tcp: [22, 443, 8000, 8010, 8011], udp: [8001, 9000] }
  assert.deepEqual(affectedBindings(before, draft, bound, [22], 9000), ['TCP 22', 'TCP 8000', 'TCP 8010', 'UDP 8001'])
  const off = { ...before, policy: { ...policy, enabled: false } }
  assert.deepEqual(affectedBindings(before, off, { tcp: [22, 443, 9000] }, [22], 9000), ['TCP 443'])
})

test('快照比较忽略数据库 ID、排序号及来源顺序，但保留重复行和启停差异', () => {
  const equivalent = { ...rule, id: 77, order: 100, sourceCidr: '192.0.2.2\n192.0.2.1' }
  assert.deepEqual(subtractRules([rule, rule], [equivalent]), [rule])
  assert.deepEqual(subtractRules([rule], [{ ...rule, enabled: false }]), [rule])
})

const applied: Effective = {
  ...policy, revision: 4, panelPort: 9000, sshPorts: [22, 8001], hits: { 1: { packets: 2, bytes: 90 } },
  settings: { ...defaults(), ssh: { mode: 'internal', sources: '' } },
  rules: [
    { ...rule, protocol: 'tcp', portSpec: '22', sourceCidr: '' },
    { ...rule, portSpec: '22', sourceCidr: '' },
    { ...rule, portSpec: '' }, rule, { ...rule, enabled: false },
  ],
}

test('实际放行清单剔除被管理策略覆盖的 TCP，保留 UDP 和原始命中序号', () => {
  const allowed = effectiveRules(applied)
  assert.deepEqual(allowed.map(x => [x.protocol, x.portSpec, x.excluded]), [
    ['udp', '22', []], ['both', '', [22, 8001]], ['both', '8000-8010', [8001]],
  ])
  assert.equal(allowed[0]?.hits?.packets, 2)
  assert.deepEqual(effectiveRules({ ...applied, enabled: false }), [])
})

test('回滚后按真实快照估算 SSH 限制和面板端口变化，不只比较未生效草稿', () => {
  const draft = copyBundle(policy, [rule])
  assert.deepEqual(affectedBindings(draft, draft, { tcp: [22, 9000, 9443] }, [22], 9443, applied), ['TCP 22', 'TCP 9000', 'TCP 9443'])
})

test('独立放行分清地址族、目的地址和来源，未知格式不能推断成公网放行', () => {
  assert.deepEqual(forwardAllow('ip6 daddr 2001:db8::1 ip6 saddr { 2001:db8::5, 2001:db8::6 } tcp dport 8080 accept'), {
    family: 'IPv6', destination: '2001:db8::1', source: '{ 2001:db8::5, 2001:db8::6 }', protocol: 'tcp', port: '8080',
  })
  assert.equal(forwardAllow('meta nfproto ipv4 udp dport 8080 accept')?.family, 'IPv4')
  assert.equal(forwardAllow('iifname "wan0" tcp dport 8080 accept'), null)
})
