import { expect, test, type Page } from '@playwright/test'
import type { Policy } from '../../src/components/edgeWaf'

type Submission = { revision: number; config: Policy & { days?: number } }

const site = 'docs.example.org'
const standard = {
  mode: 'observe', parseMode: 'observe', inspection: 'off', bodyLimitMode: 'off', timeoutMode: 'off', failOpen: true, bodyKB: 1024, fileKB: 0, files: -1, extensions: [],
  rate: 0, burst: 15, banSeconds: 60, onLimit: 'limit', adaptive: false,
}
const config = {
  default: 'standard', profiles: { standard }, sites: {},
  routes: [], groups: { office: ['10.0.0.0/8'] }, rules: [], exceptions: [],
}
const state = {
  config, revision: 2, running: 2, ready: true, active: true, configured: true, sites: [{ domain: site }],
  worker: { online: true, queue: 0, errors: 0, lastMicros: 122 }, history: [],
}
const api: Record<string, unknown> = {
  '/api/auth/status': { initialized: true, loggedIn: true, username: 'admin' },
  '/api/settings/locale': { initialized: true, mode: 'manual', locale: 'zh-CN' },
  '/api/settings/timezone': { initialized: true, timezone: 'Asia/Shanghai' },
  '/api/update/current': { version: '1.0.0' }, '/api/plugins/menu': [],
  '/api/security/overview': { level: 'normal', events: [] }, '/api/security/policy': { enabled: true, autoBan: false },
  '/api/waf/view': { config: { settings: { enabled: true, blockMode: 'observe' }, rules: [] }, stats: {} },
  '/api/security/dryrun': { requests: 4, ips: 1, okPct: 25 }, '/api/security/block/ip': { ok: true },
  '/api/waf/hits': [], '/api/waf/edge/view': { ...state, history: [{ id: 1, createdAt: '2026-11-01T00:00:00Z' }] },
  '/api/waf/edge/coverage': { ...state, sites: [{ domain: site, mode: 'observe', inspection: 'off', enabled: true, include: 'present', http: 2, https: 9, http2: 3, bodies: 2, inspected: 1, http2Inspected: 1, rewritten: 4, skipped: 1, last: 1793491200 }] },
  '/api/waf/edge/versions/1': { ...config, profiles: { standard: { ...standard, bodyKB: 4096 } } },
  '/api/waf/edge/simulate': { outcome: 'wouldDeny', status: 403, reason: 'sqli', ruleIds: '910200', location: 'json' },
  '/api/waf/edge/preview': { samples: 12, matches: 3, wouldDeny: 2, successful: 1 },
  '/api/waf/edge/replay': {
    wouldDeny: 1, allowed: 0, off: 0, inspected: 1, partial: 0, labeled: 1, falsePositive: 1, falseNegative: 0,
    rows: [{ index: 1, profile: 'standard', action: 'deny', reason: 'custom', status: 403, custom: 'orders@3/review', expect: 'allow' }],
  },
  '/api/waf/edge/timeline': [{ source: 'edge', ip: '192.0.2.1', site, path: '/demo', method: 'GET', time: '2026-11-01T00:00:00Z', requestId: 'abcd', rule: '910200', reason: 'sqli', outcome: 'blocked', count: 1 }],
  '/api/waf/edge/report': { checks: 10, matches: 2, blocked: 1, unconfirmed: 1, reviews: 0, bans: 0 },
  '/api/waf/edge/log-counts': { timeline: 1, edge: 1 },
}

