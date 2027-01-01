import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  detectors, defaultRuleMode, effectiveSiteProfile, ensureSiteProfile, inheritSitePolicy, profileRuleMode,
  setRuleMode, siteHasCustomPolicy, policyDraftIncomplete, type Policy, type Profile,
} from '../../src/components/edgeWaf.ts'

function profile(mode: Profile['mode'] = 'block'): Profile {
  return {
    mode, parseMode: 'observe', bodyLimitMode: 'off', timeoutMode: 'off', inspection: 'off',
    bodyKB: 1024, files: -1, fileKB: 0, extensions: [], rate: 0, burst: 15, banSeconds: 60,
    onLimit: 'limit', adaptive: false, ruleModes: { 910200: 'block' },
  }
}

function policy(): Policy {
  return { default: 'off', profiles: { off: profile('off'), standard: profile('block') }, sites: {}, routes: [], exceptions: [], rules: [], groups: {} }
}

test('默认识别项动作区分精确攻击与易误判启发式项', () => {
  assert.equal(defaultRuleMode(910200), 'block')
  assert.equal(defaultRuleMode(910120), 'block')
  assert.equal(defaultRuleMode(910100), 'observe')
  assert.equal(defaultRuleMode(910250), 'observe')
  assert.equal(Object.keys(detectors).filter(id => defaultRuleMode(Number(id)) === 'block').length, 7)
  assert.equal(defaultRuleMode(910290), 'observe')
  assert.equal(defaultRuleMode(910300), 'observe')
  assert.equal(defaultRuleMode(910310), 'observe')
  const p = profile()
  assert.equal(profileRuleMode(p, 910210), 'block')
  p.ruleModes![910200] = 'off'
  assert.equal(profileRuleMode(p, 910200), 'off')
  setRuleMode(p, 910290, 'block')
  assert.equal(profileRuleMode(p, 910290), 'block')
  assert.deepEqual(p.ruleModes, { 910200: 'off', 910290: 'block' })
})

test('站点默认跟随全局，单独配置深拷贝后互不影响，恢复继承后重新跟随', () => {
  const c = policy()
  c.default = 'standard'
  assert.equal(siteHasCustomPolicy(c, 'a.example.org'), false)
  assert.equal(effectiveSiteProfile(c, 'a.example.org'), c.profiles.standard)
  assert.equal(profileRuleMode(effectiveSiteProfile(c, 'a.example.org'), 910300), 'observe')

  const name = ensureSiteProfile(c, 'a.example.org')
  assert.notEqual(name, 'standard')
  assert.ok(name.length <= 48)
  assert.equal(siteHasCustomPolicy(c, 'a.example.org'), true)
  c.profiles[name]!.mode = 'observe'
  c.profiles[name]!.bodyLimitMode = 'block'
  setRuleMode(c.profiles[name]!, 910200, 'observe')
  assert.equal(c.profiles.standard!.mode, 'block')
  assert.equal(c.profiles.standard!.bodyLimitMode, 'off')
  assert.equal(c.profiles.standard!.ruleModes![910200], 'block')
  assert.equal(effectiveSiteProfile(c, 'b.example.org'), c.profiles.standard)

  inheritSitePolicy(c, 'a.example.org')
  assert.equal(c.sites['a.example.org'], undefined)
  assert.equal(c.profiles[name], undefined)
  assert.equal(effectiveSiteProfile(c, 'a.example.org'), c.profiles.standard)
})

test('共享命名策略在单站编辑前自动拆分，恢复继承不删除其他站点仍引用的配置', () => {
  const c = policy()
  c.profiles.shared = profile('observe')
  c.sites = { 'a.example.org': 'shared', 'b.example.org': 'shared' }
  c.routes = [{ site: 'a.example.org', prefix: '/admin', method: '', profile: 'shared' }]

  const own = ensureSiteProfile(c, 'a.example.org')
  assert.notEqual(own, 'shared')
  assert.equal(c.sites['b.example.org'], 'shared')
  assert.equal(c.profiles.shared!.mode, 'observe')

  inheritSitePolicy(c, 'a.example.org')
  assert.equal(c.sites['a.example.org'], undefined)
  inheritSitePolicy(c, 'b.example.org')
  assert.equal(c.profiles.shared!.mode, 'observe', '路由仍引用 shared，不能删除')
  assert.equal(siteHasCustomPolicy(c, 'b.example.org'), false)
})

test('大量站点生成合法且唯一的 profile 名，重复开关复用隔离副本', () => {
  const c = policy()
  const names = new Set<string>()
  for (let i = 0; i < 40; i++) {
    const domain = `site-${i}.very-long-domain-name-for-waf.example.org`
    const name = ensureSiteProfile(c, domain)
    assert.match(name, /^[a-zA-Z0-9_-]{1,48}$/)
    names.add(name)
    assert.equal(ensureSiteProfile(c, domain), name)
  }
  assert.equal(names.size, 40)
})

test('平铺编辑时的半成品草稿不触发提交，补全后恢复可保存', () => {
  const c = policy()
  assert.equal(policyDraftIncomplete(c), false)
  c.rules.push({ name: '', group: '', priority: 100, site: '', prefix: '/', method: '', ipGroup: '', country: '', asn: 0, hours: [], agent: '', client: '', action: 'log', disabled: false })
  assert.equal(policyDraftIncomplete(c), true)
  c.rules[0]!.name = 'ok'
  assert.equal(policyDraftIncomplete(c), false)
  c.profiles.standard!.riskThreshold = 8
  assert.equal(policyDraftIncomplete(c), true)
  c.profiles.standard!.riskAction = 'deny'
  assert.equal(policyDraftIncomplete(c), false)
  c.groups.empty = []
  assert.equal(policyDraftIncomplete(c), true)
})
