import { expect, test, type Page } from '@playwright/test'

const project = { id: 1, name: 'gateway', dir: '/opt/gateway', imported: true, services: [{ name: 'web', ports: ['8000:80'] }] }
const site = {
  id: 1, composeProjectId: 1, domain: 'api.example.com', upstream: '127.0.0.1:8000', type: 'proxy',
  enabled: true, ssl: true, checkEnabled: true, check: { status: 'offline', code: 502, latencyMs: 12, certDaysLeft: 4 },
}
const host = { id: 2, name: 'gateway', claimed: true, online: true, agentStatus: 'online', host: '192.0.2.2', port: 22, username: 'root', os: 'linux' }
const snapshot = {
  cpu: 94, memPct: 71, memUsed: 7100, memTotal: 10000, load1: 0, load5: 0, load15: 0,
  netRateIn: 0, netRateOut: 0, disks: [{ mount: '/', usedPct: 0, used: 0, total: 50000 }], uptime: 0,
}
const api: Record<string, unknown> = {
  '/api/auth/status': { initialized: true, loggedIn: true, username: 'admin' },
  '/api/settings/locale': { initialized: true, mode: 'manual', locale: 'zh-CN' },
  '/api/settings/timezone': { initialized: true, timezone: 'Asia/Shanghai' },
  '/api/update/current': { version: '1.0.0' }, '/api/plugins/menu': [],
  '/api/nginx/status': { running: true }, '/api/sites': [site], '/api/compose/scan': [project],
  '/api/docker/containers/stats': [],
  '/api/docker/containers': [{ id: 'abc', name: 'gateway-web', image: 'nginx:alpine', state: 'running', status: 'Up', labels: { 'com.docker.compose.project': project.name }, ports: [] }],
  '/api/hosts': [host, { ...host, id: 3, name: 'worker', online: false, agentStatus: 'offline' }],
  '/api/hosts/2/events': [], '/api/hosts/3/events': [], '/api/cert/infos': [],
  '/api/security/overview': { active: 2, level: 'warn', events: [] },
  '/api/logmap/summary': { geoLoaded: true, countries: [], cities: [], recent: [] },
}

test.beforeEach(async ({ page, baseURL }) => {
  await page.routeWebSocket('**/*', () => {})
  await page.route('**/*', route => {
    const url = new URL(route.request().url())
    if (url.origin !== baseURL) return route.abort()
    const path = url.pathname
    if (!path.startsWith('/api/')) return route.continue()
    if (path.endsWith('/stream')) return route.fulfill({ status: 204 })
    if (path === '/api/metrics/current') return route.fulfill({ json: { ...snapshot, time: new Date().toISOString() } })
    if (path.endsWith('/metrics')) return route.fulfill({ json: { online: true, metrics: { cpu: 0, t: new Date().toISOString(), ports: [] } } })
    return route.fulfill({ json: api[path] ?? {} })
  })
})

test.afterEach(async ({ page }) => {
  expect((await page.pageErrors()).map(e => e.message)).toEqual([])
})

test('管理入口只在确认未初始化后展示直接建号，状态查询失败可重试', async ({ page }) => {
  let checks = 0
  let creates = 0
  await page.route('**/api/auth/status', route => {
    checks++
    if (checks === 1) return route.fulfill({ status: 503, json: { code: 'auth.unavailable' } })
    if (checks === 2) return route.fulfill({ json: {} })
    return route.fulfill({ json: { initialized: creates > 0, loggedIn: creates > 0 } })
  })
  await page.route('**/api/auth/init', route => {
    creates++
    return route.fulfill({ json: { ok: true } })
  })
  await page.goto('/login')
  const retry = page.getByRole('button', { name: /重\s*试/ })
  await expect(retry).toBeVisible()
  await expect(page.locator('.login-form')).toHaveCount(0)
  await retry.click()
  await expect.poll(() => checks).toBe(2)
  await expect(retry).toBeVisible()
  await expect(page.locator('.login-form')).toHaveCount(0)
  await retry.click()
  await expect(page.getByRole('heading', { name: '初始化控制台' })).toBeVisible()
  await expect(page.locator('.login-form input')).toHaveCount(2)
  await page.locator('input[autocomplete="username"]').fill('operator')
  const password = page.locator('input[autocomplete="new-password"]')
  await password.fill(crypto.randomUUID())
  await password.press('Enter')
  await expect(page).toHaveURL(/\/dashboard$/)
  expect(creates).toBe(1)
})