async function openWaf(page: Page, baseURL: string | undefined, param: string, onPublish: (data: Submission) => number | Promise<number>, overrides: Record<string, unknown> = {}) {
  const errors: string[] = []
  let revision = state.revision
  let packVersion = 1
  const event = {
    id: 'demo', site, ruleIds: '910200', rule: 910200, param, location: 'query', path: '/demo', method: 'POST',
    ip: '192.0.2.1', time: '2026-11-01T00:00:00Z', profile: 'standard', revision: 2, reason: 'sqli',
    outcome: 'requested', status: 403, review: '',
  }
  page.on('pageerror', e => errors.push(e.message))
  await page.routeWebSocket('**/*', () => {})
  await page.route('**/*', async route => {
    const req = route.request(), url = new URL(req.url())
    if (url.origin !== baseURL) return route.abort()
    if (!url.pathname.startsWith('/api/')) return route.continue()
    if (url.pathname.endsWith('/stream')) return route.fulfill({ status: 204 })
    if (url.pathname === '/api/waf/edge/health') return route.fulfill({ json: { ...state, revision } })
    if (url.pathname === '/api/waf/edge/events') return route.fulfill({ json: [event] })
    if (url.pathname === '/api/waf/edge/events/demo/review' && req.method() === 'PUT') {
      event.review = req.postDataJSON().reason
      return route.fulfill({ json: { ok: true } })
    }
    if (url.pathname === '/api/waf/edge/packs/import' && req.method() === 'POST') return route.fulfill({ json: req.postDataJSON() })
    if (url.pathname === '/api/waf/edge/packs' && req.method() === 'POST') {
      const body = req.postDataJSON()
      return route.fulfill({ json: { name: body.name, version: ++packVersion, rules: body.rules } })
    }
    if (url.pathname === '/api/waf/edge/packs/orders/1' && req.method() === 'GET') {
      return route.fulfill({ json: { name: 'orders', version: 1, rules: [{ name: 'legacy', group: '', priority: 100, site: '', prefix: '/x', method: '', ipGroup: '', country: '', asn: 0, hours: [], agent: '', client: '', action: 'deny', disabled: false, conditions: [] }] } })
    }
    if (url.pathname === '/api/waf/edge/packs/orders' && req.method() === 'GET') {
      return route.fulfill({ json: Array.from({ length: packVersion }, (_, i) => packVersion - i) })
    }
    if (url.pathname === '/api/waf/edge/policy' && req.method() === 'PUT') {
      const status = await onPublish(req.postDataJSON())
      if (status === 409) return route.fulfill({ status, json: { code: 'waf.edge.stale', error: '策略版本过期' } })
      if (status !== 200) return route.fulfill({ status, json: { error: '策略发布失败' } })
      return route.fulfill({ json: { revision: ++revision } })
    }
    return route.fulfill({ json: overrides[url.pathname] ?? api[url.pathname] ?? {} })
  })
  await page.goto('/waf')
  return errors
}

