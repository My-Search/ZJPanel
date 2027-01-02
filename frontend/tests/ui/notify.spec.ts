import { expect, test } from '@playwright/test'

const settingsFixture = {
  smtpHost: 'smtp.example.com',
  smtpPort: 465,
  smtpUser: 'bot@example.com',
  hasPass: true,
  smtpFrom: '',
  smtpFromAlias: 'ZJPanel',
  rcpt: 'ops@example.com',
  hasWeComWebhook: true,
  hasDingTalkWebhook: false,
  hasDingTalkSecret: false,
  hasFeishuWebhook: false,
  hasFeishuSecret: false,
  webhookTargets: [
    { id: 'wh-1', name: '主接收端', urlPreview: 'https://hooks-a.example.com/…', enabled: true, hasSecret: true },
  ],
  subs: {},
  channels: ['email', 'wecom', 'dingtalk', 'feishu', 'webhook'],
  types: [
    { key: 'site.down', source: 'core', sourceName: '站点监控', title: '站点离线告警', description: '站点连续探测失败时发送', level: 'error', default: true },
    { key: 'cert.expiring', source: 'core', sourceName: '证书管理', title: '证书到期提醒', level: 'warn', default: true },
    { key: 'backup.done', source: 'core', sourceName: '备份', title: '备份完成', level: 'info', default: false },
  ],
}

async function mockNotifyApi(page: import('@playwright/test').Page) {
  await page.routeWebSocket('**/*', () => {})
  await page.route('**/*', route => {
    const url = new URL(route.request().url())
    if (!url.pathname.startsWith('/api/')) return route.continue()
    const path = url.pathname
    if (path === '/api/auth/status') return route.fulfill({ json: { initialized: true, loggedIn: true, username: 'admin' } })
    if (path === '/api/settings/locale') return route.fulfill({ json: { initialized: true, mode: 'manual', locale: 'zh-CN' } })
    if (path === '/api/settings/timezone') return route.fulfill({ json: { initialized: true, timezone: 'Asia/Shanghai' } })
    if (path === '/api/notify/unread') return route.fulfill({ json: { unread: 2 } })
    if (path === '/api/notify/list') return route.fulfill({ json: { list: [], unread: 0 } })
    if (path === '/api/notify/settings') return route.fulfill({ json: settingsFixture })
    if (path === '/api/notify/test') return route.fulfill({ json: { ok: true } })
    if (path.endsWith('/stream')) return route.fulfill({ status: 204 })
    return route.fulfill({ json: {} })
  })
}

async function openDrawer(page: import('@playwright/test').Page) {
  await page.goto('/dashboard')
  await page.locator('.bell-btn').first().click()
  const link = page.locator('.nb-link', { hasText: '通知设置' })
  await expect(link).toBeVisible()
  await link.click()
  const drawer = page.locator('.ant-drawer-content-wrapper .nb-sec').first()
  await expect(drawer).toBeVisible()
  return page.locator('.ant-drawer-open .ant-drawer-content').last()
}

test('通知设置抽屉：分区清晰、开关状态与订阅覆盖交互正常', async ({ page }) => {
  await mockNotifyApi(page)
  const drawer = await openDrawer(page)

  await expect(drawer.locator('.nb-sec')).toHaveCount(2)
  await expect(drawer.locator('.ant-alert')).toHaveCount(0)
  await expect(drawer.locator('.help-tip')).not.toHaveCount(0)
  await expect(drawer.locator('.sub-row').first().locator('.sub-level')).toContainText('错误')

  const wecomTab = drawer.getByRole('tab', { name: '企业微信' })
  await wecomTab.click()
  const panel = drawer.locator('.ant-tabs-tabpane-active')
  await expect(panel.getByRole('button', { name: '发送测试消息' })).toBeEnabled()
  await expect(panel.getByRole('checkbox')).toBeVisible()

  await drawer.locator('.sub-row').first().locator('.ant-switch').click()
  await expect(drawer.locator('.sub-row').first()).toContainText('已覆盖默认')

  const footerBtn = drawer.locator('.ant-drawer-footer').getByRole('button', { name: '保存设置' })
  await expect(footerBtn).toBeVisible()
  await footerBtn.click()
  await expect(footerBtn).toHaveText('保存设置')
})

