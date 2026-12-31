import { expect, test, type Page } from '@playwright/test'

// 只运行生产前端，所有业务数据均在本地模拟。用浏览器时钟跨过真实的刷新周期。
const host = { id: 2, name: 'gateway', claimed: true, online: true, agentStatus: 'online', os: 'linux', host: '192.0.2.2', port: 22 }
const summary = { geoLoaded: true, countries: [], cities: [], sites: [], statuses: {}, recent: [], total: 0 }
const responses: Record<string, unknown> = {
  '/api/auth/status': { initialized: true, loggedIn: true },
  '/api/plugins/menu': [], '/api/hosts': [host], '/api/hosts/2/events': [],
  '/api/hosts/2/metrics': { online: true, metrics: { cpu: 5, ports: [] } },
  '/api/hosts/2/processes': { processes: [], all: 0 },
  '/api/sites': [], '/api/compose/scan': [], '/api/compose/hidden': [],
  '/api/docker/containers': [], '/api/docker/containers/stats': [], '/api/logmap/summary': summary,
  '/api/opsagent/sessions': { items: [], total: 0 }, '/api/opsagent/running-count': { count: 2 },
  '/api/opsagent/config': { llm: { ready: true, providers: [], reasoningEfforts: [] }, agent: { defenseMode: 'confirm' }, events: [] },
  '/api/opsagent/ext-mcp': [], '/api/settings/audit': [],
  '/api/cert/tasks': [{ id: 7, name: 'example', domains: ['example.org'] }],
  '/api/cert/tasks/7/run': { runId: 8 }, '/api/cert/runs': [], '/api/cert/infos': [],
  '/api/cert/accounts': [], '/api/cert/credentials': [], '/api/cert/dns-providers': [],
  '/api/cert/targets': [], '/api/ssh/hosts': [],
}

test.beforeEach(async ({ page, baseURL }) => {
  await page.clock.install()
  await page.routeWebSocket('**/*', () => {})
  await page.route('**/*', route => {
    const url = new URL(route.request().url())
    if (url.origin !== baseURL) return route.abort()
    const path = url.pathname
    if (!path.startsWith('/api/')) return route.continue()
    if (path.endsWith('/stream')) return route.fulfill({ status: 204 })
    return route.fulfill({ json: responses[path] ?? {} })
  })
})

test.afterEach(async ({ page }) => {
  expect((await page.pageErrors()).map(e => e.message)).toEqual([])
})

async function hidden(page: Page, value: boolean) {
  await page.evaluate(hidden => {
    Object.defineProperty(document, 'hidden', { value: hidden, configurable: true })
    Object.defineProperty(document, 'visibilityState', { value: hidden ? 'hidden' : 'visible', configurable: true })
    document.dispatchEvent(new Event('visibilitychange'))
  }, value)
}

function countRequests(page: Page) {
  const counts = new Map<string, number>()
  page.on('request', r => {
    const url = new URL(r.url())
    if (url.searchParams.has('paths')) return // 请求树是独立的 24h 统计，不是地图主摘要
    counts.set(url.pathname, (counts.get(url.pathname) ?? 0) + 1)
  })
  return (...paths: string[]) => paths.map(path => counts.get(path) ?? 0)
}

const hosts = '/api/hosts'
const metrics = '/api/hosts/2/metrics'
const events = '/api/hosts/2/events'
const processes = '/api/hosts/2/processes'
const mapSummary = '/api/logmap/summary'

test('主机首次详情不重复，切走或隐藏时停止，切回只补一轮', async ({ page }) => {
  const count = countRequests(page)
  const samples = () => count(hosts, metrics, events, processes)
  await page.goto('/hosts')
  await page.getByRole('tab', { name: '进程' }).click()
  await expect.poll(samples).toEqual([1, 1, 1, 1])
  await page.clock.fastForward(5100)
  await expect.poll(samples).toEqual([2, 2, 1, 2])
  await hidden(page, true)
  await page.clock.fastForward(15000)
  await hidden(page, false)
  await expect.poll(samples).toEqual([3, 3, 2, 3])
  // 仪表盘也需要主机列表，使用应用页隔离计数。
  await page.getByRole('menuitem', { name: '应用' }).click()
  await expect(page).toHaveURL(/\/apps/)
  await hidden(page, true)
  await hidden(page, false)
  for (let i = 0; i < 3; i++) await page.clock.fastForward(5100)
  await page.getByRole('menuitem', { name: '主机' }).click()
  await expect(page.locator('.proc-table')).toBeVisible()
  await expect.poll(samples).toEqual([4, 4, 3, 4])
})