for (const width of [1366, 390]) {
  test(`WAF ${width}: 简洁实时防护、改配置自动保存、日志标记误报并生成例外`, async ({ page, baseURL }) => {
    const writes: Submission[] = []
    let conflictNext = false
    await page.setViewportSize({ width, height: 900 })
    const errors = await openWaf(page, baseURL, 'title', payload => {
      writes.push(payload)
      return conflictNext ? 409 : 200
    })
    // 实时防护页只保留配置，不再有导出/预演/发布等操作按钮
    await expect(page.getByRole('tab')).toHaveCount(4)
    await expect(page.getByRole('tab', { name: '事后防护（封禁IP）' })).toBeVisible()
    await page.getByRole('tab', { name: '实时防护', exact: true }).click()
    await expect(page.getByRole('navigation', { name: '实时防护导航' })).toHaveCount(0)
    await expect(page.getByText('全局防护策略', { exact: true })).toBeVisible()
    await expect(page.locator('.quick-config-card').getByText('CC 防护', { exact: true })).toBeVisible()
    await expect(page.getByText('拦截日志')).toHaveCount(0)
    await expect(page.getByRole('button', { name: '更多' })).toHaveCount(0)
    await page.locator('.side-link[data-view="verify"]').click()
    await expect(page.locator('.verify-policy-card').getByRole('button', { name: '流量预演' })).toBeVisible()
    await expect(page.getByRole('button', { name: '验证并发布' })).toHaveCount(0)
    await expect(page.locator('.history-policy-card').getByText('历史版本', { exact: true })).toBeVisible()
    await page.locator('.side-link[data-view="policy"]').click()
    await expect(page.getByText('高级设置')).toHaveCount(0)
    await expect(page.getByText('保留天数')).toHaveCount(0)
    await expect(page.getByText('运行明细')).toHaveCount(0)
    // 规则例外默认收纳
    await expect(page.getByPlaceholder('参数名')).toHaveCount(0)
    const bodyLimit = page.locator('.quick-config-card .ant-form-item').filter({ hasText: '正文上限' }).locator('.ant-input-number-input')
    await expect(bodyLimit).toHaveValue('1024')
    await bodyLimit.fill('2048')
    await expect.poll(() => writes.length).toBe(1)
    expect(writes[0].config.profiles.standard.bodyKB).toBe(2048)
    expect(writes[0].revision).toBe(2)
    // 改 CC 限速后自动保存生效（无发布按钮）
    const rate = page.locator('.quick-config-card .ant-form-item').filter({ hasText: '单源每秒请求数' }).locator('.ant-input-number-input')
    await rate.fill('10')
    await expect.poll(() => writes.length).toBe(2)
    expect(writes[1].revision).toBe(3)
    expect(Number(writes[1].config.profiles.standard.rate)).toBe(10)
    expect(writes[1].config.exceptions).toEqual([])
    expect(writes[1].config.days).toBeUndefined()
    // 「防护日志」是下拉 Tab：三个入口都显示数量，实时防护日志里直接标记误报
    await page.getByRole('tab', { name: /防护日志/ }).click()
    await expect(page.getByRole('menuitem', { name: '事件时间线（1）' })).toBeVisible()
    await expect(page.getByRole('menuitem', { name: '实时防护日志（1）' })).toBeVisible()
    await page.getByRole('menuitem', { name: '实时防护日志' }).click()
    await expect(page.getByText('拦截日志')).toBeVisible()
    await expect(page.getByText(/已请求拒绝，待核实/)).toBeVisible()
    await page.getByRole('button', { name: '标记误报' }).click()
    await expect(page.getByRole('button', { name: '已标误报' })).toBeVisible()
    // 例外落在同一份配置上并自动保存
    await expect.poll(() => writes.length).toBe(3)
    expect(writes[2].revision).toBe(4)
    expect(writes[2].config.profiles.standard.bodyKB).toBe(2048)
    expect(writes[2].config.exceptions).toEqual([{ site, method: 'POST', path: '/demo', rule: 910200, arg: 'title', location: 'query' }])
    await page.getByRole('tab', { name: '实时防护', exact: true }).click()
    await expect(page.getByText('参数级例外 (1)')).toBeVisible()
    await expect(page.getByPlaceholder('参数名')).toHaveValue('title')
    await expect(page.getByPlaceholder('精确路径')).toHaveValue('/demo')
    // 另一窗口抢先发布：自动保存冲突时提示刷新并保留当前修改
    await page.locator('.side-link[data-view="policy"]').click()
    conflictNext = true
    await rate.fill('11')
    await expect.poll(() => writes.length).toBe(4)
    await expect(page.getByText(/已有新策略发布/)).toBeVisible()
    await expect(rate).toHaveValue('11')
    // 缓存的非活动标签不重复渲染提示；回到日志仍能看到未发布状态。
    await page.getByRole('tab', { name: /防护日志/ }).click()
    await page.getByRole('menuitem', { name: '实时防护日志' }).click()
    await expect(page.getByText('拦截日志')).toBeVisible()
    await expect(page.getByText(/已有新策略发布/)).toBeVisible()
    expect(errors).toEqual([])
  })
}

test('WAF：封禁预演和实际操作始终使用同一站点', async ({ page, baseURL }) => {
  const requests: { path: string; site: string; value: string }[] = []
  page.on('request', req => {
    const path = new URL(req.url()).pathname
    if (path === '/api/security/dryrun' || path === '/api/security/block/ip') {
      const { site, value } = req.postDataJSON()
      requests.push({ path, site, value })
    }
  })
  const errors = await openWaf(page, baseURL, 'q', () => 200)
  const card = page.locator('.ant-card').filter({ has: page.getByText('手动处置', { exact: true }) }).last()
  await card.getByPlaceholder(/IP 或 CIDR/).fill('192.0.2.5')
  await card.locator('.ban-scope .ant-select-selector').click()
  await page.locator('.ant-select-dropdown:visible .ant-select-item-option').filter({ hasText: site }).click()
  await card.getByRole('button', { name: /封\s*禁/ }).click()
  const confirm = page.locator('.ant-modal-confirm')
  await expect(confirm).toContainText(site)
  await confirm.getByRole('button', { name: '确认封禁' }).click()
  await expect.poll(() => requests).toEqual([
    { path: '/api/security/dryrun', site, value: '192.0.2.5' },
    { path: '/api/security/block/ip', site, value: '192.0.2.5' },
  ])
  expect(errors).toEqual([])
})

