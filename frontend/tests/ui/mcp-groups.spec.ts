import { test, expect } from '@playwright/test'

const mk = (name: string, group = '', groupLabel = '', extra: Record<string, unknown> = {}) => ({
  name, group, groupLabel, groupSummary: `${groupLabel || '常驻'}摘要`, owner: group.startsWith('plugin:') ? group.slice(7) : 'core',
  category: 'test', mutating: false, destructive: false, actions: null, description: '独立工具功能说明文本', ...extra,
})

const fixtureTools = [
  mk('read_file'),
  mk('expand_tools'),
  mk('plugin_manage', '', '', { actions: { list: { mutating: false }, enable: { mutating: true } } }),
  mk('site_admin', 'site', '网站运维', { actions: { list: { mutating: false }, create: { mutating: true } } }),
  mk('app_admin', 'app', '应用运维'),
  mk('waf_overview', 'waf', 'WAF 实时防护'),
  mk('waf_simulate', 'waf', 'WAF 实时防护'),
  mk('browser_admin', 'plugin:browser', 'Agent浏览器'),
]

test('MCP 页面：工具组展开收起、全局搜索、类型筛选与空态恢复', async ({ page, baseURL }) => {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  await page.route('**/*', route => {
    const r = route.request()
    const url = new URL(r.url())
    if (url.origin !== baseURL) return route.abort()
    const path = url.pathname
    if (!path.startsWith('/api/')) return route.continue()
    if (path === '/api/auth/status') return route.fulfill({ json: { initialized: true, loggedIn: true, username: 'admin' } })
    if (path === '/api/settings/locale') return route.fulfill({ json: { initialized: true, mode: 'manual', locale: 'zh-CN' } })
    if (path === '/api/update/current') return route.fulfill({ json: { version: '1.0.0' } })
    if (path === '/api/plugins/menu') return route.fulfill({ json: [] })
    if (path === '/api/mcp/keys') return route.fulfill({ json: [] })
    if (path === '/api/mcp/tools') return route.fulfill({ json: fixtureTools })
    return route.fulfill({ json: {} })
  })

  await page.goto('/dashboard')
  await page.getByRole('menuitem', { name: /MCP/ }).first().click()
  await expect(page).toHaveURL(/\/mcp$/)
  await expect(page.getByRole('heading', { level: 1, name: 'MCP 服务接入' })).toBeVisible()
  await expect(page.locator('.endpoint-url')).toContainText('/mcp')
  await expect(page.locator('.connect-card')).toBeVisible()
  await expect(page.locator('.quickstart-card')).toBeVisible()
  await expect(page.locator('.endpoint-stats')).toHaveCount(0)
  await expect(page.locator('.key-create-bar')).toHaveCount(0)

  const coreCard = page.locator('.core-tools-card')
  const groupsCard = page.locator('.grouped-tools-card')
  await expect(coreCard.getByText('read_file')).toBeVisible()
  await expect(coreCard.getByText('site_admin')).toHaveCount(0)
  await expect(page.locator('.legacy-tools-card')).toHaveCount(0)

  for (const key of ['site', 'app', 'waf', 'plugin:browser']) {
    await expect(groupsCard.locator('.tool-group-panel', { hasText: key }).first().locator('.ant-collapse-header')).toBeVisible()
  }
  const sitePanel = groupsCard.locator('.group-key-site')
  const wafPanel = groupsCard.locator('.group-key-waf')
  await expect(sitePanel.locator('.ant-table-row').first()).toBeHidden()
  await expect(wafPanel.locator('.ant-table-row').first()).toBeHidden()

  await sitePanel.locator('.ant-collapse-header').click()
  await expect(sitePanel.getByText('site_admin')).toBeVisible()
  await sitePanel.locator('.ant-collapse-header').click()
  await expect(sitePanel.locator('.ant-table-row').first()).toBeHidden()

  await groupsCard.getByRole('button', { name: '全部展开' }).click()
  await expect(sitePanel.getByText('site_admin')).toBeVisible()
  await expect(wafPanel.getByText('waf_simulate')).toBeVisible()
  await groupsCard.getByRole('button', { name: '全部收起' }).click()
  await expect(wafPanel.locator('.ant-table-row').first()).toBeHidden()

  const search = page.getByPlaceholder('搜索组、工具名、动作或说明')
  await search.fill('waf_simulate')
  await expect(wafPanel.getByText('waf_simulate')).toBeVisible()
  await expect(sitePanel.getByText('site_admin')).toHaveCount(0)
  await expect(coreCard).toHaveCount(0)

  await search.fill('read_file')
  await expect(coreCard.getByText('read_file')).toBeVisible()
  await expect(wafPanel).toHaveCount(0)

  await search.fill('no_such_tool_xyz')
  await expect(page.locator('.tools-empty-state')).toBeVisible()
  await page.locator('.tools-empty-state').getByRole('button', { name: '清除搜索' }).click()
  await expect(coreCard.getByText('read_file')).toBeVisible()

  await groupsCard.locator('.group-kind-filter').getByText('插件组', { exact: true }).click()
  await expect(groupsCard.locator('.group-key-plugin\\:browser')).toBeVisible()
  await expect(sitePanel).toHaveCount(0)
  await groupsCard.locator('.group-kind-filter').getByText('全部', { exact: true }).click()
  await expect(sitePanel).toBeVisible()

  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
  expect(errors).toEqual([])
})

