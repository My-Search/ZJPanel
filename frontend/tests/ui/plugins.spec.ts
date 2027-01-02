import { readFileSync } from 'node:fs'
import { expect, test } from '@playwright/test'

const sdk = readFileSync(new URL('../../../backend/internal/plugin/ui.js', import.meta.url), 'utf8')
const info = {
  id: 'sample', name: 'Sample', version: '1.0.0', apiVersion: 1, digest: 'a'.repeat(64),
  permissions: ['ui', 'host.select', 'http.route'], builtin: false,
}
const instance = 'test-instance'
const menus = ['/', '/details?tab=api'].map((path, index) => ({
  path, title: index ? '详情页' : '插件首页', pluginId: info.id, external: true, permissions: info.permissions, instance,
}))

// 使用生产构建和 worker 实际注入的 UI SDK；不连接真实面板、外部目录或主机。
test.beforeEach(async ({ page, baseURL }) => {
  const api: Record<string, unknown> = {
    '/api/auth/status': { initialized: true, loggedIn: true, username: 'admin' },
    '/api/settings/locale': { initialized: true, mode: 'manual', locale: 'zh-CN' },
    '/api/settings/timezone': { initialized: true, timezone: 'Asia/Shanghai' },
    '/api/update/current': { version: '1.0.0' }, '/api/plugins/menu': menus,
    '/api/hosts': [{ id: 1, name: 'local', host: '192.0.2.1', username: 'example' }],
  }
  await page.routeWebSocket('**/*', () => {})
  await page.route('**/*', route => {
    const { origin, pathname } = new URL(route.request().url())
    if (origin !== baseURL) return route.abort()
    if (pathname.startsWith('/api/')) return route.fulfill({ json: api[pathname] ?? {} })
    return route.continue()
  })
})

test.afterEach(async ({ page }) => {
  expect((await page.pageErrors()).map(err => err.message)).toEqual([])
})

test('安装、按摘要授权和启用是独立操作，升级前再次展示新权限', async ({ page }) => {
  const actions: string[] = []
  let current = { ...info, approved: false, running: false, enabled: false }
  let candidate = info
  await page.route('**/api/plugins{,/**}', route => {
    const req = route.request()
    const url = new URL(req.url())
    const path = url.pathname.slice('/api/plugins'.length)
    if (path === '') return route.fulfill({ json: actions.includes('/install') ? [current] : [] })
    if (req.method() !== 'POST') return route.fallback()
    actions.push(path)
    if (path === '/inspect') return route.fulfill({ json: candidate })
    if (path === '/install' || path === '/sample/upgrade') expect(url.searchParams.get('digest')).toBe(candidate.digest)
    if (path === '/sample/approval') {
      expect(req.postDataJSON()).toEqual({ digest: info.digest })
      current.approved = true
    }
    if (path === '/sample/enable') current.running = current.enabled = true
    if (path === '/sample/upgrade') current = { ...current, ...candidate }
    return route.fulfill({ json: { ok: true, id: info.id } })
  })
  await page.goto('/plugins')
  const file = { name: 'sample.zip', mimeType: 'application/zip', buffer: Buffer.from('test') }
  const dialog = page.getByRole('dialog')
  await page.locator('input[type=file]').setInputFiles(file)
  await expect(dialog).toContainText(info.digest)
  await expect(dialog).toContainText('host.select')
  expect(actions).toEqual(['/inspect'])
  await dialog.getByRole('button', { name: /安\s*装/ }).click()
  await expect(dialog).toBeHidden()
  const card = page.locator('.plugin-card').first()
  await expect(card.locator('.status-pill')).toHaveText('待授权')
  await expect(card.getByText('待授权')).toHaveCount(1)
  await page.getByRole('button', { name: '审核并授权' }).click()
  expect(actions).toEqual(['/inspect', '/install'])
  await dialog.getByRole('button', { name: '审核并授权' }).click()
  await expect(card.locator('.status-pill')).toHaveText('已停用')
  await expect(card.locator('.approval-badge')).toContainText('已授权')
  await page.getByRole('button', { name: /启\s*用/, exact: true }).click()
  await expect(page.getByText('运行中', { exact: true })).toBeVisible()
  candidate = { ...info, version: '2.0.0', digest: 'b'.repeat(64), permissions: [...info.permissions, 'network.http'] }
  await page.locator('input[type=file]').setInputFiles(file)
  await expect(dialog).toContainText('network.http')
  await expect(dialog).toContainText('v1.0.0 → v2.0.0')
  await dialog.getByRole('button', { name: '授权并升级' }).click()
  await expect(page.getByText(/ID: sample · v2.0.0/)).toBeVisible()
  expect(actions).toEqual(['/inspect', '/install', '/sample/approval', '/sample/enable', '/inspect', '/sample/upgrade'])
})