test('WAF：切换全局策略须确认，取消不会发布', async ({ page, baseURL }) => {
  const writes: Submission[] = []
  const errors = await openWaf(page, baseURL, 'q', payload => { writes.push(payload); return 200 })
  await page.getByRole('tab', { name: '实时防护', exact: true }).click()
  await page.locator('.side-link[data-view="templates"]').click()
  const card = page.locator('.template-library-card')
  await card.getByRole('button', { name: '复制为新策略' }).click()
  await card.getByPlaceholder(/名称：英文/).fill('api')
  await card.getByRole('button', { name: /添\s*加/ }).click()
  await card.locator('.ant-form-item').filter({ hasText: '检测超时/预算处置' }).locator('.ant-select-selector').click()
  await page.locator('.ant-select-dropdown:visible .ant-select-item-option').getByText('拦截', { exact: true }).click()

  await card.getByRole('button', { name: '设为全局策略' }).click()
  const confirm = page.locator('.ant-modal-confirm:visible')
  await expect(confirm).toContainText('从 standard 改为 api')
  await expect(confirm).toContainText('超时拒绝拦截：拦截')
  await confirm.getByRole('button', { name: /取\s*消/ }).click()
  await expect(confirm).toHaveCount(0)
  await page.waitForTimeout(800)
  expect(writes.some(w => w.config.default === 'api')).toBe(false)

  await card.getByRole('button', { name: '设为全局策略' }).click()
  await confirm.locator('.ant-btn-primary').click()
  await expect.poll(() => writes.at(-1)?.config.default).toBe('api')
  expect(writes.at(-1)!.config.profiles.api.timeoutMode).toBe('block')
  expect(writes.at(-1)!.config.profiles.api.failOpen).toBe(false)
  expect(errors).toEqual([])
})

test('WAF：站点默认跟随全局，单独配置隔离并恢复继承', async ({ page, baseURL }) => {
  const writes: Submission[] = []
  const ownConfig: Policy = JSON.parse(JSON.stringify(config))
  const view = { ...state, config: ownConfig, sites: [{ domain: site }, { domain: 'api.example.org' }] }
  const errors = await openWaf(page, baseURL, 'q', payload => { writes.push(payload); return 200 }, { '/api/waf/edge/view': view })
  await page.getByRole('tab', { name: '实时防护', exact: true }).click()

  const limitModeItem = page.locator('.quick-config-card .ant-form-item').filter({ hasText: '正文大小超限处置' })
  const timeoutModeItem = page.locator('.quick-config-card .ant-form-item').filter({ hasText: '检测超时/预算处置' })
  await expect(limitModeItem.locator('.ant-select-selection-item')).toHaveText('关闭')
  await expect(timeoutModeItem.locator('.ant-select-selection-item')).toHaveText('关闭')
  const modeItem = page.locator('.quick-config-card .ant-form-item').filter({ hasText: '实时检测模式' }).first()
  await modeItem.locator('.help-tip').hover()
  await expect(page.locator('.ant-tooltip:visible')).toContainText('下方所有规则都不拦截')
  await page.mouse.move(0, 0)
  await expect(page.locator('.detector-collapse .ant-collapse-header')).toContainText('预设：7 拦截 · 10 观察 · 0 关闭')
  await page.locator('.detector-collapse .ant-collapse-header').click()
  await expect(page.getByText(/实时检测模式当前为观察：下方所有命中当前只记录/)).toBeVisible()

  await page.locator('.scope-select .ant-select-selector').click()
  await page.locator('.ant-select-dropdown:visible .ant-select-item-option').filter({ hasText: 'api.example.org' }).click()
  await expect(page.locator('.scope-bar')).toContainText('跟随全局')
  await expect(limitModeItem.locator('.ant-select')).toHaveClass(/ant-select-disabled/)
  await page.locator('.side-link[data-view="coverage"]').click()
  const apiRow = page.locator('.site-policy-card .site-row').filter({ hasText: 'api.example.org' })
  await expect(apiRow).toContainText('跟随全局')
  await apiRow.getByRole('button', { name: /^单独配置/ }).click()
  await expect.poll(() => writes.length).toBe(1)
  const customName = writes[0].config.sites['api.example.org']
  expect(customName).toBeTruthy()
  expect(customName).not.toBe('standard')
  expect(writes[0].config.profiles.standard.bodyLimitMode).toBe('off')
  await expect(page.locator('.scope-bar')).toContainText('单独配置')

  await limitModeItem.locator('.ant-select-selector').click()
  await page.locator('.ant-select-dropdown:visible .ant-select-item-option').getByText('拦截', { exact: true }).click()
  await expect.poll(() => writes.length).toBe(2)
  expect(writes[1].config.profiles[customName].bodyLimitMode).toBe('block')
  expect(writes[1].config.profiles.standard.bodyLimitMode).toBe('off')
  expect(writes[1].config.profiles.standard.bodyKB).toBe(1024)

  await page.getByRole('button', { name: '恢复跟随全局' }).click()
  await expect.poll(() => writes.length).toBe(3)
  expect(writes[2].config.sites['api.example.org']).toBeUndefined()
  expect(writes[2].config.profiles[customName]).toBeUndefined()
  await expect(limitModeItem.locator('.ant-select-selection-item')).toHaveText('关闭')
  expect(errors).toEqual([])
})

