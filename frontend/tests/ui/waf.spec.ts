import { expect, test } from '@playwright/test'

const site = 'docs.example.org'
const standard = {
  mode: 'observe', level: 1, threshold: 5, bodyKB: 1024, fileKB: 0, files: -1, extensions: [],
  rate: 0, burst: 15, banSeconds: 60, onLimit: 'limit', adaptive: false, bundle: '',
}
const config = {
  default: 'off', profiles: { off: { ...standard, mode: 'off' }, standard }, sites: { [site]: 'standard' },
  routes: [], groups: {}, rules: [], exceptions: [], days: 90,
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
  '/api/waf/hits': [], '/api/waf/edge/view': state, '/api/waf/edge/health': state,
  '/api/waf/edge/report': { checks: 10, matches: 2, blocked: 1, unconfirmed: 1, reviews: 0, bans: 0 },
  '/api/waf/edge/preview': { samples: 0, matches: 0, wouldDeny: 0, successful: 0 },
}
for (const width of [1366, 390]) {
  test(`WAF ${width}: 五个分区、共享草稿、预演、回执和误报例外`, async ({ page, baseURL }) => {
    const errors: string[] = []
    const event = {
      id: 'demo', site, ruleIds: '941100,949110', rule: 941100, param: 'title', path: '/demo', method: 'POST',
      ip: '192.0.2.1', time: '2026-11-01T00:00:00Z', profile: 'standard', revision: 2, reason: 'crs',
      outcome: 'requested', status: 403, review: '',
    }
    let reviewFilter = false, writes = 0
    page.on('pageerror', e => errors.push(e.message))
    await page.setViewportSize({ width, height: 900 })
    await page.routeWebSocket('**/*', () => {})
    await page.route('**/*', route => {
      const req = route.request(), url = new URL(req.url())
      if (url.origin !== baseURL) return route.abort()
      if (!url.pathname.startsWith('/api/')) return route.continue()
      if (url.pathname.endsWith('/stream')) return route.fulfill({ status: 204 })
      if (url.pathname === '/api/waf/edge/events') {
        reviewFilter = url.searchParams.get('review') === '1'
        return route.fulfill({ json: reviewFilter && !event.review ? [] : [event] })
      }
      if (url.pathname === '/api/waf/edge/events/demo/review' && req.method() === 'PUT') {
        event.review = req.postDataJSON().reason
        return route.fulfill({ json: { ok: true } })
      }
      if (url.pathname === '/api/waf/edge/policy') writes++
      return route.fulfill({ json: api[url.pathname] ?? {} })
    })
    await page.goto('/waf')
    // 旧版布局保留：安全概览 / 策略与规则 / 攻击日志命中，新功能单独一个「实时防护」标签
    await expect(page.getByRole('tab')).toHaveCount(4)
    await page.getByRole('tab', { name: '实时防护' }).click()
    const nav = page.getByRole('navigation', { name: '实时防护导航' })
    const open = async (name: string) => {
      const button = nav.getByRole('button', { name, exact: true })
      await button.click()
      await expect(button).toHaveAttribute('aria-pressed', 'true')
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
    }
    await expect(nav.getByRole('button')).toHaveCount(5)
    await expect(page.getByText('运行中 · 版本 #2')).toBeVisible()
    await open('站点防护')
    await expect(page.getByText(site, { exact: true }).first()).toBeVisible()
    await open('版本与设置')
    await expect(page.getByText('保留天数')).not.toBeVisible()
    await page.getByText('高级设置').click()
    await expect(page.getByText('保留天数')).toBeVisible()
    await open('站点防护')
    await open('防护策略')
    // 只改常用项即可看到草稿标记，不再需要复制/管理多个模板
    const threshold = page.locator('.ant-input-number-input').first()
    await threshold.fill('6')
    await expect(page.getByText('未发布的修改')).toBeVisible()
    await page.getByRole('button', { name: '流量预演' }).click()
    await expect(page.getByText(/抽样检查 0 个请求/)).toBeVisible()
    await open('事件与误报')
    await expect(page.getByText(/已请求拒绝，待核实/)).toBeVisible()
    await expect(page.getByText('已确认拒绝', { exact: true })).toBeVisible()
    await page.getByRole('button', { name: '事件详情' }).click()
    const modal = page.getByRole('dialog')
    await expect(modal).toContainText('941100')
    await modal.getByRole('textbox').fill('正常编辑标题')
    await modal.getByRole('button', { name: /保\s*存/ }).click()
    await expect(modal.getByRole('button', { name: '生成参数例外草稿' })).toBeVisible()
    await modal.getByRole('button', { name: 'Close' }).click()
    await expect(modal).toBeHidden()
    await page.locator('.ant-radio-button-wrapper').filter({ hasText: '只看误报' }).click()
    await expect.poll(() => reviewFilter).toBe(true)
    await page.getByRole('button', { name: '已标误报' }).click()
    await expect(modal.getByRole('textbox')).toHaveValue('正常编辑标题')
    await modal.getByRole('button', { name: '生成参数例外草稿' }).click()
    await expect(nav.getByRole('button', { name: '规则例外' })).toHaveAttribute('aria-pressed', 'true')
    await expect(page.getByPlaceholder('参数名')).toHaveValue('title')
    await expect(page.getByPlaceholder('精确路径')).toHaveValue('/demo')
    await open('防护策略')
    await expect(page.locator('.ant-input-number-input').first()).toHaveValue('6')
    expect(writes).toBe(0)
    // 另一窗口抢先发布。基准版本过期时保留草稿，并阻止拿原版本反复提交。
    await page.route('**/api/waf/edge/policy', async route => {
      const payload = route.request().postDataJSON()
      expect(payload.revision).toBe(2)
      expect(payload.config.exceptions).toEqual([{ site, method: 'POST', path: '/demo', rule: 941100, arg: 'title' }])
      writes++
      await route.fulfill({ status: 409, json: { code: 'waf.edge.stale', error: '策略版本过期' } })
    })
    const publish = page.getByRole('button', { name: '验证并发布' })
    await publish.click()
    await modal.getByRole('button', { name: /确\s*定|OK/ }).click()
    await expect(modal).toBeHidden()
    await expect(publish).toBeDisabled()
    await expect(page.getByText(/已有新策略发布/)).toBeVisible()
    await expect(page.getByText('未发布的修改')).toBeVisible()
    expect(writes).toBe(1)
    expect(errors).toEqual([])
  })
}