test('保存失败保留输入，刷新回滚后的状态，修正后可以重新保存', async ({ page }) => {
  const settings = [{ key: 'title', title: '显示名', type: 'text' }]
  let saves = 0
  let lists = 0
  await page.route('**/api/plugins', route => {
    lists++
    return route.fulfill({ json: [{ ...info, approved: true, running: true, enabled: true, settings }] })
  })
  await page.route('**/api/plugins/sample/settings', route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: { settings, values: { title: 'original' } } })
    saves++
    if (route.request().postDataJSON().title === 'reject') {
      return route.fulfill({ status: 400, json: { error: '初始化失败，已恢复原配置' } })
    }
    return route.fulfill({ json: { ok: true } })
  })
  await page.goto('/plugins')
  await page.getByRole('button', { name: /^设\s*置$/ }).click()
  const dialog = page.getByRole('dialog')
  const input = dialog.getByRole('textbox')
  const submit = dialog.locator('button.ant-btn-primary')
  await input.fill('reject')
  const initialLoads = lists
  await submit.click()
  await expect(page.getByText('初始化失败，已恢复原配置')).toBeVisible()
  await expect.poll(() => lists).toBeGreaterThan(initialLoads)
  await expect(input).toHaveValue('reject')
  await input.fill('fixed')
  await submit.click()
  await expect(dialog).toBeHidden()
  expect(saves).toBe(2)
})

test('权限范围区分不限制和全部禁止，关闭自动恢复后保留未修改的范围', async ({ page }) => {
  const saved: unknown[] = []
  const current = {
    ...info, permissions: [...info.permissions, 'network.http', 'events'], approved: true, running: true, enabled: true,
    autoRestart: true, scope: { hosts: null, domains: ['example.org'], events: [] },
  }
  await page.route('**/api/plugins', route => route.fulfill({ json: [current] }))
  await page.route('**/api/plugins/sample/policy', route => {
    saved.push(route.request().postDataJSON())
    return route.fulfill({ json: { ok: true } })
  })
  await page.goto('/plugins')
  await page.getByRole('button', { name: /更\s*多/ }).click()
  await page.getByRole('menuitem', { name: '权限与恢复' }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).not.toContainText('example.org')
  await dialog.getByText('高级范围设置').click()
  await expect(dialog).toContainText('example.org')
  await dialog.getByRole('switch').click()
  await dialog.getByText('仅允许下列资源').first().click()
  const domains = dialog.getByRole('combobox').nth(1)
  await domains.fill('api.example.org')
  await domains.press('Enter')
  await expect(dialog.getByText('api.example.org', { exact: true })).toBeVisible()
  await dialog.locator('button.ant-btn-primary').click()
  await expect(dialog).toBeHidden()
  expect(saved).toEqual([{ digest: info.digest, autoRestart: false, scope: { hosts: [], domains: ['example.org', 'api.example.org'], events: [] } }])
})