test('MCP 页面：Key 弹窗校验、一次性密钥展示、作用域选择与吊销确认', async ({ page, baseURL }) => {
  let createdBody: Record<string, unknown> | null = null
  let keysData: any[] = [{ id: 1, name: 'existing-key', prefix: 'zjp_abc123', scope: 'read', createdAt: '2027-01-01T08:00:00Z', lastUsedAt: null }]

  await page.route('**/*', route => {
    const url = new URL(route.request().url())
    const method = route.request().method()
    if (!url.pathname.startsWith('/api/')) return route.continue()
    if (url.pathname === '/api/auth/status') return route.fulfill({ json: { initialized: true, loggedIn: true, username: 'admin' } })
    if (url.pathname === '/api/settings/locale') return route.fulfill({ json: { initialized: true, mode: 'manual', locale: 'zh-CN' } })
    if (url.pathname === '/api/update/current') return route.fulfill({ json: { version: '1.0.0' } })
    if (url.pathname === '/api/plugins/menu') return route.fulfill({ json: [] })
    if (url.pathname === '/api/mcp/keys' && method === 'POST') {
      createdBody = route.request().postDataJSON()
      const item = { id: 2, name: (createdBody as any).name, prefix: 'zjp_newkey1', scope: (createdBody as any).scope, createdAt: '2027-01-02T08:00:00Z', lastUsedAt: null }
      keysData.push(item)
      return route.fulfill({ json: { ...item, key: 'zjp_new_secret_only_once_abcdef' } })
    }
    if (url.pathname.startsWith('/api/mcp/keys/') && method === 'DELETE') {
      const id = Number(url.pathname.split('/').pop())
      keysData = keysData.filter(k => k.id !== id)
      return route.fulfill({ json: { ok: true } })
    }
    if (url.pathname === '/api/mcp/keys') return route.fulfill({ json: keysData })
    if (url.pathname === '/api/mcp/tools') return route.fulfill({ json: fixtureTools })
    return route.fulfill({ json: {} })
  })

  await page.goto('/dashboard')
  await page.getByRole('menuitem', { name: /MCP/ }).first().click()
  await expect(page.locator('.keys-table').getByText('existing-key')).toBeVisible()
  await expect(page.locator('.api-keys-card').getByRole('button', { name: /生成新 Key/ })).toHaveCount(1)

  await page.locator('.api-keys-card').getByRole('button', { name: /生成新 Key/ }).click()
  const dialog = page.getByRole('dialog')
  await expect(dialog).toBeVisible()
  await expect(dialog.locator('.scope-option')).toHaveCount(3)
  await expect(dialog.locator('.scope-option[data-scope="read"]')).toHaveClass(/ant-radio-wrapper-checked/)

  const nameInput = dialog.locator('#mcp-key-name')
  await nameInput.fill('')
  await dialog.getByRole('button', { name: /生成新 Key/ }).click()
  await expect(dialog.getByRole('alert')).toContainText('请输入 Key 名称')
  expect(createdBody).toBeNull()

  await nameInput.fill('claude-desktop')
  await dialog.locator('.scope-option[data-scope="write"]').click()
  await dialog.getByRole('button', { name: /生成新 Key/ }).click()
  await expect.poll(() => createdBody).toMatchObject({ name: 'claude-desktop', scope: 'write' })
  await expect(dialog.locator('.new-key-panel')).toContainText('zjp_new_secret_only_once_abcdef')
  await expect(page.locator('.keys-table').getByText('claude-desktop')).toBeVisible()

  await dialog.getByRole('button', { name: '我已保存，完成' }).click()
  await expect(dialog).toBeHidden()

  const row = page.locator('.keys-table tr', { hasText: 'claude-desktop' })
  await row.getByRole('button', { name: /吊销/ }).click()
  await page.getByRole('button', { name: /^确\s*认$/ }).click()
  await expect(page.locator('.keys-table').getByText('claude-desktop')).toHaveCount(0)
  await expect(page.locator('.keys-table').getByText('existing-key')).toBeVisible()
})