test('离开主机页后迟到的列表响应不能触发详情请求', async ({ page }) => {
  let release!: () => void
  const barrier = new Promise<void>(resolve => { release = resolve })
  await page.route('**/api/hosts', async route => { await barrier; await route.fulfill({ json: [host] }) })
  const count = countRequests(page)
  await page.goto('/hosts')
  await expect.poll(() => count(hosts)).toEqual([1])
  await page.getByRole('menuitem', { name: '应用' }).click()
  await expect(page).toHaveURL(/\/apps/)
  const done = page.waitForResponse('**/api/hosts')
  release()
  await (await done).finished()
  await page.clock.fastForward(6000)
  await page.getByRole('menuitem', { name: '主机' }).click()
  await expect(page.getByRole('tab', { name: '进程' })).toBeVisible()
  await expect.poll(() => count(hosts, metrics, events)).toEqual([2, 1, 1])
})

test('证书日志逐行推送不逐行拉列表，隐藏期间的终态在回来时补齐', async ({ page }) => {
  const count = countRequests(page)
  const detail = '/api/cert/runs/8'
  const list = '/api/cert/runs'
  let send!: (line: string) => void
  let ended = false
  await page.routeWebSocket(/\/api\/ws\?topic=cert-run&/, socket => {
    send = line => socket.send(JSON.stringify({ type: 'log', runId: 8, line }))
  })
  await page.route('**/api/cert/runs/8', r => r.fulfill({ json: ended
    ? { status: 'success', log: 'finished' } : { status: 'running', log: 'start\n' } }))
  await page.goto('/certs')
  await page.getByRole('button', { name: '立即执行' }).click()
  const log = page.locator('.runlog')
  await expect(log).toContainText('start')
  await expect.poll(() => count(detail, list)).toEqual([1, 2])
  for (let i = 0; i < 12; i++) send(`line-${i}`)
  await expect(log).toContainText('line-11')
  await hidden(page, true)
  ended = true
  await page.clock.fastForward(8000)
  expect(count(detail, list)).toEqual([1, 2])
  await hidden(page, false)
  await expect(log).toHaveText('finished')
  await page.clock.fastForward(8000)
  await expect.poll(() => count(detail, list)).toEqual([2, 4])
})

test('备份快照和实时日志按行号合并，切走后迟到的终态不启动下一轮请求', async ({ page }) => {
  const count = countRequests(page)
  const requests = () => count('/api/backup/job', '/api/backup/jobs', '/api/backup/list')
  let send!: () => void
  await page.routeWebSocket(/\/api\/ws\?topic=backup-job&/, socket => {
    send = () => socket.send(JSON.stringify({ type: 'log', idx: 1, line: 'second' }))
  })
  const overlap = Promise.withResolvers<void>()
  const finish = Promise.withResolvers<void>()
  let round = 0
  await page.route('**/api/backup/job?*', async route => {
    const frame = ++round
    if (frame === 2) await overlap.promise
    if (frame === 3) await finish.promise
    const since = Number(new URL(route.request().url()).searchParams.get('since'))
    const lines = ['first', 'second', 'third', 'finished'].slice(0, frame === 1 ? 1 : frame === 2 ? 3 : 4)
    await route.fulfill({ json: { job: { id: 'job-a', kind: 'create', status: frame < 3 ? 'running' : 'success',
      start: since, total: lines.length, lines: lines.slice(since) } } })
  })
  await page.goto('/settings?tab=backup')
  const log = page.locator('.runlog')
  await expect(log).toHaveText('first')
  await expect.poll(requests).toEqual([1, 1, 1])
  await page.clock.fastForward(2100)
  await expect.poll(requests).toEqual([2, 1, 1])
  send()
  await expect(log).toContainText('second')
  overlap.resolve()
  await expect(log).toHaveText('first second third')
  await page.clock.fastForward(2100)
  await expect.poll(requests).toEqual([3, 1, 1])
  await page.getByRole('menuitem', { name: '应用' }).click()
  await expect(page).toHaveURL(/\/apps/)
  const last = page.waitForResponse('**/api/backup/job?*')
  finish.resolve()
  await (await last).finished()
  await page.clock.fastForward(8000)
  expect(requests()).toEqual([3, 1, 1])
  await page.getByRole('menuitem', { name: '设置' }).click()
  await expect(log).toHaveText('first second third finished')
  await page.clock.fastForward(8000)
  await expect.poll(requests).toEqual([4, 2, 2])
})

