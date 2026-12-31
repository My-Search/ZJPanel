import { expect, test } from '@playwright/test'

const site = 'docs.example.org'
const standard = {
  mode: 'observe', level: 1, threshold: 5, bodyKB: 1024, fileKB: 0, files: -1, extensions: [],
  rate: 0, burst: 15, banSeconds: 60, onLimit: 'limit', adaptive: false, bundle: '',
}
const config = {
  default: 'standard', profiles: { standard }, sites: {},
  routes: [], groups: {}, rules: [], exceptions: [],
}
const state = {
  config, revision: 2, running: 2, ready: true, active: true, configured: true, bundled: '4.25.0', bundles: [], sites: [{ domain: site }],
  worker: { online: true, queue: 0, errors: 0, lastMicros: 122 }, history: [],
}
const api: Record<string, unknown> = {
  '/api/auth/status': { initialized: true, loggedIn: true, username: 'admin' },
  '/api/settings/locale': { initialized: true, mode: 'manual', locale: 'zh-CN' },
  '/api/settings/timezone': { initialized: true, timezone: 'Asia/Shanghai' },
  '/api/update/current': { version: '1.0.0' }, '/api/plugins/menu': [],
  '/api/security/overview': { level: 'normal', events: [] }, '/api/security/policy': { enabled: true, autoBan: false },
  '/api/waf/view': { config: { settings: { enabled: true, blockMode: 'observe' }, rules: [] }, stats: {} },
  '/api/waf/hits': [], '/api/waf/edge/view': state, '/api/waf/edge/report': { checks: 10, matches: 2, blocked: 1, unconfirmed: 1, reviews: 0, bans: 0 },
}
for (const width of [1366, 390]) {
  test(`WAF ${width}: 简洁实时防护、改配置自动保存、日志标记误报并生成例外`, async ({ page, baseURL }) => {
    const errors: string[] = []
    const writes: any[] = []
    let revision = 2
    let conflictNext = false
    const event = {
      id: 'demo', site, ruleIds: '941100,949110', rule: 941100, param: 'title', path: '/demo', method: 'POST',
      ip: '192.0.2.1', time: '2026-11-01T00:00:00Z', profile: 'standard', revision: 2, reason: 'crs',
      outcome: 'requested', status: 403, review: '',
    }
    page.on('pageerror', e => errors.push(e.message))
    await page.setViewportSize({ width, height: 900 })
    await page.routeWebSocket('**/*', () => {})
    await page.route('**/*', route => {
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
      if (url.pathname === '/api/waf/edge/policy' && req.method() === 'PUT') {
        const payload = req.postDataJSON()
        writes.push(payload)
        if (conflictNext) return route.fulfill({ status: 409, json: { code: 'waf.edge.stale', error: '策略版本过期' } })
        return route.fulfill({ json: { revision: ++revision } })
      }
      return route.fulfill({ json: api[url.pathname] ?? {} })
    })
    await page.goto('/waf')
    // 实时防护页只保留配置，不再有导出/预演/发布等操作按钮
    await expect(page.getByRole('tab')).toHaveCount(4)
    await expect(page.getByRole('tab', { name: '事后防护（封禁IP）' })).toBeVisible()
    await page.getByRole('tab', { name: '实时防护', exact: true }).click()
    await expect(page.getByRole('navigation', { name: '实时防护导航' })).toHaveCount(0)
    await expect(page.getByText('全局防护策略')).toBeVisible()
    await expect(page.getByText('CC 防护', { exact: true })).toBeVisible()
    await expect(page.getByText('拦截日志')).toHaveCount(0)
    await expect(page.getByRole('button', { name: '更多' })).toHaveCount(0)
    await expect(page.getByRole('button', { name: '流量预演' })).toHaveCount(0)
    await expect(page.getByRole('button', { name: '验证并发布' })).toHaveCount(0)
    await expect(page.getByText('历史版本')).toHaveCount(0)
    await expect(page.getByText('高级设置')).toHaveCount(0)
    await expect(page.getByText('保留天数')).toHaveCount(0)
    await expect(page.getByText('运行明细')).toHaveCount(0)
    // 规则例外默认收纳
    await expect(page.getByPlaceholder('参数名')).toHaveCount(0)
    // 改阈值后自动保存生效（无发布按钮）
    const threshold = page.locator('.ant-input-number-input').first()
    await threshold.fill('6')
    await expect.poll(() => writes.length).toBe(1)
    expect(writes[0].revision).toBe(2)
    expect(Number(writes[0].config.profiles.standard.threshold)).toBe(6)
    expect(writes[0].config.exceptions).toEqual([])
    expect(writes[0].config.days).toBeUndefined()
    // 「防护日志」是下拉 Tab：实时防护日志里直接标记误报
    await page.getByRole('tab', { name: /防护日志/ }).click()
    await page.getByRole('menuitem', { name: '实时防护日志' }).click()
    await expect(page.getByText('拦截日志')).toBeVisible()
    await expect(page.getByText(/已请求拒绝，待核实/)).toBeVisible()
    await page.getByRole('button', { name: '标记误报' }).click()
    await expect(page.getByRole('button', { name: '已标误报' })).toBeVisible()
    // 例外落在同一份配置上并自动保存
    await expect.poll(() => writes.length).toBe(2)
    expect(writes[1].revision).toBe(3)
    expect(writes[1].config.exceptions).toEqual([{ site, method: 'POST', path: '/demo', rule: 941100, arg: 'title' }])
    await page.getByRole('tab', { name: '实时防护', exact: true }).click()
    await expect(page.getByText('参数级例外 (1)')).toBeVisible()
    await expect(page.getByPlaceholder('参数名')).toHaveValue('title')
    await expect(page.getByPlaceholder('精确路径')).toHaveValue('/demo')
    // 另一窗口抢先发布：自动保存冲突时提示刷新并保留当前修改
    conflictNext = true
    await threshold.fill('7')
    await expect.poll(() => writes.length).toBe(3)
    await expect(page.getByText(/已有新策略发布/)).toBeVisible()
    await expect(threshold).toHaveValue('7')
    expect(errors).toEqual([])
  })
}
