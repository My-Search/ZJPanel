import { test, expect, type Page } from '@playwright/test'

const root = '/api/hosts/8'
const base = `${root}/defense`
const checkedAt = '2026-12-01T01:00:00.1234567Z'
const policy = {
  enabled: true, ssh: { autoBan: false, maxFails: 4, windowSecs: 300, banSeconds: 3600, hours: null, trusted: null, ladder: null },
  loginAudit: true, files: true, processes: false, exceptions: null, whitelist: [], webRoots: [], watch: [], revision: 5,
}
const event = { id: 81, kind: 'ssh_breakin', severity: 'critical', state: 'open', ip: '2001:db8::a', user: 'test', count: 4, evidence: '{"sameAccount":true}', time: checkedAt, receivedAt: checkedAt }
const webshell = { checkedAt, ok: true, result: { state: 'complete', findings: [], coverage: { checked: 0, roots: 0, visited: 0, skipped: 0, cached: 0, unreadable: 0 } } }
const accounts = {
  checkedAt, ok: true, result: { state: 'partial', findings: [
    { key: 'UID', risk: 'unknown' },
    { key: 'Permissions', risk: 'critical', source: '/etc/shadow', value: '0666', fix: 'permissions' },
  ] },
}
const api: Record<string, unknown> = {
  '/api/auth/status': { initialized: true, loggedIn: true, username: 'admin' },
  '/api/settings/locale': { initialized: true, mode: 'manual', locale: 'zh-CN' },
  '/api/settings/timezone': { initialized: true, timezone: 'Asia/Shanghai' },
  '/api/update/current': { version: '1.0.0' }, '/api/plugins/menu': [],
  '/api/hosts': [{ id: 8, name: 'edge', online: true, claimed: true, agentStatus: 'online', group: 'test', caps: 'defense,defense_v2,firewall,audit,portfwd,shell', os: 'linux' },
    { id: 9, name: 'other', claimed: true, online: false, os: 'linux' }],
  [`${root}/events`]: [], [`${root}/checks`]: { webshell, accounts }, [`${root}/firewall`]: { backend: 'nftables', checkedAt, bans: [{ ip: event.ip, expires: '120s' }] },
  [base]: { task: null, pending: [{ severity: 'critical', total: 1 }], desired: { revision: 5, source: 'group:test', hash: 'expected', loginAudit: true },
    health: { receivedAt: checkedAt, status: 'ready', hash: 'old', persisted: true, revision: 4, enabled: true, files: { state: 'ready', time: 1796086800, checked: 6, failed: 0 }, processes: { state: 'disabled' }, logStatus: 'ready', source: 'journald', banStatus: 'disabled', backlog: 0, lost: 0 } },
  [`${base}/policy`]: { version: 7, scope: 'host:8', source: 'group:test', inherit: true, hash: 'expected', effective: policy, template: policy, history: [{ id: 4, value: policy, createdAt: checkedAt }] },
  [`${base}/history`]: [{ id: 57, checkedAt, state: 'partial' }], [`${base}/history/57`]: accounts,
  [`${base}/events`]: { total: 1, items: [event] }, [`${base}/events/81`]: { event, history: [], related: [], first: checkedAt, last: checkedAt, hosts: 1, occurrences: 1 },
  [`${base}/sessions`]: { sessions: [{ user: 'test', tty: 'pts/0', since: '10:30' }], panel: [] },
  [`${base}/recovery`]: [{ id: 'item1', source: '/etc/shadow', mode: '0666', time: checkedAt, kind: 'permissions' }],
}
async function open(page: Page) {
  await page.addInitScript(() => { localStorage.setItem('zj.hosts.current', '8'); localStorage.setItem('zj.hosts.tab', 'defense') })
  await page.goto('/hosts')
  await expect(page.getByTestId('host-defense')).toBeVisible()
}
const defTab = (page: Page) => page.getByTestId('def-tab')
// 「防御」页签即下拉入口：概览直接点名称进入，其余子分区从箭头展开的菜单选择
async function section(page: Page, key: string) {
  if (key === 'overview') { await defTab(page).locator('.tab-text').click(); return }
  await defTab(page).locator('.def-tab-caret').click()
  await page.locator(`.ant-dropdown:visible [data-section="${key}"]`).click()
}
const confirm = (page: Page) => page.locator('.ant-modal:visible .ant-modal-footer .ant-btn-primary').last().click()
const writes = new WeakMap<Page, { path: string; method: string; body: unknown }[]>()
const errors = new WeakMap<Page, string[]>()
test.beforeEach(async ({ page, baseURL }) => {
  errors.set(page, []); writes.set(page, [])
  page.on('pageerror', e => errors.get(page)!.push(e.message))
  await page.routeWebSocket('**/*', () => {})
  await page.route('**/*', route => {
    const r = route.request()
    const url = new URL(r.url())
    if (url.origin !== baseURL) return route.abort()
    const path = url.pathname
    if (!path.startsWith('/api/')) return route.continue()
    if (r.method() !== 'GET') {
      writes.get(page)!.push({ path, method: r.method(), body: r.postDataJSON() })
      return route.fulfill({ json: { ok: true, pushed: 0, id: 'item1' } })
    }
    if (path.endsWith('/metrics')) return route.fulfill({ json: { online: true, metrics: { t: checkedAt, ports: [] } } })
    return route.fulfill({ json: api[path] || {} })
  })
})
test.afterEach(({ page }) => { expect(errors.get(page)).toEqual([]) })