test('备份历史加载慢不阻塞当前任务，迟到的历史不能覆盖终态', async ({ page }) => {
  const count = countRequests(page)
  const history = Promise.withResolvers<void>()
  const job = { id: 'job-a', kind: 'create', status: 'running', target: 'docs', startedAt: new Date().toISOString() }
  await page.route('**/api/backup/jobs', async route => {
    const row = { ...job }
    if (row.status === 'running') await history.promise
    await route.fulfill({ json: { jobs: [row] } })
  })
  await page.route('**/api/backup/job?*', route => {
    const start = Number(new URL(route.request().url()).searchParams.get('since'))
    return route.fulfill({ json: { job: { ...job, start, total: start + 1, lines: [job.status] } } })
  })
  await page.goto('/settings?tab=backup')
  await expect(page.locator('.runlog')).toHaveText('running')
  await expect.poll(() => count('/api/backup/jobs')).toEqual([1])
  job.status = 'success'
  await page.clock.fastForward(2100)
  const row = page.locator('[data-row-key="job-a"]')
  await expect(row).toContainText('成功')
  const old = page.waitForResponse('**/api/backup/jobs')
  history.resolve()
  await (await old).finished()
  await page.clock.fastForward(4500)
  await expect(row).toContainText('成功')
  expect(count('/api/backup/job', '/api/backup/jobs')).toEqual([2, 2])
})

// 使用真实订阅代码，只替换浏览器的流源，精确控制丢帧、恢复和旧连接迟到的消息。
async function mockStream(page: Page) {
  await page.addInitScript(() => {
    const sources: EventSource[] = []
    Object.assign(window, { sources, EventSource: class {
      closed = false
      constructor(readonly url: string) { sources.push(this as unknown as EventSource) }
      close() { this.closed = true }
    } })
  })
  await page.goto('/map')
  await expect(page.locator('.map-box canvas').first()).toBeVisible()
  return async (loaded: boolean, index = -1) => {
    await page.evaluate(({ data, index }) => {
      const source = (window as any).sources.at(index)
      source.onmessage(new MessageEvent('message', { data: JSON.stringify({ type: 'summary', data }) }))
    }, { data: { ...summary, geoLoaded: loaded }, index })
  }
}

test('SSE 正常时无需 HTTP 摘要；缺帧后兜底，恢复与切走后停止兜底', async ({ page }) => {
  const count = countRequests(page)
  const send = await mockStream(page)
  await send(false)
  const badge = page.locator('.geo-tag-trigger')
  await expect(badge).toContainText('GeoIP 未加载')
  for (let i = 0; i < 3; i++) {
    await page.clock.fastForward(10000)
    await send(false)
  }
  expect(count(mapSummary)).toEqual([0])
  await page.clock.fastForward(15100)
  await expect(badge).toContainText('GeoIP 已加载')
  await send(false)
  await page.clock.fastForward(10000)
  await send(false)
  await page.clock.fastForward(10000)
  await hidden(page, true)
  await page.clock.fastForward(40000)
  expect(await page.evaluate(() => (window as any).sources.every((s: any) => s.closed))).toBe(true)
  await hidden(page, false)
  await page.clock.fastForward(3100)
  await expect(badge).toContainText('GeoIP 已加载')
  expect(count(mapSummary)).toEqual([2])
})