test('登录留空时字段内联报错并把焦点送到首个出错字段', async ({ page }) => {
  await page.route('**/api/auth/status', route => route.fulfill({ json: { initialized: true, loggedIn: false } }))
  await page.goto('/login')
  const submit = page.getByRole('button', { name: /登\s*录/ })
  const usernameError = page.locator('.login-form .ant-form-item:has(input[autocomplete="username"]) .ant-form-item-explain-error')
  const passwordError = page.locator('.login-form .ant-form-item:has(input[autocomplete="current-password"]) .ant-form-item-explain-error')

  await submit.click()
  await expect(usernameError).toBeVisible()
  await expect(page.locator('input[autocomplete="username"]')).toBeFocused()

  await page.locator('input[autocomplete="username"]').fill('operator')
  await submit.click()
  await expect(passwordError).toBeVisible()
  await expect(page.locator('input[autocomplete="current-password"]')).toBeFocused()
})

test('备份加密状态暂不可用或响应不完整时只允许重试，不显示默认开关', async ({ page }) => {
  let reads = 0
  await page.route('**/api/backup/scope', route => route.fulfill({ json: { items: ['certs'] } }))
  await page.route('**/api/backup/crypt', route => {
    reads++
    if (reads === 1) return route.fulfill({ status: 503, json: { code: 'backup.crypt_unavailable' } })
    if (reads === 2) return route.fulfill({ json: { passwordSet: true } })
    return route.fulfill({ json: { enabled: true, passwordSet: true } })
  })
  await page.goto('/settings?tab=backup')
  const card = page.locator('.backup-card').filter({ hasText: '备份包加密' })
  const retry = card.getByRole('button', { name: /重\s*试/ })
  const create = page.getByRole('button', { name: '立即备份' })
  await expect(retry).toBeVisible()
  await expect(card.getByRole('switch')).toHaveCount(0)
  await expect(create).toBeDisabled()
  await retry.click()
  await expect.poll(() => reads).toBe(2)
  await expect(retry).toBeVisible()
  await expect(card.getByRole('switch')).toHaveCount(0)
  await retry.click()
  await expect(card.getByRole('switch')).toBeChecked()
  await expect(create).toBeEnabled()
})

test('备份加密设置损坏时必须显式补填密码，成功后清空输入', async ({ page }) => {
  const password = crypto.randomUUID()
  let repaired = false
  await page.route('**/api/backup/crypt', route => {
    if (route.request().method() === 'PUT') {
      const data = route.request().postDataJSON()
      repaired = data.enabled === true && data.password === password
      return route.fulfill({ json: { ok: repaired } })
    }
    return route.fulfill({ status: 500, json: { code: 'backup.crypt_invalid' } })
  })
  await page.goto('/settings?tab=backup')
  const card = page.locator('.backup-card').filter({ hasText: '备份包加密' })
  const save = card.getByRole('button', { name: '保存加密设置' })
  await expect(card.getByRole('switch')).toBeDisabled()
  await expect(save).toBeDisabled()
  await card.locator('input').fill(password)
  await save.click()
  await expect(card.getByRole('switch')).toBeEnabled()
  await expect(card.getByRole('switch')).toBeChecked()
  await expect(card.locator('input')).toHaveValue('')
  expect(repaired).toBe(true)
})

async function switchVisibility(page: Page) {
  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', { configurable: true, value: true })
    document.dispatchEvent(new Event('visibilitychange'))
    Reflect.deleteProperty(document, 'hidden')
    document.dispatchEvent(new Event('visibilitychange'))
  })
}