test('WAF：误报备注成功但策略未发布时显示失败，保留例外草稿', async ({ page, baseURL }) => {
  const writes: number[] = []
  const pending = Promise.withResolvers<void>()
  const errors = await openWaf(page, baseURL, 'ticket[message]', async payload => {
    writes.push(payload.config.profiles.standard.bodyKB)
    if (payload.config.exceptions.length) return 503
    if (writes.length === 1) await pending.promise
    return 200
  })
  await page.getByRole('tab', { name: '实时防护', exact: true }).click()
  const limit = page.locator('.quick-config-card .ant-form-item').filter({ hasText: '正文上限' }).locator('input')
  await limit.fill('2048')
  await expect.poll(() => writes).toEqual([2048])
  // 发布尚未返回时恢复原值，也要用新版本再发布一次。
  await limit.fill('1024')
  pending.resolve()
  await expect.poll(() => writes).toEqual([2048, 1024])
  await page.getByRole('tab', { name: /防护日志/ }).click()
  await page.getByRole('menuitem', { name: '实时防护日志' }).click()
  await page.getByRole('button', { name: '标记误报' }).click()
  await expect(page.getByRole('button', { name: '已标误报' })).toBeVisible()
  await expect(page.getByText(/保存失败，请检查状态后重试/)).toBeVisible()
  await page.getByRole('tab', { name: '实时防护', exact: true }).click()
  await expect(page.getByPlaceholder('参数名')).toHaveValue('ticket[message]')
  await expect(page.getByText(/保存失败，请检查状态后重试/)).toBeVisible()
  expect(errors).toEqual([])
})