test('回退前展示历史权限，确认后按两个包摘要和快照 ID 切换', async ({ page }) => {
  const previous = { id: 3, version: '0.9.0', digest: 'b'.repeat(64), source: 'zip', verified: true, action: 'upgrade', replacedBy: info.version, permissions: ['events'], createdAt: '2026-01-01T00:00:00Z' }
  let restored = false
  await page.route('**/api/plugins', route => route.fulfill({ json: [{ ...info, version: restored ? previous.version : info.version, approved: true, running: false, enabled: false }] }))
  await page.route('**/api/plugins/sample/history', route => route.fulfill({ json: [previous] }))
  await page.route('**/api/plugins/sample/rollback', route => {
    expect(route.request().postDataJSON()).toEqual({ current: info.digest, digest: previous.digest, revision: previous.id })
    restored = true
    return route.fulfill({ json: { ok: true } })
  })
  await page.goto('/plugins')
  await page.getByRole('button', { name: /更\s*多/ }).click()
  await page.getByRole('menuitem', { name: '版本历史' }).click()
  await expect(page.getByText(`SHA-256 · ${previous.digest}`)).toBeVisible()
  await expect(page.getByText('申请的权限: events')).toBeVisible()
  await page.getByRole('button', { name: '回退到此快照' }).click()
  expect(restored).toBe(false)
  await page.locator('.ant-popover button.ant-btn-primary').click()
  await expect(page.getByText(/ID: sample · v0.9.0/)).toBeVisible()
  await expect(page.getByText('已停用', { exact: true })).toBeVisible()
})