test('仪表盘停用后标签页切换不重启它的轮询，回来只补一次', async ({ page }) => {
  let count = 0
  page.on('request', r => { if (r.url().endsWith('/api/nginx/status')) count++ })
  await page.goto('/dashboard')
  await expect(page.getByText(site.domain, { exact: true }).first()).toBeVisible()
  await page.getByText('应用', { exact: true }).first().click()
  await expect(page.locator('.proj-card').first()).toBeVisible()
  await switchVisibility(page)
  await page.getByText('仪表盘', { exact: true }).first().click()
  await expect(page.getByText('站点状态', { exact: true })).toBeVisible()
  await expect.poll(() => count).toBe(2)
})

test('快照失败且 WS 无数据时不伪造零值，不影响站点故障显示', async ({ page }) => {
  await page.route('**/api/metrics/current', r => r.fulfill({ status: 503, json: { error: 'unavailable' } }))
  await page.goto('/dashboard')
  await expect(page.getByText(site.domain, { exact: true }).first()).toBeVisible()
  await expect(page.getByText('指标采集失败', { exact: true })).toBeVisible()
  await expect(page.getByText('0%', { exact: true })).toHaveCount(0)
})

for (const theme of ['dark', 'light']) {
  test(`${theme}：笔记本首屏显示异常，高负载与零值可辨认`, async ({ page }) => {
    await page.addInitScript(mode => localStorage.setItem('zjpanel-theme', mode), theme)
    await page.goto('/dashboard')
    const cards = page.locator('.stat-card')
    await expect(cards).toHaveCount(4)
    await expect(cards.first()).toBeInViewport({ ratio: 1 })
    await expect(page.getByText(site.domain, { exact: true }).first()).toBeVisible()
    await expect(cards.first()).toContainText('94%')
    await expect(cards.last()).toContainText('0%')
    const levels = await cards.locator('.stat-value').evaluateAll(els => els.map(e => e.className))
    expect(levels[0]).toContain('high')
    expect(levels[3]).toContain('ok')
  })
}

for (const width of [390, 1366, 1920]) {
  test(`应用 ${width}px：常用操作不需横向滚动，删除仍需二次确认`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    await page.goto('/apps')
    const detail = page.locator('.detail-col')
    for (const text of [/编\s*辑/, /配\s*置/, /日\s*志/, /终\s*端/]) {
      const button = detail.getByRole('button', { name: text }).first()
      await expect(button).toBeVisible()
      await button.evaluate(el => el.scrollIntoView({ block: 'center', inline: 'nearest' }))
      await expect(button).toBeInViewport({ ratio: 1 })
      expect(await detail.evaluate(el => [el, ...el.querySelectorAll('*')].every(e => !e.scrollLeft))).toBe(true)
    }
    const more = detail.locator('.site-actions').getByRole('button', { name: /更\s*多/ })
    await more.click()
    await page.getByRole('menuitem', { name: /删\s*除/ }).click()
    await expect(page.getByRole('dialog')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(page.getByRole('dialog')).toHaveCount(0)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  })
}


test('仪表盘站点链接打开全部网站，切换标签刷新地址且不重复扫描', async ({ page }) => {
  let scans = 0
  page.on('request', request => { if (request.url().endsWith('/api/compose/scan')) scans++ })
  await page.goto('/dashboard')
  await page.getByRole('link', { name: site.domain }).click()
  await expect(page).toHaveURL(/\/apps\?tab=sites$/)
  const sites = page.getByRole('tabpanel', { name: '全部网站' })
  await expect(sites.getByText(site.domain, { exact: true })).toBeVisible()
  await expect(sites.getByText('Compose #1')).toBeVisible()
  expect(scans).toBe(0)
  await page.getByRole('tab', { name: 'Compose 应用' }).click()
  await expect(page).toHaveURL(/\/apps$/)
  await expect(page.locator('.detail-col .site-actions')).toBeVisible()
  expect(scans).toBe(1)
  await page.getByRole('menuitem', { name: '仪表盘' }).click()
  await page.getByRole('link', { name: site.domain }).click()
  await expect(sites).toBeVisible()
  expect(scans).toBe(1)
})