test('SSE 看门狗重连后丢弃原连接的迟到帧', async ({ page }) => {
  const send = await mockStream(page)
  await send(false)
  await page.clock.fastForward(36000)
  expect(await page.evaluate(() => (window as any).sources.map((s: any) => s.closed))).toEqual([true, false])
  await send(false)
  await send(true, 0)
  await expect(page.locator('.geo-tag-trigger')).toContainText('GeoIP 未加载')
})

test('切换统计窗口后迟到的 HTTP 和旧 SSE 不覆盖新摘要', async ({ page }) => {
  let release!: () => void
  const barrier = new Promise<void>(resolve => { release = resolve })
  await page.route('**/api/logmap/summary?*', async route => {
    if (route.request().url().includes('paths=')) return route.fallback()
    await barrier
    await route.fulfill({ json: summary })
  })
  const count = countRequests(page)
  const send = await mockStream(page)
  await page.clock.fastForward(3100)
  await expect.poll(() => count(mapSummary)).toEqual([1])
  await page.locator('.stats-range .ant-select').click()
  await page.getByText('最近 10 分钟', { exact: true }).click()
  await expect.poll(() => page.evaluate(() => (window as any).sources.at(-1).url)).toContain('minutes=10&')
  await send(false)
  await send(true, 0)
  const done = page.waitForResponse(r => r.url().includes('/api/logmap/summary?minutes=60&'))
  release()
  await (await done).finished()
  await page.clock.fastForward(1000)
  await expect(page.locator('.geo-tag-trigger')).toContainText('GeoIP 未加载')
})

test('仪表盘切走后才挂载的地图不订阅，回来与完整地图共用底图', async ({ page }) => {
  let release!: () => void
  const barrier = new Promise<void>(resolve => { release = resolve })
  await page.route('**/assets/RequestMap-*.js', async route => {
    await barrier
    await route.continue()
  })
  const count = countRequests(page)
  const mapRequests = () => count('/map/world.json', '/api/logmap/stream', mapSummary)
  const chunk = page.waitForRequest('**/assets/RequestMap-*.js')
  await page.goto('/dashboard', { waitUntil: 'domcontentloaded' })
  await page.locator('.map-slot').scrollIntoViewIfNeeded()
  const script = await chunk
  await page.getByRole('menuitem', { name: '应用' }).click()
  await expect(page).toHaveURL(/\/apps/)
  release()
  await (await script.response())!.finished()
  await page.clock.fastForward(16000)
  expect(mapRequests()).toEqual([0, 0, 0])
  await page.getByRole('menuitem', { name: '仪表盘' }).click()
  await expect(page.locator('.map-box canvas').first()).toBeVisible()
  await page.locator('a[href="/map"]').last().click()
  await expect(page).toHaveURL(/\/map/)
  await expect(page.locator('.map-box canvas').first()).toBeVisible()
  await expect.poll(() => count('/map/world.json', '/api/logmap/stream')).toEqual([1, 2])
})

function demoSession(status: string) {
  const createdAt = new Date().toISOString()
  return { id: 7, title: 'demo', source: 'manual', status, createdAt, updatedAt: createdAt, viewedAt: createdAt }
}

async function mockWorkbench(page: Page, messages: unknown[] = [], session = demoSession('idle')) {
  await page.route('**/api/opsagent/sessions?*', r => r.fulfill({ json: { items: [session], total: 1 } }))
  await page.route('**/api/opsagent/sessions/7', r => r.fulfill({ json: session }))
  await page.route('**/api/opsagent/sessions/7/**', r => r.fulfill({ json: r.request().url().includes('/messages') ? messages : { items: [] } }))
  await page.goto('/hosts')
  await page.locator('.ops-btn').click()
  const modal = page.locator('.ops-workbench .ant-modal')
  await expect(modal).toBeVisible()
  return modal
}