for (const width of [1366, 390]) {
  test(`WAF ${width}: 策略板块平铺在实时防护下、试算、历史版本与自动发布`, async ({ page, baseURL }, info) => {
    const writes: Submission[] = []
    await page.setViewportSize({ width, height: 900 })
    const errors = await openWaf(page, baseURL, 'q', payload => { writes.push(payload); return 200 })
    const button = (name: string) => page.getByRole('button', { name, exact: true })
    await expect(page.getByText(/1 个业务站点/)).toBeVisible()
    await button('检查站点').click()
    await expect(page.getByText(/HTTP\/2 3/)).toBeVisible()
    await page.screenshot({ path: info.outputPath('coverage.png') })
    await page.keyboard.press('Escape')
    await page.getByRole('tab', { name: '实时防护', exact: true }).click()

    await expect(button('策略管理')).toHaveCount(0)
    await expect(page.locator('.ant-drawer-content:visible')).toHaveCount(0)
    await expect(page.locator('.side-link')).toHaveCount(5)
    const viewCards: Record<string, string[]> = {
      policy: ['quick-config-card'],
      coverage: ['site-policy-card', 'route-policy-card'],
      access: ['access-policy-card', 'pack-policy-card'],
      templates: ['template-library-card'],
      verify: ['verify-policy-card', 'history-policy-card'],
    }
    for (const [key, classes] of Object.entries(viewCards)) {
      await page.locator(`.side-link[data-view="${key}"]`).click()
      for (const cls of classes) await expect(page.locator('.' + cls)).toBeVisible()
    }
    await page.locator('.side-link[data-view="policy"]').click()
    await expect(page.locator('.quick-config-card .ant-form-item-label').filter({ hasText: /^正文大小超限处置$/ })).toHaveCount(1)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
    await page.screenshot({ path: info.outputPath('inline.png') })

    const gcard = page.locator('.quick-config-card')
    await gcard.getByText('响应安全审计', { exact: true }).click()
    await gcard.locator('.ant-form-item').filter({ hasText: '检查响应头安全属性' }).locator('.ant-switch').click()
    await gcard.locator('.ant-form-item').filter({ hasText: '正文取样上限' }).locator('input').fill('4')

    await page.locator('.side-link[data-view="verify"]').click()
    const vcard = page.locator('.verify-policy-card')
    await vcard.getByRole('tab', { name: '批量重放' }).click()
    const samples = vcard.getByRole('textbox', { name: /条请求样本的 JSON 数组/ })
    const replay = page.waitForRequest(r => r.url().endsWith('/api/waf/edge/replay'))
    await vcard.getByRole('button', { name: '批量重放', exact: true }).click()
    const payload = (await replay).postDataJSON()
    expect(payload.config.profiles.standard).toMatchObject({ responseHeaders: true, responseKB: 4 })
    expect(payload.samples).toEqual([expect.objectContaining({ site, method: 'POST', expect: 'allow' })])
    await expect(vcard.getByText(/误拒绝 1/)).toBeVisible()
    await expect(vcard.getByText('orders@3/review')).toBeVisible()
    await samples.fill('[]')
    await expect(vcard.getByText('orders@3/review')).toHaveCount(0)
    await vcard.getByRole('button', { name: '批量重放', exact: true }).click()
    await expect(page.locator('.ant-message')).toContainText('条请求样本的 JSON 数组')
    await vcard.getByRole('tab', { name: '流量预演' }).click()
    await vcard.getByRole('button', { name: '流量预演', exact: true }).click()
    await expect(vcard.getByText(/预计拒绝 2/)).toBeVisible()
    await vcard.getByRole('tab', { name: '单次请求试算' }).click()
    await vcard.getByRole('button', { name: '单次请求试算', exact: true }).click()
    await expect(vcard.getByText(/910200/)).toBeVisible()
    await page.screenshot({ path: info.outputPath('editor.png'), fullPage: true })

    const hcard = page.locator('.history-policy-card')
    await hcard.locator('.row').filter({ hasText: '#1 ·' }).getByRole('button', { name: '载入并发布' }).click()
    const confirm = page.locator('.ant-modal-confirm:visible')
    await expect(confirm).toContainText('替换当前实时防护配置')
    await confirm.locator('.ant-btn-primary').click()
    await expect.poll(() => writes.at(-1)?.config.profiles.standard.bodyKB).toBe(4096)

    await page.locator('.side-link[data-view="access"]').click()
    const acard = page.locator('.access-policy-card')
    await acard.locator('.add-access-rule').click()
    await acard.getByRole('textbox', { name: '规则名称' }).fill('sample')
    await acard.getByRole('button', { name: '添加字段条件' }).click()
    await acard.getByPlaceholder('参数名').fill('X-Channel')
    await acard.getByPlaceholder('正则表达式').fill('^demo$')
    await expect.poll(() => writes.at(-1)?.config.rules.at(-1)?.conditions?.[0]?.pattern).toBe('^demo$')
    expect(writes.at(-1)!.config.rules.at(-1)!.conditions![0]!.name).toBe('X-Channel')
    await expect(page.locator('.ant-drawer-content:visible')).toHaveCount(0)

    await page.getByRole('tab', { name: /防护日志/ }).click()
    await page.getByRole('menuitem', { name: '事件时间线' }).click()
    await page.getByText('关联请求', { exact: true }).click()
    await expect(page.getByPlaceholder('Request ID')).toHaveValue('abcd')
    expect(errors).toEqual([])
  })
}