test('站点请求树仅展开时加载，收起和切换标签后停止轮询', async ({ page }) => {
  await page.clock.install()
  let loads = 0
  await page.route('**/api/logmap/summary?*', r => {
    loads++
    return r.fulfill({ json: { sites: [{ site: site.domain, count: 12, pathCount: 1, bytes: 2048, paths: [{ path: '/healthz', count: 12 }] }] } })
  })
  await page.goto('/apps')
  const toggle = page.getByRole('button', { name: site.domain })
  await expect(toggle).toHaveAttribute('aria-expanded', 'false')
  expect(loads).toBe(0)
  await toggle.click()
  const tree = page.locator('.requests')
  await expect(tree).toContainText('2.0KB')
  await expect(tree).toContainText('/healthz')
  await toggle.click()
  await page.clock.fastForward(31000)
  expect(loads).toBe(1)
  await toggle.click()
  await expect.poll(() => loads).toBe(2)
  await page.getByRole('tab', { name: '全部网站' }).click()
  await expect(toggle).not.toBeVisible()
  await page.clock.fastForward(31000)
  expect(loads).toBe(2)
})

test('站点列表加载失败不冒充空列表，重试后恢复并展示静态目录', async ({ page }) => {
  await page.route('**/api/sites', r => r.fulfill({ json: [{ ...site, type: 'static', root: '/srv/web', upstream: '' }] }))
  await page.route('**/api/sites', r => r.fulfill({ status: 503, json: {} }), { times: 1 })
  await page.goto('/apps?tab=sites')
  const sites = page.getByRole('tabpanel', { name: '全部网站' })
  await expect(sites.getByText('加载失败')).toBeVisible()
  await expect(sites.locator('.ant-empty')).toHaveCount(0)
  await sites.getByRole('button', { name: /重\s*试/ }).click()
  await expect(sites.getByText(/\/srv\/web/)).toBeVisible()
  await expect(sites.getByText('加载失败')).toHaveCount(0)
})

test('项目容器不提供删除；全局删除需确认且命令失败不提示成功', async ({ page }) => {
  const actions: string[] = []
  await page.route('**/api/docker/containers/abc/action', r => {
    actions.push(r.request().postDataJSON().action)
    return r.fulfill({ json: { ok: false, error: 'container busy' } })
  })
  await page.goto('/apps')
  const more = page.locator('.container-actions:visible').getByRole('button', { name: /更\s*多/ })
  await more.click()
  await expect(page.getByRole('menuitem', { name: '重启' })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: '删除' })).toHaveCount(0)
  await page.getByRole('menuitem', { name: '重启' }).click()
  await expect(page.getByText('container busy')).toBeVisible()
  await expect(page.getByText('已重启')).toHaveCount(0)
  await page.getByRole('tab', { name: 'Docker 全局' }).click()
  await expect(page).toHaveURL(/tab=docker$/)
  await more.click()
  await page.getByRole('menuitem', { name: '删除' }).click()
  await expect(page.getByRole('dialog')).toContainText('gateway-web')
  await page.keyboard.press('Escape')
  await expect(page.getByRole('dialog')).toHaveCount(0)
  expect(actions).toEqual(['restart'])
})