test('子任务详情只在可见时轮询，恢复读到终态不再重复拉取', async ({ page }) => {
  const count = countRequests(page)
  const base = '/api/opsagent/sessions/8'
  const requests = () => count(base, `${base}/messages`)
  let status = 'running'
  await page.route('**/api/opsagent/sessions/8', r => r.fulfill({ json: { status } }))
  await page.route('**/api/opsagent/sessions/8/messages?*', r => r.fulfill({ json: [] }))
  const subagent = { sessionId: 8, status, description: 'example' }
  await mockWorkbench(page, [{ id: 1, role: 'tool', content: '', createdAt: new Date().toISOString(), meta: JSON.stringify({ subagent }) }])
  await page.locator('.oss-pill').click()
  await expect.poll(requests).toEqual([1, 1])
  await page.clock.fastForward(1600)
  await expect.poll(requests).toEqual([2, 2])
  await hidden(page, true)
  await page.clock.fastForward(6000)
  expect(requests()).toEqual([2, 2])
  status = 'completed'
  await hidden(page, false)
  await expect(page.locator('.osad-status.st-completed')).toBeVisible()
  await page.clock.fastForward(6000)
  expect(requests()).toEqual([3, 3])
})

test('工作台从后台恢复与 WS 重新连接只补一轮会话数据', async ({ page }) => {
  const count = countRequests(page)
  const requests = () => count('/api/opsagent/sessions', '/api/opsagent/sessions/7/messages', '/api/opsagent/sessions/7/jobs')
  await mockWorkbench(page)
  await expect.poll(requests).toEqual([1, 1, 1])
  await hidden(page, true)
  await page.clock.fastForward(61000)
  expect(requests()).toEqual([1, 1, 1])
  await hidden(page, false)
  await expect.poll(requests).toEqual([2, 2, 2])
  await page.clock.fastForward(4000)
  expect(requests()).toEqual([2, 2, 2])
})

test('后台会话结束且详情先于列表返回时，恢复只读一次消息和列表', async ({ page }) => {
  const count = countRequests(page)
  const sessions = '/api/opsagent/sessions'
  const requests = () => count(sessions, `${sessions}/7`, `${sessions}/7/messages`)
  const session = demoSession('running')
  const modal = await mockWorkbench(page, [], session)
  await expect(modal.locator('.om-sess.st-running')).toBeVisible()
  await expect.poll(requests).toEqual([1, 1, 1])
  await hidden(page, true)
  await page.clock.fastForward(61000)
  session.status = 'idle'
  const list = Promise.withResolvers<void>()
  await page.route('**/api/opsagent/sessions?*', async route => { await list.promise; await route.fallback() })
  await hidden(page, false)
  await expect(modal.locator('.om-sess.st-idle')).toBeVisible()
  list.resolve()
  await page.clock.fastForward(31000)
  await expect.poll(requests).toEqual([2, 2, 2])
})

test('短暂切窗期间 WS 已重连，返回后只补一次断线消息', async ({ page }) => {
  let sockets = 0
  let disconnect!: () => Promise<void>
  await page.routeWebSocket(/\/api\/ws\?topic=opsagent&/, socket => {
    sockets++
    disconnect = () => socket.close()
  })
  const count = countRequests(page)
  const requests = () => count('/api/opsagent/sessions', '/api/opsagent/sessions/7/messages')
  const messages: unknown[] = []
  const modal = await mockWorkbench(page, messages)
  await expect.poll(requests).toEqual([1, 1])
  await hidden(page, true)
  await disconnect()
  messages.push({ id: 1, sessionId: 7, role: 'user', content: '断线期间的新消息', createdAt: new Date().toISOString() })
  // 首次退避 2s 加不满 500ms 的抖动，短于主动重建连接的 5s 门槛。
  await page.clock.fastForward(2800)
  await expect.poll(() => sockets).toBe(2)
  expect(requests()).toEqual([1, 1])
  await hidden(page, false)
  await expect(modal).toContainText('断线期间的新消息')
  await page.clock.fastForward(2500)
  expect(requests()).toEqual([2, 2])
  expect(sockets).toBe(2)
})

test('短暂切窗时详情单独读到终态仍补齐消息，缺少清单时只在选中时补拉', async ({ page }) => {
  const count = countRequests(page)
  const base = '/api/opsagent/sessions/7'
  const requests = () => count(base, `${base}/messages`, `${base}/todos`)
  const session = demoSession('running')
  const modal = await mockWorkbench(page, [], session)
  await expect.poll(requests).toEqual([1, 1, 1])
  await hidden(page, true)
  await page.clock.fastForward(2000)
  session.status = 'idle'
  await hidden(page, false)
  await expect(modal.locator('.om-sess.st-idle')).toBeVisible()
  await expect.poll(requests).toEqual([2, 2, 1])
  await page.clock.fastForward(31000)
  expect(requests()).toEqual([2, 2, 1])
})