test('WAF：规则集导入、保存新版本、历史回滚并随策略自动发布', async ({ page, baseURL }) => {
  const writes: Submission[] = []
  const packCalls: { path: string; body: Record<string, unknown> }[] = []
  page.on('request', req => {
    const path = new URL(req.url()).pathname
    if (path.startsWith('/api/waf/edge/packs') && req.method() === 'POST') packCalls.push({ path, body: req.postDataJSON() })
  })
  const errors = await openWaf(page, baseURL, 'q', payload => { writes.push(payload); return 200 })
  await page.getByRole('tab', { name: '实时防护', exact: true }).click()
  await page.locator('.side-link[data-view="access"]').click()
  const card = page.locator('.pack-policy-card')
  await expect(card.getByText('共 0 个规则集')).toBeVisible()
  const imported = { name: 'orders', version: 1, rules: [{ name: 'only', priority: 100, action: 'deny', prefix: '/x' }] }
  await card.locator('input[type="file"]').setInputFiles({
    name: 'orders.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(imported)),
  })
  await expect(page.locator('.ant-message')).toContainText('已导入 1 个规则集')
  await card.getByText('orders @ 1 · 1 条规则').click()
  await card.getByRole('button', { name: '保存为新版本' }).click()
  await expect(page.locator('.ant-message')).toContainText('规则集 orders 已保存为 v2')
  await expect(card.getByText('orders @ 2 · 1 条规则')).toBeVisible()
  await card.getByRole('button', { name: '历史版本' }).click()
  await expect(card.getByText(/选择版本将载入其规则/)).toBeVisible()
  await card.getByRole('button', { name: 'v1 · 回滚' }).click()
  await expect(page.locator('.ant-message')).toContainText('规则集 orders 已从 v1 回滚为新版本 v3')
  await expect(card.getByText('orders @ 3 · 1 条规则')).toBeVisible()
  expect(packCalls.map(call => call.path)).toEqual(['/api/waf/edge/packs/import', '/api/waf/edge/packs', '/api/waf/edge/packs'])
  expect(packCalls[0]!.body.version).toBe(1)
  expect((packCalls[2]!.body.rules as { name: string }[])[0]!.name).toBe('legacy')
  await expect.poll(() => writes.at(-1)?.config.packs?.[0]?.version).toBe(3)
  expect(writes.at(-1)!.config.packs![0]!.rules[0]!.name).toBe('legacy')
  await expect(page.locator('.ant-drawer-content:visible')).toHaveCount(0)
  expect(errors).toEqual([])
})

test('WAF：解析、Bot、可信身份配置自动发布', async ({ page, baseURL }) => {
  const writes: Submission[] = []
  const errors = await openWaf(page, baseURL, 'q', payload => { writes.push(payload); return 200 })
  await page.getByRole('tab', { name: '实时防护', exact: true }).click()
  const card = page.locator('.quick-config-card')
  const option = async (label: string) => page.locator('.ant-select-dropdown:visible .ant-select-item-option').getByText(label, { exact: true }).click()
  await card.locator('.ant-form-item').filter({ hasText: '解析异常处置' }).locator('.ant-select-selector').click()
  await option('拦截')
  await card.getByText('解析异常与风险分层', { exact: true }).click()
  await card.locator('.ant-form-item').filter({ hasText: '风险阈值' }).locator('input').fill('8')
  await card.locator('.ant-form-item').filter({ hasText: '达到阈值动作' }).locator('.ant-select-selector').click()
  await option('拒绝')
  await card.getByText('Bot 与来源信誉', { exact: true }).click()
  await card.locator('.ant-form-item').filter({ hasText: '最少独立信号数' }).locator('input').fill('3')
  await card.locator('.ant-form-item').filter({ hasText: 'Bot 处置动作' }).locator('.ant-select-selector').click()
  await option('浏览器交互验证')
  await card.getByText('可信用户身份限流', { exact: true }).click()
  await card.locator('.ant-form-item').filter({ hasText: '单用户每秒请求数' }).locator('input').fill('5')
  await card.locator('.ant-form-item').filter({ hasText: '可信身份头' }).locator('input').fill('X-Auth-User')
  await card.locator('.ant-form-item').filter({ hasText: '可信代理 IP 组' }).locator('.ant-select-selector').click()
  await option('office')

  await expect.poll(() => {
    const p = writes.at(-1)?.config.profiles.standard
    return p && p.parseMode === 'block' && p.riskThreshold === 8 && p.riskAction === 'deny' && p.botMinSignals === 3 && p.botAction === 'challenge' && p.userRate === 5 && p.userHeader === 'X-Auth-User' && p.identityPeers === 'office'
  }).toBe(true)
  await expect(page.locator('.ant-drawer-content:visible')).toHaveCount(0)
  expect(errors).toEqual([])
})