test('日志和终端关闭后释放对应连接，终端按需请求资源采样', async ({ page }) => {
  const closed: string[] = []
  const sampled: string[] = []
  await page.routeWebSocket('**/api/ws/docker/*/abc', ws => {
    const mode = ws.url().split('/').at(-2)!
    ws.onClose(() => { closed.push(mode) })
    if (mode === 'logs') ws.send('hello from container')
    ws.onMessage(data => { if (typeof data === 'string') sampled.push(JSON.parse(data).type) })
  })
  await page.goto('/apps')
  const actions = page.locator('.detail-col .container-actions')
  await actions.getByRole('button', { name: /日\s*志/ }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toContainText('hello from container')
  await dialog.getByRole('button', { name: 'Close' }).click()
  await expect(dialog).toHaveCount(0)
  await expect.poll(() => closed).toEqual(['logs'])
  await actions.getByRole('button', { name: /终\s*端/ }).click()
  await expect(page.locator('.exec-box .xterm')).toBeVisible()
  await expect.poll(() => sampled).toContain('stats')
  // Ant 在入场动画完成后才把焦点从触发按钮移入弹窗。
  await expect(dialog.locator(':focus')).toHaveCount(1)
  await page.keyboard.press('Escape')
  await expect(dialog).toHaveCount(0)
  await expect.poll(() => closed).toEqual(['logs', 'exec'])
})

test('主机终端可直接打开完整终端，侧栏只保留主机并支持返回', async ({ page }) => {
  const creates: number[] = []
  await page.route('**/api/terminal/sessions', r => r.fulfill({ json: [] }))
  await page.routeWebSocket(/\/api\/ws\/terminal\?/, ws => {
    ws.onMessage(data => {
      if (typeof data !== 'string') return
      const req = JSON.parse(data)
      if (req.type !== 'create') return
      creates.push(req.hostId)
      ws.send(JSON.stringify({ type: 'created', session: { id: 'remote', kind: 'ssh', hostId: req.hostId, label: 'worker' } }))
    })
  })
  await page.goto('/hosts')
  await expect(page.locator('.ant-layout-sider').getByText('终端', { exact: true })).toHaveCount(0)
  await page.locator('.host-item').filter({ hasText: 'worker' }).click()
  await page.getByRole('tab', { name: /终端/ }).click()
  await expect(page.getByRole('button', { name: '打开终端' })).toBeVisible()
  expect(creates).toEqual([])
  await page.getByRole('button', { name: '打开完整终端' }).click()
  await expect(page).toHaveURL(/\/terminal\?host=3$/)
  await expect(page.locator('.ant-menu-item-selected')).toContainText('主机')
  await expect(page.locator('.term-tabs .xterm')).toBeVisible()
  await expect.poll(() => creates).toEqual([3])
  await page.getByRole('button', { name: '返回主机' }).click()
  await expect(page.locator('.host-item.active')).toContainText('worker')
  await expect(page.getByRole('tab', { name: /终端/, selected: true })).toBeVisible()
  await page.getByRole('button', { name: '打开完整终端' }).click()
  await expect(page.locator('.term-tabs .ant-tabs-tab')).toHaveCount(1)
  expect(creates).toEqual([3])
})

test('Agent 内嵌会话在已缓存的完整终端中精确接续，不误选同主机另一会话', async ({ page }) => {
  const sessions = [{ id: 'first', hostId: 2, kind: 'agent', label: 'earlier session' }]
  const calls: string[] = []
  await page.route('**/api/terminal/sessions', r => r.fulfill({ json: sessions }))
  await page.routeWebSocket(/\/api\/ws\/terminal\?/, ws => {
    ws.onMessage(data => {
      if (typeof data !== 'string') return
      const req = JSON.parse(data)
      if (req.type === 'create') {
        calls.push(`create:${req.hostId}`)
        const session = { id: 'current', hostId: req.hostId, kind: 'agent', label: 'active session' }
        sessions.push(session)
        ws.send(JSON.stringify({ type: 'created', session }))
      } else if (req.type === 'attach') {
        calls.push(`attach:${req.sessionId}`)
        ws.send(JSON.stringify({ type: 'attached', sessionId: req.sessionId }))
      }
    })
  })
  await page.goto('/terminal')
  await expect.poll(() => calls).toEqual(['attach:first'])
  await page.getByRole('button', { name: '返回主机' }).click()
  await page.getByRole('tab', { name: /终端/ }).click()
  await page.getByRole('button', { name: '打开终端' }).click()
  await expect(page.locator('.ht-bar')).toContainText('Agent')
  await page.getByRole('button', { name: '打开完整终端' }).click()
  await expect(page).toHaveURL(/\/terminal\?host=2$/)
  await expect(page.getByRole('tab', { selected: true })).toContainText('active session')
  await expect.poll(() => calls).toEqual(['attach:first', 'create:2', 'attach:current'])
  await page.getByRole('button', { name: '返回主机' }).click()
  await expect(page.locator('.ht-term .xterm')).toBeVisible()
  await page.getByRole('button', { name: '打开完整终端' }).click()
  await expect(page.getByRole('tab', { selected: true })).toContainText('active session')
  expect(calls).toEqual(['attach:first', 'create:2', 'attach:current'])
})

test('移动端无远程主机时仍能从主机页进入完整终端使用本地 Shell', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.route('**/api/hosts', r => r.fulfill({ json: [{ id: 1, local: true, name: 'local' }] }))
  await page.route('**/api/terminal/sessions', r => r.fulfill({ json: [] }))
  await page.goto('/hosts?lang=en')
  await page.getByRole('button', { name: 'Open full terminal' }).click()
  await expect(page).toHaveURL(/\/terminal$/)
  await expect(page.locator('.te-actions').getByRole('button', { name: /local/i })).toBeVisible()
  await page.getByRole('button', { name: 'Back to hosts' }).click()
  await expect(page.getByRole('button', { name: 'Open full terminal' })).toBeVisible()
})