test('首次启用失败仍刷新自动回退状态，运行诊断区分回调异常与进程退出', async ({ page }) => {
  let attempted = false
  await page.route('**/api/plugins', route => route.fulfill({ json: [{
    ...info, approved: true, running: false, enabled: false, pendingValidation: !attempted,
    state: attempted ? 'rolled_back' : 'disabled', version: attempted ? '0.9.0' : info.version,
  }, {
    ...info, id: 'other', name: 'Other', approved: true, running: true, enabled: true, health: 'degraded',
    callbacks: [{ name: 'event#1', calls: 4, failures: 3, consecutive: 2, durationMillis: 12, lastError: 'panic', lastFailure: '2026-01-01T00:00:00Z' }],
  }] }))
  await page.route('**/api/plugins/sample/enable', route => {
    attempted = true
    return route.fulfill({ status: 400, json: { error: '初始化失败' } })
  })
  await page.route('**/api/plugins/other/diagnostics', route => route.fulfill({ json: [{ kind: 'event#1', reason: 'panic', createdAt: '2026-01-01T00:00:00Z' }] }))
  await page.route('**/api/plugins/other/logs', route => route.fulfill({ json: ['fixture entry'] }))
  await page.goto('/plugins')
  await expect(page.getByText(/待首次启用验证/)).toBeVisible()
  await page.getByRole('button', { name: /^启\s*用$/ }).click()
  await expect(page.getByText('已回退 · 已停用')).toBeVisible()
  await expect(page.getByText(/ID: sample · v0.9.0/)).toBeVisible()
  await expect(page.getByText('运行中 · 回调异常')).toBeVisible()
  await page.getByRole('button', { name: '运行诊断' }).last().click()
  await expect(page.getByText(/连续失败 2 次/)).toBeVisible()
  await expect(page.getByText(/event#1: panic/)).toBeVisible()
})

test('卡片等大、长描述默认收起可展开、显示声明图标并支持点击更新', async ({ page }) => {
  const longDesc = '这是一个非常长的插件描述，用来验证当插件说明文字过多时卡片会自动折叠为三行，避免单个卡片把整行高度撑开，同时保持同排其它卡片大小一致并提供展开全文按钮供用户按需阅读完整说明。'
  const shortDesc = '简短描述。'
  let version = '1.0.0'
  let upgraded = 0
  const listPayload = () => [
    { ...info, id: 'alpha', name: 'Alpha', icon: 'rocket', version, description: longDesc, approved: true, running: true, enabled: true, update: version === '1.0.0' ? { id: 'alpha', version: '1.2.0', source: 'github', url: 'https://github.com/acme/alpha/releases/download/v1.2.0/alpha.zip' } : undefined },
    { ...info, id: 'beta', name: 'Beta', version: '0.5.0', description: shortDesc, approved: true, running: false, enabled: false },
  ]
  await page.route('**/api/plugins', route => route.fulfill({ json: listPayload() }))
  await page.route('**/api/plugins/updates*', route => route.fulfill({ json: { autoUpdate: true, updates: {} } }))
  await page.route('**/api/plugins/inspect', route => {
    expect(route.request().postDataJSON().url).toContain('alpha.zip')
    return route.fulfill({ json: { ...info, id: 'alpha', name: 'Alpha', version: '1.2.0', digest: 'c'.repeat(64), description: longDesc, permissions: info.permissions } })
  })
  await page.route('**/api/plugins/alpha/upgrade?*', route => {
    upgraded++
    expect(new URL(route.request().url()).searchParams.get('digest')).toBe('c'.repeat(64))
    version = '1.2.0'
    return route.fulfill({ json: { ok: true } })
  })
  await page.goto('/plugins')
  const cards = page.locator('.plugin-card')
  await expect(cards).toHaveCount(2)
  const boxA = await cards.nth(0).boundingBox()
  const boxB = await cards.nth(1).boundingBox()
  expect(Math.abs((boxA?.height || 0) - (boxB?.height || 0))).toBeLessThan(2)
  await expect(cards.nth(0).locator('.plugin-icon svg')).toBeVisible()
  const desc = cards.nth(0).locator('.desc-text')
  await expect(desc).not.toHaveClass(/expanded/)
  await cards.nth(0).getByRole('button', { name: '展开全文' }).click()
  await expect(desc).toHaveClass(/expanded/)
  await cards.nth(0).getByRole('button', { name: '收起描述' }).click()
  await expect(desc).not.toHaveClass(/expanded/)
  await expect(cards.nth(0).getByText('新版本 v1.2.0')).toBeVisible()
  await cards.nth(0).getByRole('button', { name: /更\s*新/, exact: true }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toContainText('v1.0.0 → v1.2.0')
  await dialog.getByRole('button', { name: '授权并升级' }).click()
  await expect.poll(() => upgraded).toBe(1)
  await expect(cards.nth(0).getByText(/ID: alpha · v1.2.0/)).toBeVisible()
})

test('顶部操作按来源与维护分层，危险操作收进更多菜单并在窄屏不溢出', async ({ page }) => {
  await page.route('**/api/plugins', route => route.fulfill({ json: [
    { ...info, id: 'alpha', name: 'Alpha', approved: true, running: true, enabled: true, digest: info.digest, description: '外部插件描述' },
    { ...info, id: 'builtin', name: 'Builtin', builtin: true, approved: true, running: true, enabled: true },
  ] }))
  await page.route('**/api/plugins/updates*', route => route.fulfill({ json: { autoUpdate: true, updates: {} } }))
  await page.route('**/api/plugins/catalog', route => route.fulfill({ json: { configured: false } }))
  await page.goto('/plugins')

  const delivery = page.locator('.delivery-actions')
  await expect(delivery.locator('.ant-btn-primary')).toHaveCount(1)
  await expect(delivery.locator('.zip-btn')).toHaveClass(/ant-btn-primary/)
  await expect(delivery.locator('.github-btn')).not.toHaveClass(/ant-btn-primary/)
  await expect(delivery.locator('.catalog-btn')).not.toHaveClass(/ant-btn-primary/)
  await expect(page.locator('.header-actions').getByRole('button')).toHaveCount(2)

  await delivery.locator('.catalog-btn').click()
  await expect(page.getByText('未连接插件目录', { exact: false })).toBeVisible()
  await page.keyboard.press('Escape')

  const firstCard = page.locator('.plugin-card').first()
  await firstCard.getByRole('button', { name: /更\s*多/ }).click()
  await page.getByRole('menuitem', { name: '卸载', exact: true }).click()
  const confirm = page.getByRole('dialog')
  await expect(confirm).toContainText('卸载并删除插件包')
  await confirm.getByRole('button', { name: /取\s*消/ }).click()
  await expect(confirm).toBeHidden()

  await page.setViewportSize({ width: 390, height: 844 })
  await expect.poll(() => page.evaluate(() => {
    const actions = document.querySelector<HTMLElement>('.delivery-actions')
    return !!actions && actions.scrollWidth <= actions.clientWidth + 1
  })).toBe(true)
  const buttons = await delivery.locator('.ant-btn').all()
  const boxes = []
  for (const button of buttons) {
    const box = await button.boundingBox()
    expect(box).not.toBeNull()
    expect(box!.x).toBeGreaterThanOrEqual(0)
    expect(box!.x + box!.width).toBeLessThanOrEqual(390)
    expect(box!.height).toBeGreaterThanOrEqual(40)
    boxes.push(box!)
  }
  const widths = boxes.map(box => box.width)
  expect(Math.max(...widths) - Math.min(...widths)).toBeLessThan(1)
})

test('常规设置中的插件自动更新默认开启并可关闭保存', async ({ page }) => {
  let autoUpdate = true
  const saved: boolean[] = []
  await page.route('**/api/settings/plugins', route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: { autoUpdate } })
    autoUpdate = route.request().postDataJSON().autoUpdate
    saved.push(autoUpdate)
    return route.fulfill({ json: { ok: true, autoUpdate } })
  })
  await page.goto('/settings')
  const toggle = page.locator('.ant-form-item', { hasText: '自动更新插件' }).getByRole('switch')
  await expect(toggle).toBeVisible()
  await expect(toggle).toHaveAttribute('aria-checked', 'true')
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-checked', 'false')
  expect(saved).toEqual([false])
})