test('覆盖不足与高危证据分开，历史不可操作，确认绑定原始序号', async ({ page }) => {
  await open(page)
  const panel = page.getByTestId('host-defense')
  await expect(panel.getByText('版本或摘要不符')).toBeVisible()
  await expect(panel.locator('.audit-link').filter({ hasText: 'Webshell' })).toContainText('无法判断')
  const card = panel.locator('.audit-link').filter({ hasText: '账号与权限' })
  await expect(card).toContainText('部分覆盖'); await expect(card).toContainText('高危')
  await card.click()
  await panel.getByText('检查历史').click()
  await page.getByRole('dialog').getByText(/#57/).click()
  await expect(panel.getByText('收紧权限')).toHaveCount(0)
  await panel.getByText('最近检查').click()
  await panel.getByText('只看风险').click()
  await panel.getByText('收紧权限').click()
  await expect(page.getByRole('dialog')).toContainText('/etc/shadow')
  expect(writes.get(page)).toHaveLength(0)
  await confirm(page)
  await expect.poll(() => writes.get(page)?.length).toBe(2)
  expect(writes.get(page)?.[0]?.body).toEqual({ action: 'permissions', index: 1, checkedAt, confirm: true, kind: 'accounts' })
  expect(writes.get(page)?.[1]?.path).toBe(`${base}/audit/accounts`)
  await panel.getByText('恢复记录').click()
  await page.getByRole('dialog').getByRole('button', { name: /恢\s*复/ }).click()
  await confirm(page)
  await expect.poll(() => writes.get(page)?.length).toBe(4)
  expect(writes.get(page)?.[2]?.body).toMatchObject({ action: 'restore', id: 'item1', confirm: true })
})

test('策略继承和版本保护，不用下发成功数冒充生效', async ({ page }) => {
  await open(page); await section(page, 'settings')
  await page.getByText('高级规则').click()
  await expect(page.getByText('允许时段')).toHaveCount(0)
  await page.getByText('继承上级', { exact: true }).first().click()
  await page.getByText('保存并下发').click(); await confirm(page)
  await expect.poll(() => writes.get(page)?.length).toBe(1)
  expect(writes.get(page)?.[0]).toMatchObject({ method: 'PUT', path: `${base}/policy`, body: { version: 7, scopeKey: 'host:8', inherit: false, policy: { files: true, loginAudit: true, ssh: { maxFails: 4 } } } })
  await expect(page.getByText('版本或摘要不符')).toBeVisible()
  await page.getByRole('button', { name: /回\s*滚/ }).click(); await confirm(page)
  await expect.poll(() => writes.get(page)?.length).toBe(2)
  expect(writes.get(page)?.[1]?.body).toMatchObject({ restore: 4, version: 7 })
})

test('登录、事件复核及双栈封禁，切换主机不沿用上台证据', async ({ page }) => {
  await open(page); await section(page, 'events')
  await page.getByText('当前会话').click()
  await expect(page.getByText('test · pts/0')).toBeVisible()
  await page.getByText('爆破后登录', { exact: true }).click()
  await expect(page.locator('.event-json')).toContainText('sameAccount')
  const drawer = page.locator('.ant-drawer-body')
  await drawer.locator('textarea').fill('verified')
  await drawer.locator('.ant-select').click()
  await page.locator('.ant-select-item-option').filter({ hasText: '已解决' }).click()
  await drawer.getByText('更新状态').click()
  await expect.poll(() => writes.get(page)?.length).toBe(1)
  expect(writes.get(page)?.[0]?.body).toEqual({ state: 'resolved', note: 'verified' })
  await page.locator('.ant-drawer-close').click()
  await section(page, 'ban')
  const input = page.getByPlaceholder('IPv4 或 IPv6 地址')
  await input.fill('999.999.1.2'); await page.locator('.ban-form button').click()
  await expect(page.getByText(/请输入有效的 IPv4/)).toBeVisible()
  await input.fill('2001:db8::9'); await page.locator('.ban-form button').click(); await confirm(page)
  await expect.poll(() => writes.get(page)?.length).toBe(2)
  expect(writes.get(page)?.[1]?.body).toEqual({ ip: '2001:db8::9', seconds: 3600 })
  await page.getByRole('button', { name: /解\s*封/ }).click(); await confirm(page)
  await expect.poll(() => writes.get(page)?.length).toBe(3)
  expect(decodeURIComponent(writes.get(page)![2]!.path)).toBe(`${root}/bans/${event.ip}`)
  await page.locator('.host-item').filter({ hasText: 'other' }).click()
  await expect(page.getByTestId('host-defense')).toHaveCount(0)
})

test('「防御」页签即下拉：直接点名称进概览，箭头菜单只列其它子分区', async ({ page }) => {
  await open(page)
  const tab = defTab(page)
  // 默认落在概览：页签不挂子分区 tag，面板显示概览磁贴
  await expect(page.locator('.host-defense .def-summary')).toBeVisible()
  await expect(tab.locator('.def-tab-tag')).toHaveCount(0)
  // 该主机不支持蜜罐，菜单只列支持的分区，且当前概览不出现
  await tab.locator('.def-tab-caret').click()
  const menu = page.locator('.ant-dropdown:visible [data-section]')
  await expect(menu).toHaveText(['检查', '事件', '封禁', '设置'])
  await page.locator('.ant-dropdown:visible [data-section="checks"]').click()
  await expect(page.locator('.host-defense .kind-nav')).toBeVisible()
  await expect(tab.locator('.def-tab-tag')).toHaveText('检查')
  // 已选中的分区不再出现在菜单里，概览可由菜单返回
  await tab.locator('.def-tab-caret').click()
  await expect(menu).toHaveText(['概览', '事件', '封禁', '设置'])
  await page.locator('.ant-dropdown:visible [data-section="events"]').click()
  await expect(page.locator('.host-defense .events-head')).toBeVisible()
  await expect(tab.locator('.def-tab-tag')).toHaveText('事件')
  // 直接点「防御」名称：不管停在哪个子分区都回到概览
  await tab.locator('.tab-text').click()
  await expect(page.locator('.host-defense .def-summary')).toBeVisible()
  await expect(tab.locator('.def-tab-tag')).toHaveCount(0)
})

test('概览磁贴跳转同步页签子分区，并从其它主标签直接点防御回概览', async ({ page }) => {
  await open(page)
  await page.locator('.host-defense .def-tile').first().click() // 待处理事件 → 事件（只看待处理）
  await expect(defTab(page).locator('.def-tab-tag')).toHaveText('事件')
  await expect(page.locator('.host-defense .events-head .ant-checkbox-checked')).toBeVisible()
  // 先切到别的主标签再直接点「防御」名称：默认回概览
  await page.locator('.detail-tabs .ant-tabs-tab').filter({ hasText: '概览' }).click()
  await expect(page.getByTestId('host-defense')).toHaveCount(0)
  await defTab(page).locator('.tab-text').click()
  await expect(page.locator('.host-defense .def-summary')).toBeVisible()
  await expect(defTab(page).locator('.def-tab-tag')).toHaveCount(0)
})

for (const width of [390, 1366]) {
  test(`防御分页 ${width}px：五个分区可访问且无页面横向溢出`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 })
    if (width === 390) await page.addInitScript(() => localStorage.setItem('zjpanel-theme', 'dark'))
    await open(page)
    const view: Record<string, string> = {
      overview: '.def-summary', checks: '.kind-nav', events: '.events-head', ban: '.ban-form', settings: '.policy-foot',
    }
    for (const key of ['overview', 'checks', 'events', 'ban', 'settings']) {
      await section(page, key)
      await expect(defTab(page).locator('.def-tab-tag')).toHaveCount(key === 'overview' ? 0 : 1)
      await expect(page.locator(`.host-defense ${view[key]}`).first()).toBeVisible()
      if (key === 'overview') await page.screenshot({ path: `node_modules/.tmp/defense-${width}.png` })
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), key).toBe(true)
    }
  })
}