test('主机概览区分有效零值、缺测和离线，不沿用上一台主机的样本', async ({ page }) => {
  await page.route('**/api/hosts/3/metrics', r => r.fulfill({ json: { online: false, metrics: null } }))
  await page.goto('/hosts')
  const values = page.locator('.metric-card .metric-value')
  await expect(values.first()).toHaveText('0.0%')
  await expect(values.nth(1)).toHaveText('—')
  await page.getByText('worker', { exact: true }).click()
  await expect(page.locator('.overview-meta .data-state')).toContainText('离线')
  await expect(values.first()).toHaveText('—')
})


test('窄屏侧栏展开时指标按实际可用宽度换行', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 900 })
  await page.goto('/dashboard?lang=en')
  const cards = page.locator('.stat-card')
  await expect(cards.first()).toContainText('94%')
  const rows = () => cards.evaluateAll(els => new Set(els.map(e => e.getBoundingClientRect().top)).size)
  await expect.poll(rows).toBe(2)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  await page.setViewportSize({ width: 1366, height: 900 })
  await expect.poll(rows).toBe(1)
})

test('站点探测先于列表到达时仍显示最新探测值，保留 0ms', async ({ page }) => {
  const sent = Promise.withResolvers<void>()
  await page.routeWebSocket(/\/api\/ws\?topic=sitecheck/, ws => {
    ws.send(JSON.stringify({ type: 'update', sites: {
      [site.domain]: { status: 'online', latencyMs: 0, checkedAt: '2026-01-01T00:01:00Z' },
    } }))
    sent.resolve()
  })
  await page.route('**/api/sites', async r => {
    await sent.promise
    await r.fulfill({ json: [{ ...site, check: { ...site.check, checkedAt: '2026-01-01T00:00:00Z' } }] })
  })
  await page.goto('/apps?tab=sites')
  await expect(page.getByRole('button', { name: /正常.*0ms/ })).toBeVisible()
})

test('切换维护状态与在途扫描重叠时补发一轮，最终不显示旧状态', async ({ page }) => {
  const scanned = Promise.withResolvers<void>()
  let reads = 0
  let maintenance = false
  await page.route('**/api/sites', async route => {
    const result = { ...site, maintenance }
    if (++reads === 2) await scanned.promise
    await route.fulfill({ json: [result] })
  })
  await page.route('**/api/sites/1/state', r => {
    maintenance = r.request().postDataJSON().state === 'maintenance'
    return r.fulfill({ json: { ok: true } })
  })
  await page.goto('/apps')
  const actions = page.locator('.detail-col .site-actions')
  await expect(actions).toBeVisible()
  await page.getByRole('button', { name: /重新扫描/ }).click()
  await expect.poll(() => reads).toBe(2)
  await actions.getByRole('button', { name: /更\s*多/ }).click()
  await page.getByRole('menuitem', { name: '维护' }).click()
  await expect(page.getByText('状态已切换')).toBeVisible()
  scanned.resolve()
  await expect(page.locator('.detail-col .resource-table').first()).toContainText('维护中')
  expect(reads).toBe(3)
})