test('多个菜单使用各自路径，沙箱 SDK 只访问本实例，主机选择只交付名称和 ID', async ({ page }) => {
  await page.route('**/api/plugins/menu', route => route.fulfill({ json: menus.map(m => ({ ...m, hostIds: [1] })) }))
  await page.route('**/api/hosts', route => route.fulfill({ json: [{ id: 1, name: 'local' }, { id: 2, name: 'outside' }] }))
  await page.route('**/plugin-assets/sample/**', route => {
    expect(new URL(route.request().url()).searchParams.get('_instance')).toBe(instance)
    return route.fulfill({ contentType: 'text/html; charset=utf-8', body: `<!doctype html><script>${sdk}</script>
      <div id="ready"></div><button id="select">选择</button><pre id="out"></pre><script>
      ZJP.ready.then(async ({path}) => {
        let isolated = false
        try { parent.document.title } catch { isolated = true }
        const result = await ZJP.request('/hello?name=world')
        const blocked = await ZJP.request('/../other').then(() => false, () => true)
        document.querySelector('#ready').textContent = [path, result, isolated, blocked].join(' ')
      })
      document.querySelector('#select').onclick = async () => {
        document.querySelector('#out').textContent = JSON.stringify(await ZJP.selectHost())
      }
      </script>` })
  })
  await page.route('**/api/plugin/sample/hello?*', route => {
    expect(route.request().headers()['x-zjpanel-plugin-instance']).toBe(instance)
    return route.fulfill({ contentType: 'text/plain', body: 'hello' })
  })
  await page.goto('/plugin/sample')
  const frame = page.frameLocator('iframe')
  await expect(frame.locator('#ready')).toHaveText('/ hello true true')
  await page.getByText('详情页', { exact: true }).first().click()
  await expect(frame.locator('#ready')).toHaveText('/details?tab=api hello true true')
  await frame.locator('#select').click()
  await expect(page.getByRole('button', { name: 'local · #1' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'outside · #2' })).toHaveCount(0)
  await page.getByRole('button', { name: 'local · #1' }).click()
  await expect(frame.locator('#out')).toHaveText('{"id":1,"name":"local"}')
  await page.getByText('插件首页', { exact: true }).first().click()
  await expect(frame.locator('#ready')).toHaveText('/ hello true true')
})
