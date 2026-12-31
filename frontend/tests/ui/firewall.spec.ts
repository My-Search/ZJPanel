import { test, expect, type Page } from '@playwright/test'
import { defaults } from '../../src/components/firewall/policy'

// 完整主机页 + 模拟 HTTP 回执。浏览器端不得连接真实主机或向真实面板下发规则。
async function openFirewall(page: Page, baseURL: string, failOnce = false) {
  const root = '/api/hosts/2/firewall'
  const api: Record<string, unknown> = {
    '/api/auth/status': { initialized: true, loggedIn: true, username: 'admin' },
    '/api/settings/locale': { initialized: true, mode: 'manual', locale: 'zh-CN' },
    '/api/settings/timezone': { initialized: true, timezone: 'Asia/Shanghai' },
    '/api/update/current': { version: '1.0.0' }, '/api/plugins/menu': [],
    '/api/hosts': [{ id: 2, name: 'gateway', online: true, claimed: true, os: 'linux', caps: 'firewall,firewall_v2,firewall_v3', agentStatus: 'online' }],
    '/api/hosts/2/events': [], '/api/hosts/2/metrics': { online: true, metrics: { ports: [] } },
    [`${root}/check-sites`]: [{ id: 7, domain: 'health.example' }],
    [`${root}/revisions`]: [2, 1].map(revision => ({ id: revision, revision, status: 'confirmed', createdAt: '2026-01-01T00:00:00Z' })),
  }
  const rule = { id: 1, protocol: 'tcp', portSpec: '443', sourceCidr: '', comment: 'HTTPS', enabled: true }
  const original = { enabled: true, settings: defaults(), confirmTimeoutSec: 180 }
  const policy = { ...original, status: 'active', dirty: false, revision: 3 }
  const writes: { path: string; body: Record<string, unknown> }[] = []
  const state = () => ({
    online: true, advanced: true, panelPort: 9000, policy, rules: [rule],
    agent: {
      nftAvailable: true, drift: false, detectedSSH: [22], bound: { tcp: [22, 443, 9000], udp: [] },
      forwardChain: ['meta nfproto ipv4 tcp dport 8080 accept'],
      effective: { ...policy, sshPorts: [22], panelPort: 9000, rules: [rule], hits: { 0: { packets: 7, bytes: 770 } } },
      managed: { ...policy, hash: 'applied', appliedRevision: policy.revision, protocolScoped: true, remainingSeconds: 150, protectedKnown: true, protectedTcpPorts: [22, 9000] },
    },
  })
  await page.routeWebSocket('**/*', () => {})
  await page.route('**/*', route => {
    const req = route.request()
    const { origin, pathname: path } = new URL(req.url())
    if (origin !== new URL(baseURL).origin) return route.abort()
    if (!path.startsWith('/api/')) return route.continue()
    if (path.endsWith('/stream')) return route.fulfill({ status: 204 })
    if (path === `${root}/state`) return route.fulfill({ json: state() })
    if (path.startsWith(`${root}/revisions/`)) {
      const revision = Number(path.split('/').pop())
      return route.fulfill({ json: { revision, policy: original, status: 'confirmed', rules: [{ ...rule, portSpec: revision === 2 ? '8443' : '80' }] } })
    }
    if (path.startsWith(`${root}/`) && req.method() === 'POST') {
      const body = req.postDataJSON()
      writes.push({ path, body })
      if (path.endsWith('/apply')) {
        policy.revision++
        policy.settings = body.restoreRevision ? original.settings : body.settings
        policy.status = 'pending_confirm'
        const manualRequired = !!(body.restoreRevision || body.managementAck || policy.settings.manualConfirm)
        return route.fulfill({ json: { ...state(), revision: policy.revision, manualRequired } })
      }
      if (path.endsWith('/confirm')) {
        if (failOnce) {
          failOnce = false
          return route.fulfill({ status: 400, json: { code: 'network.firewall_check_failed', error: '站点核验失败' } })
        }
        policy.status = 'active'
        return route.fulfill({ json: state().agent })
      }
    }
    return route.fulfill({ json: api[path] ?? {} })
  })
  await page.addInitScript(() => {
    localStorage.setItem('zj.hosts.current', '2')
    localStorage.setItem('zj.hosts.tab', 'firewall')
  })
  await page.goto('/hosts')
  await expect(page.getByText('实际公网入站策略')).toBeVisible()
  return writes
}

