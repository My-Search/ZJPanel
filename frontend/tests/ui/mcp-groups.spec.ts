import { test, expect, type Page } from '@playwright/test'

const mk = (name: string, group = '', groupLabel = '', extra: Record<string, unknown> = {}) => ({
  name, group, groupLabel, groupSummary: `${groupLabel || '常驻'}摘要`, owner: group.startsWith('plugin:') ? group.slice(7) : 'core',
  category: 'test', legacy: false, mutating: false, destructive: false, actions: null, description: '独立工具功能说明文本', ...extra,
})

const fixtureTools = [
  mk('read_file'),
  mk('expand_tools'),
  mk('plugin_manage', '', '', { actions: { list: { mutating: false }, enable: { mutating: true } } }),
  mk('list_sites', '', '', { legacy: true }),
  mk('site_admin', 'site', '网站运维', { actions: { list: { mutating: false }, create: { mutating: true } } }),
  mk('app_admin', 'app', '应用运维'),
  mk('waf_overview', 'waf', 'WAF 实时防护'),
  mk('waf_simulate', 'waf', 'WAF 实时防护'),
  mk('browser_admin', 'plugin:browser', 'Agent浏览器'),
]

test('MCP 页面：工具组默认全部收起、可展开与收起、搜索自动展开、旧版默认收起', async ({ page, baseURL }) => {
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
  const coreCard = page.locator('.core-tools-card')
  const groupsCard = page.locator('.grouped-tools-card')
  await expect(coreCard.getByText('read_file')).toBeVisible()
  await page.screenshot({ path: 'C:/Users/zhuangjie/AppData/Local/Temp/mcp-groups-default.png' })
  await expect(coreCard.getByText('list_sites')).toHaveCount(0)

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

  await groupsCard.getByPlaceholder('搜索组、工具名、动作或说明').fill('waf_simulate')
  await expect(wafPanel.getByText('waf_simulate')).toBeVisible()
  await expect(sitePanel.getByText('site_admin')).toHaveCount(0)

  await groupsCard.getByPlaceholder('搜索组、工具名、动作或说明').fill('')
  const legacyHeader = page.locator('.legacy-tools-card .ant-collapse-header')
  await expect(page.getByText('list_sites')).toBeHidden()
  await legacyHeader.click()
  await expect(page.getByText('list_sites')).toBeVisible()
  expect(errors).toEqual([])
})
