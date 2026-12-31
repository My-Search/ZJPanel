import { expect, test } from '@playwright/test'

const createdAt = '2026-06-09T08:00:00Z'
const session = { id: 7, title: '站点维护', source: 'manual', status: 'waiting_confirm', defenseMode: 'confirm', createdAt, updatedAt: createdAt }
const change = {
  id: 40, messageId: 8, sessionId: 7, runId: 5, tool: 'site_admin', action: 'conf_save', status: 'verified', target: 'demo.test',
  risk: 'write', check: 'site', recovery: 'manual', reason: '更正上游端口', diff: '- upstream 8080\n+ upstream 8081',
  approval: 'approved', evidence: 'loopback · HTTP 200', createdAt,
}
const incident = { id: 3, resource: 'site:demo.test', latest: 'sitecheck.down', count: 2, severity: 3, status: 'open', review: '', createdAt }
const approval = { sessionId: 7, messageId: 8, callId: 'call-1', toolName: 'site_admin', toolArgs: '{}', plan: { ...change, approval: 'pending', status: 'planned', evidence: '' } }

test.beforeEach(async ({ page, baseURL }) => {
  const errors: string[] = []
  page.on('pageerror', e => errors.push(e.message))
  page.on('close', () => expect(errors).toEqual([]))
  await page.routeWebSocket('**/*', () => {})
  let revised = false, restored = false
  await page.route('**/*', route => {
    const url = new URL(route.request().url())
    if (url.origin !== baseURL) return route.abort()
    const path = url.pathname
    if (!path.startsWith('/api/')) return route.continue()
    if (path === '/api/opsagent/sessions/7/confirm') revised = true
    if (path === '/api/opsagent/changes/40/restore') restored = true
    const api: Record<string, unknown> = {
      '/api/auth/status': { initialized: true, loggedIn: true, username: 'admin' },
      '/api/settings/locale': { initialized: true, mode: 'manual', locale: 'zh-CN' },
      '/api/settings/timezone': { initialized: true, timezone: 'Asia/Shanghai' },
      '/api/plugins/menu': [], '/api/hosts': [], '/api/sites': [], '/api/compose/scan': [],
      '/api/opsagent/config': { llm: { ready: true, providers: [], reasoningEfforts: [] }, agent: { defenseMode: 'confirm' }, events: [] },
      '/api/opsagent/sessions': { items: [session], total: 1 },
      '/api/opsagent/sessions/7': { ...session, activeApproval: revised ? null : approval },
      '/api/opsagent/sessions/7/messages': [],
      '/api/opsagent/records/changes': { items: restored ? [{ ...change, status: 'rolled_back', recovery: 'none' }] : [change] },
      '/api/opsagent/records/incidents': { items: [incident] },
      '/api/opsagent/records/signals': { items: [], report: { sessions: 1, changes: 1, recent: [change] } },
    }
    return route.fulfill({ json: api[path] ?? { items: [] } })
  })
  await page.goto('/hosts')
  await page.locator('.ops-btn').click()
  await expect(page.locator('.om-confirm')).toContainText('更正上游端口')
})

test('退回修改使用原审批身份，不会同时批准变更', async ({ page }) => {
  const card = page.locator('.om-confirm')
  await expect(card).toContainText('+ upstream 8081')
  await card.getByText('修改方案', { exact: true }).click()
  await card.locator('textarea').fill('请先检查另一个入口')
  const request = page.waitForRequest('**/sessions/7/confirm')
  await card.getByText('驳回并重新规划').click()
  expect((await request).postDataJSON()).toEqual({ callId: 'call-1', messageId: 8, approve: false, feedback: '请先检查另一个入口' })
  await expect(card).toHaveCount(0)
})

test('恢复只提交变更编号，事件复盘显示独立验收证据', async ({ page }) => {
  const load = page.waitForRequest('**/records/changes?*')
  await page.locator('.records-open').click()
  expect(new URL((await load).url()).searchParams.get('sessionId')).toBe('7')
  const drawer = page.locator('.ant-drawer-content:visible').last()
  await expect(drawer).toContainText('HTTP 200')
  await drawer.getByText('恢复此项').click()
  const request = page.waitForRequest('**/changes/40/restore')
  await page.locator('.ant-popover:visible .ant-btn-primary').click()
  expect((await request).postDataJSON()).toEqual({ changeId: 40 })
  await expect(drawer.getByText('已回滚', { exact: true })).toBeVisible()
  await expect(drawer.getByText('恢复此项')).toHaveCount(0)
  await drawer.getByText('事件与复盘').click()
  await drawer.getByText('信号记录与复盘').click()
  await expect(drawer.locator('.report')).toContainText('HTTP 200')
  await drawer.locator('textarea').fill('已确认恢复')
  await drawer.getByText('确认结案').click()
  const review = page.waitForRequest('**/incidents/3/review')
  await drawer.getByText('保存复盘').click()
  expect((await review).postDataJSON()).toEqual({ review: '已确认恢复', days: 90, resolve: true })
})