const save = (page: Page) => page.getByRole('button', { name: '保存并生效' })
const manage = (page: Page) => page.getByRole('button', { name: '管理入口与核验' })

test('核对执行策略，取消草稿；手动确认与恢复不触发自动确认', async ({ page, baseURL }) => {
  const writes = await openFirewall(page, baseURL!)
  await expect(page.getByRole('row').filter({ hasText: 'TCP 443' }).filter({ hasText: '7 /' })).toBeHidden()
  await page.getByText('实际公网入站策略').click()
  await expect(page.getByRole('row').filter({ hasText: 'TCP 443' }).filter({ hasText: '7 /' })).toBeVisible()
  await expect(page.getByRole('row').filter({ hasText: 'TCP 8080' })).toContainText('独立端口转发')
  const toggle = page.locator('.fw-head [role=switch]')
  await toggle.click()
  await expect(page.getByText(/关闭端口门禁/)).toBeVisible()
  await page.locator('.ant-modal-footer button').first().click()
  await expect(toggle).toHaveAttribute('aria-checked', 'true')
  expect(writes).toHaveLength(0)
  await manage(page).click()
  await page.getByText('手动确认生效', { exact: true }).first().click()
  await save(page).click()
  const confirm = page.getByRole('button', { name: '确认生效' })
  await expect(confirm).toBeEnabled()
  await page.waitForTimeout(1800) // 越过 1.5 秒的自动确认窗口
  expect(writes.map(w => w.body)).toMatchObject([{ baseRevision: 3, settings: { manualConfirm: true } }])
  await confirm.click()
  await expect(page.locator('.fw-head')).toContainText('已生效 · 版本 #4')
  expect(writes[1].body).toEqual({ revision: 4, manual: true })
  await page.getByText('#2', { exact: true }).click()
  await page.locator('.compare .ant-select').click()
  await page.locator('.ant-select-item-option').filter({ hasText: '#1' }).click()
  await expect(page.locator('.diff .minus')).toContainText('80')
  await expect(page.locator('.diff .plus')).toContainText('8443')
  await page.getByRole('button', { name: '预览恢复' }).click()
  await save(page).click()
  await expect(confirm).toBeEnabled()
  expect(writes[2].body).toMatchObject({ baseRevision: 4, restoreRevision: 2 })
  expect(writes[2].body).not.toHaveProperty('rules')
})

test('限制管理来源必须确认备用通道，保留手动回滚', async ({ page, baseURL }) => {
  const writes = await openFirewall(page, baseURL!)
  await manage(page).click()
  await page.locator('.review .ant-select').first().click()
  await page.locator('.ant-select-item-option').filter({ hasText: '仅内部网络' }).click()
  await expect(save(page)).toBeDisabled()
  await expect(page.locator('.bindings')).toContainText('TCP 22')
  await page.getByText(/我已核对管理入口/).click()
  await save(page).click()
  await expect(page.getByRole('button', { name: '立即回滚' })).toBeEnabled()
  expect(writes[0].body).toMatchObject({ managementAck: true, settings: { ssh: { mode: 'internal' } } })
})

test('自动确认核验站点失败后仍可重试，保留原版本', async ({ page, baseURL }) => {
  const writes = await openFirewall(page, baseURL!, true)
  await manage(page).click()
  await page.locator('.review .ant-select').last().click()
  await page.locator('.ant-select-item-option').filter({ hasText: 'health.example' }).click()
  await save(page).click()
  await expect(page.getByText('站点核验失败')).toBeVisible()
  expect(writes.map(w => w.body)).toMatchObject([{ settings: { checkSiteId: 7 } }, { revision: 4 }])
  expect(writes[1].body).not.toHaveProperty('manual')
  await page.getByRole('button', { name: '确认生效' }).click()
  await expect(page.locator('.fw-head')).toContainText('已生效 · 版本 #4')
  expect(writes[2].body).toEqual({ revision: 4, manual: true })
})