test('WAF：半成品规则不触发自动提交', async ({ page, baseURL }) => {
  const writes: Submission[] = []
  const errors = await openWaf(page, baseURL, 'q', payload => { writes.push(payload); return 200 })
  await page.getByRole('tab', { name: '实时防护', exact: true }).click()
  await page.locator('.side-link[data-view="access"]').click()
  await page.locator('.access-policy-card .add-access-rule').click()
  await page.waitForTimeout(900)
  expect(writes).toHaveLength(0)
  await expect(page.getByText('有待补全项 · 暂不提交')).toBeVisible()
  expect(errors).toEqual([])
})

test('WAF：服务端校验失败时保留平铺草稿', async ({ page, baseURL }) => {
  const writes: Submission[] = []
  const errors = await openWaf(page, baseURL, 'q', payload => { writes.push(payload); return 400 })
  await page.getByRole('tab', { name: '实时防护', exact: true }).click()
  const card = page.locator('.quick-config-card')
  const bodyLimit = card.locator('.ant-form-item').filter({ hasText: '正文上限' }).locator('input')
  await bodyLimit.fill('2048')
  await expect.poll(() => writes.length).toBe(1)
  await expect(page.getByText('当前草稿未通过服务端校验，尚未发布；页面上的输入已保留，修改后会自动重试。')).toBeVisible()
  await expect(bodyLimit).toHaveValue('2048')
  await expect(page.getByText(/保存失败，请检查状态后重试/)).toHaveCount(0)
  expect(errors).toEqual([])
})

test('WAF：运行指标、事件丢失告警与规则性能表', async ({ page, baseURL }) => {
  const base = api['/api/waf/edge/coverage'] as Record<string, unknown>
  const coverage = {
    ...base,
    worker: {
      ...(base.worker as Record<string, unknown>), online: true, queue: 2, errors: 1, p95: 10, p99: 20, samples: 5,
      qps: 12.5, allowPercent: 98, timeoutPercent: 0.2, cpu: 4.1, rss: 2048, droppedEvents: 2, droppedReceipts: 1,
      missedResponses: 0, truncated: 1, loaded: [2], rules: [{ revision: 2, name: 'orders', checks: 100, matches: 5, nanos: 1_000_000 }],
    },
  }
  const errors = await openWaf(page, baseURL, 'q', () => 200, { '/api/waf/edge/coverage': coverage })
  await expect(page.getByText(/检测到 4 次事件或响应审计丢失/)).toBeVisible()
  await page.getByRole('button', { name: '检查站点' }).click()
  const drawer = page.locator('.ant-drawer-content:visible')
  await expect(drawer.getByText(/检测到 4 次事件或响应审计丢失/).first()).toBeVisible()
  await drawer.getByText('判定进程与资源', { exact: true }).click()
  await expect(drawer.getByText(/10 \/ 20 μs \(5\)/)).toBeVisible()
  await expect(drawer.getByText(/12\.50 QPS · 放行 98\.0% · 超时 0\.20%/)).toBeVisible()
  await expect(drawer.getByText('事件 2 · 回执 1')).toBeVisible()
  await expect(drawer.getByText('已检查 0 · 未收到元数据 0 · 取样不完整 1')).toBeVisible()
  await expect(drawer.getByText('规则性能')).toBeVisible()
  await expect(drawer.getByText('orders', { exact: true })).toBeVisible()
  await expect(drawer.getByText('10.0 μs')).toBeVisible()
  await expect(drawer.getByText('5.00%')).toBeVisible()
  expect(errors).toEqual([])
})