test('短暂切窗只检查运行中的命令，迟到的快照不能让已结束的命令重新出现', async ({ page }) => {
  const count = countRequests(page)
  const base = '/api/opsagent/sessions/7'
  const requests = () => count(base, `${base}/messages`, `${base}/jobs`)
  let send!: (items: unknown[]) => void
  await page.routeWebSocket(/\/api\/ws\?topic=opsagent&/, socket => {
    send = items => socket.send(JSON.stringify({ type: 'jobs', sessionId: 7, items }))
  })
  const first = page.waitForResponse('**/api/opsagent/sessions/7/jobs')
  const modal = await mockWorkbench(page)
  await (await first).finished()
  const running = [{ id: 42, status: 'running', startedAt: new Date().toISOString() }]
  send(running)
  const pill = modal.locator('.obj-pill')
  await expect(pill).toBeVisible()
  const snapshot = Promise.withResolvers<void>()
  await page.route('**/api/opsagent/sessions/7/jobs', async route => {
    await snapshot.promise
    await route.fulfill({ json: { items: running } })
  })
  await hidden(page, true)
  await page.clock.fastForward(2000)
  await hidden(page, false)
  await expect.poll(requests).toEqual([1, 1, 2])
  send([])
  await expect(pill).toBeHidden()
  const old = page.waitForResponse('**/api/opsagent/sessions/7/jobs')
  snapshot.resolve()
  await (await old).finished()
  await page.clock.fastForward(6100)
  await expect(pill).toBeHidden()
  expect(requests()).toEqual([1, 1, 2])
})

test('工作台首次自动选中会话和重新打开各只加载一次会话数据', async ({ page }) => {
  const count = countRequests(page)
  const base = '/api/opsagent/sessions/7'
  const requests = () => count(...['messages', 'queue', 'drafts', 'jobs'].map(key => `${base}/${key}`))
  const session = { ...demoSession('idle'), todos: [{ id: 't1', content: '核对站点状态', status: 'pending' }] }
  const modal = await mockWorkbench(page, [], session)
  await expect.poll(requests).toEqual([1, 1, 1, 1])
  await expect(modal.locator('.om-todo-now')).toHaveText('核对站点状态')
  expect(count(`${base}/todos`)).toEqual([0])
  await modal.locator('.ant-modal-close').click()
  await expect(modal).toBeHidden()
  await page.clock.fastForward(31000)
  expect(requests()).toEqual([1, 1, 1, 1])
  await page.locator('.ops-btn').click()
  await expect(modal).toBeVisible()
  await expect.poll(requests).toEqual([2, 2, 2, 2])
})

test('登录页仅加载当前语言和表单，工作台首次点击后才下载，角标仍常驻', async ({ page }) => {
  const chunks: string[] = []
  page.on('request', r => { if (r.resourceType() === 'script') chunks.push(new URL(r.url()).pathname) })
  await page.route('**/api/auth/status', r => r.fulfill({ json: { initialized: true, loggedIn: false } }), { times: 1 })
  await page.goto('/login?lang=en')
  await expect(page.locator('.login-form input')).toHaveCount(2)
  expect(chunks.join(' ')).toContain('/en-US-')
  expect(chunks.join(' ')).not.toMatch(/zh-CN-|panelComponents-|OpsAgentWorkbench-/)
  await page.goto('/hosts')
  await expect(page.locator('.ops-btn')).toBeVisible()
  await expect(page.locator('.ant-badge').filter({ has: page.locator('.ops-btn') })).toContainText('2')
  await page.clock.fastForward(6000)
  expect(chunks.join(' ')).not.toMatch(/OpsAgentWorkbench-|StreamMarkdown-|AppsPage-|SettingsPage-/)
  await page.locator('.ops-btn').click()
  await expect(page.locator('.ops-workbench .ant-modal')).toBeVisible()
  expect(chunks.join(' ')).toContain('/OpsAgentWorkbench-')
})