test('通知设置抽屉：Webhook 多目标新增、留空保留与保存载荷正确', async ({ page }) => {
  await mockNotifyApi(page)
  let savedBody: any = null
  await page.route('**/api/notify/settings', route => {
    if (route.request().method() === 'PUT') {
      savedBody = route.request().postDataJSON()
      return route.fulfill({ json: { ok: true } })
    }
    return route.fulfill({ json: settingsFixture })
  })
  const drawer = await openDrawer(page)
  await drawer.getByRole('tab', { name: 'Webhook', exact: true }).click()
  const panel = drawer.locator('.ant-tabs-tabpane-active')
  const saveBtn = drawer.locator('.ant-drawer-footer').getByRole('button', { name: '保存设置' })
  await expect(panel.locator('.wh-target')).toHaveCount(1)
  await expect(panel.locator('.wh-target').first()).toContainText('主接收端')

  await saveBtn.click()
  await expect.poll(() => savedBody).not.toBeNull()
  expect(savedBody.webhookTargets).toEqual([
    expect.objectContaining({ id: 'wh-1', url: '', secret: '', enabled: true }),
  ])

  await panel.getByRole('button', { name: /添加目标/ }).click()
  await expect(panel.locator('.wh-target')).toHaveCount(2)
  const second = panel.locator('.wh-target').nth(1)
  await second.locator('input[name="zjpanel-wh-name-1"]').fill('备用接收端')
  await second.locator('input[name="zjpanel-wh-url-1"]').fill('https://hooks-b.example.com/notify')

  await panel.locator('.wh-target').first().getByRole('button', { name: '移除' }).click()
  await expect(panel.locator('.wh-target')).toHaveCount(1)
  await expect(panel.locator('.wh-target').first()).toContainText('备用接收端')

  savedBody = null
  await saveBtn.click()
  await expect.poll(() => savedBody).not.toBeNull()
  expect(savedBody.webhookTargets).toHaveLength(1)
  expect(savedBody.webhookTargets[0].url).toBe('https://hooks-b.example.com/notify')

  await panel.getByRole('button', { name: /添加目标/ }).click()
  savedBody = null
  await saveBtn.click()
  await expect(page.locator('.ant-message')).toContainText('请填写新添加 Webhook 目标的地址')
  expect(savedBody).toBeNull()
  await panel.locator('input[name="zjpanel-wh-url-1"]').fill('https://hooks-c.example.com/notify')

  await page.setViewportSize({ width: 390, height: 844 })
  const overflow = await drawer.evaluate(el => el.scrollWidth - el.clientWidth)
  expect(overflow).toBeLessThanOrEqual(0)
})

test('通知设置抽屉：桌面深浅色与移动端无横向溢出且保存栏可见', async ({ page }) => {
  await mockNotifyApi(page)
  const shots = 'node_modules/.tmp/notify-shots'

  for (const theme of ['dark', 'light'] as const) {
    await page.addInitScript(t => localStorage.setItem('zjpanel-theme', t), theme)
    await page.setViewportSize({ width: 1366, height: 768 })
    const drawer = await openDrawer(page)
    await page.screenshot({ path: `${shots}/desktop-${theme}.png` })
    const checkOverflow = await drawer.evaluate(el => el.scrollWidth <= el.clientWidth)
    expect(checkOverflow).toBe(true)
    const surfaces = await drawer.evaluate(el => {
      const body = el.querySelector('.ant-drawer-body')
      const sec = el.querySelector('.nb-sec')
      return { bodyBg: body ? getComputedStyle(body).backgroundColor : '', secBg: sec ? getComputedStyle(sec).backgroundColor : '' }
    })
    expect(surfaces.bodyBg).not.toBe(surfaces.secBg)
  }

  await page.setViewportSize({ width: 390, height: 844 })
  const drawer = await openDrawer(page)
  const metrics = await drawer.evaluate(el => ({ client: el.clientWidth, scroll: el.scrollWidth }))
  expect(metrics.scroll).toBeLessThanOrEqual(metrics.client)
  await drawer.locator('.sub-list').scrollIntoViewIfNeeded()
  await page.screenshot({ path: `${shots}/mobile-dark.png` })
  await expect(drawer.locator('.ant-drawer-footer').getByRole('button', { name: '保存设置' })).toBeVisible()
})
