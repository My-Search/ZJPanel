import { browserLabel, errText, isHTTPURL, normalizePanelBase, panelOrigin, panelPageURL, wsEndpoint } from './lib/util.js'
import { delMeta, getMeta, markAgentAction } from './lib/meta.js'
import {
  activateTab,
  closeTab,
  getRawTab,
  getTab,
  handleTabCreated,
  openTab,
  setTabVisible,
  snapshotTabs,
  visibleCount
} from './lib/browser-api.js'
import {
  back,
  cleanupIdle,
  clearLogs,
  click,
  detachTab,
  ensureAttached,
  evalScript,
  forward,
  hover,
  logs,
  navigate,
  press,
  reload,
  screenshot,
  scroll,
  select,
  snapshot,
  type,
  wait,
  withTabLock
} from './lib/page.js'

const CFG_KEY = 'zjBrowserConfig'
const ALARM = 'zj-browser-bridge'
const HEARTBEAT_MS = 20000
const PANEL_ACTIONS = new Set([
  'page.click', 'page.type', 'page.press', 'page.hover', 'page.scroll', 'page.select',
  'page.navigate', 'page.back', 'page.forward', 'page.reload', 'page.eval'
])

let cfg = { panelUrl: '', token: '', name: '' }
let ws = null
let retryTimer = null
let retryAttempt = 0
let heartbeatTimer = null
let tabsTimer = null
let status = { state: 'unpaired', error: '', profileId: 0, panelVersion: '' }
const blockedOrigins = new Set()
const previewTimers = new Map()

function chromeCall(fn, ...args) {
  return new Promise((resolve, reject) => {
    fn(...args, (result) => {
      const err = chrome.runtime.lastError
      if (err) reject(new Error(err.message))
      else resolve(result)
    })
  })
}

async function loadCfg() {
  const obj = await chrome.storage.local.get(CFG_KEY)
  cfg = { panelUrl: '', token: '', name: '', ...(obj[CFG_KEY] || {}) }
  return cfg
}

async function saveCfg(next) {
  cfg = { ...cfg, ...next }
  await chrome.storage.local.set({ [CFG_KEY]: cfg })
}

function setStatus(next) {
  status = { ...status, ...next }
  updateBadge()
}

function updateBadge() {
  const safe = (p) => Promise.resolve(p).catch(() => {})
  try {
    if (status.state === 'connected') {
      safe(chrome.action.setBadgeText({ text: 'ON' }))
      safe(chrome.action.setBadgeBackgroundColor({ color: '#16a34a' }))
    } else if (status.state === 'auth-error') {
      safe(chrome.action.setBadgeText({ text: '!' }))
      safe(chrome.action.setBadgeBackgroundColor({ color: '#dc2626' }))
    } else {
      safe(chrome.action.setBadgeText({ text: '' }))
    }
  } catch {
    /* ignore */
  }
}

function send(obj) {
  if (!ws || ws.readyState !== WebSocket.OPEN) return false
  try {
    ws.send(JSON.stringify(obj))
    return true
  } catch {
    return false
  }
}

function ensureAlarm() {
  try {
    Promise.resolve(chrome.alarms.create(ALARM, { periodInMinutes: 0.5 })).catch(() => {})
  } catch {
    /* 旧版 Chrome 不支持 periodInMinutes 时忽略 */
  }
}

function connect(force = false) {
  clearTimeout(retryTimer)
  retryTimer = null
  if (!cfg.panelUrl || !cfg.token) {
    setStatus({ state: 'unpaired', error: '' })
    return
  }
  if (status.state === 'auth-error' && !force) return
  if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING) && !force) return
  if (ws) {
    try { ws.close() } catch { /* ignore */ }
    ws = null
  }
  stopHeartbeat()
  setStatus({ state: 'connecting', error: '' })
  let endpoint
  try {
    endpoint = wsEndpoint(cfg.panelUrl)
    blockedOrigins.clear()
    blockedOrigins.add(panelOrigin(cfg.panelUrl))
  } catch (err) {
    setStatus({ state: 'error', error: errText(err) })
    return
  }
  const sock = new WebSocket(endpoint)
  ws = sock
  sock.onopen = () => {
    if (sock !== ws) return
    retryAttempt = 0
    send({
      type: 'hello',
      token: cfg.token,
      name: cfg.name || '',
      version: chrome.runtime.getManifest().version,
      browser: browserLabel(),
      ua: navigator.userAgent
    })
    startHeartbeat()
  }
  sock.onmessage = (ev) => {
    if (sock !== ws) return
    let msg
    try { msg = JSON.parse(ev.data) } catch { return }
    handlePanelMessage(msg).catch(() => { /* 单条消息异常不拖垮连接 */ })
  }
  sock.onclose = (ev) => {
    if (sock !== ws) return
    ws = null
    stopHeartbeat()
    if (ev.code === 4001) {
      setStatus({ state: 'auth-error', error: '配对令牌无效或已被轮换，请在扩展设置中重新填写' })
      return
    }
    if (ev.code === 4002) {
      setStatus({ state: 'disconnected', error: '该配对已被另一条扩展连接接管' })
      return
    }
    setStatus({ state: 'disconnected', error: ev.reason || '连接已断开' })
    scheduleRetry()
  }
  sock.onerror = () => {
    try { sock.close() } catch { /* ignore */ }
  }
}

function scheduleRetry() {
  if (status.state === 'auth-error') return
  clearTimeout(retryTimer)
  retryAttempt++
  const delay = Math.min(30000, 1000 * 2 ** Math.min(retryAttempt, 5)) + Math.random() * 500
  retryTimer = setTimeout(() => {
    if (!ws) connect()
  }, delay)
}

function startHeartbeat() {
  stopHeartbeat()
  heartbeatTimer = setInterval(() => {
    if (!send({ type: 'heartbeat', ts: Date.now() })) {
      stopHeartbeat()
    }
  }, HEARTBEAT_MS)
}

function stopHeartbeat() {
  if (heartbeatTimer) clearInterval(heartbeatTimer)
  heartbeatTimer = null
}

async function handlePanelMessage(msg) {
  switch (msg.type) {
    case 'welcome':
      blockedOrigins.clear()
      if (cfg.panelUrl) {
        try { blockedOrigins.add(panelOrigin(cfg.panelUrl)) } catch { /* ignore */ }
      }
      if (msg.panelOrigin) {
        try { blockedOrigins.add(new URL(msg.panelOrigin).origin) } catch { /* ignore */ }
      }
      setStatus({ state: 'connected', error: '', profileId: msg.profileId || 0, panelVersion: msg.panelVersion || '' })
      scheduleTabs('welcome')
      break
    case 'tick':
      send({ type: 'pong', ts: Date.now() })
      break
    case 'cmd':
      await handleCommand(msg)
      break
    default:
      break
  }
}

async function handleCommand(msg) {
  const id = msg.id || ''
  const method = msg.method || ''
  const params = msg.params || {}
  try {
    const result = await dispatch(method, params)
    send({ type: 'cmdResult', id, ok: true, result: result || {} })
    maybePreview(method, params)
  } catch (err) {
    send({ type: 'cmdResult', id, ok: false, error: errText(err) })
  }
}

function blockedByOrigin(url) {
  if (!blockedOrigins.size) return false
  try {
    return blockedOrigins.has(new URL(url).origin)
  } catch {
    return false
  }
}

async function requireTab(tabId, source) {
  if (!tabId) throw new Error('缺少 tabId')
  const tab = await getTab(tabId)
  if (!tab) throw new Error('标签页不存在')
  if (!isHTTPURL(tab.url) && tab.url !== 'about:blank') throw new Error('只能操作 http/https 页面')
  const meta = await getMeta(tabId)
  if (source === 'agent' && !meta.agentVisible) {
    throw new Error('该标签页未对 Agent 可见（需人工在面板「浏览器」页开启可见性）')
  }
  if (source === 'agent' && blockedByOrigin(tab.url)) {
    throw new Error('禁止 Agent 操作面板自身页面（避免利用已登录会话）')
  }
  return tab
}

async function withPage(tabId, source, fn) {
  const tab = await requireTab(tabId, source)
  return withTabLock(tabId, async () => {
    await ensureAttached(tabId, tab.url)
    return fn(tab)
  })
}

const AGENT_TAB_OPENING = new Set(['page.click', 'page.type', 'page.press', 'page.select', 'page.eval'])

async function dispatch(method, params) {
  const source = params.source === 'human' ? 'human' : 'agent'
  const tabId = Number(params.tabId) || 0
  if (source === 'agent' && AGENT_TAB_OPENING.has(method)) markAgentAction()
  switch (method) {
    case 'tabs.list':
      return { tabs: await snapshotTabs() }
    case 'tabs.open': {
      if (!isHTTPURL(params.url)) throw new Error('只允许打开 http/https URL')
      if (source === 'agent' && blockedByOrigin(params.url)) {
        throw new Error('禁止 Agent 打开面板自身页面')
      }
      if (source === 'agent') {
        // 先开 about:blank，附加调试器并开启 Runtime/Log/Network 后再导航：
        // 这样首屏的 console 异常与失败请求也能进入诊断记录。
        const tab = await openTab('about:blank', { active: params.active !== false, owner: 'agent', agentVisible: true })
        let warning = ''
        try {
          await ensureAttached(tab.tabId, 'about:blank')
        } catch (err) {
          warning = errText(err)
        }
        try {
          await withTabLock(tab.tabId, () => navigate(tab.tabId, params.url, params.waitMs || 15000))
        } catch (err) {
          warning = [warning, errText(err)].filter(Boolean).join('; ')
        }
        return { tab: await getRawTab(tab.tabId), warning }
      }
      const tab = await openTab(params.url, { active: params.active !== false, owner: 'human', agentVisible: !!params.visible })
      return { tab }
    }
    case 'tabs.close': {
      await requireTab(tabId, source)
      await closeTab(tabId)
      detachTab(tabId)
      return { ok: true }
    }
    case 'tabs.activate': {
      await requireTab(tabId, source)
      const tab = await activateTab(tabId)
      return { tab: await getRawTab(tab.id) }
    }
    case 'tabs.setVisible': {
      if (source !== 'human') throw new Error('标签页可见性只能由人工修改')
      const tab = await setTabVisible(tabId, !!params.visible)
      if (!params.visible) detachTab(tabId)
      return { tab }
    }
    case 'page.navigate':
      if (!isHTTPURL(params.url)) throw new Error('只允许导航到 http/https URL')
      if (source === 'agent' && blockedByOrigin(params.url)) {
        throw new Error('禁止 Agent 导航到面板自身页面')
      }
      return withPage(tabId, source, () => navigate(tabId, params.url, params.waitMs))
    case 'page.back':
      return withPage(tabId, source, () => back(tabId, params.waitMs))
    case 'page.forward':
      return withPage(tabId, source, () => forward(tabId, params.waitMs))
    case 'page.reload':
      return withPage(tabId, source, () => reload(tabId, params.waitMs))
    case 'page.snapshot':
      return withPage(tabId, source, () => snapshot(tabId, params.maxChars, params.maxElements))
    case 'page.click':
      return withPage(tabId, source, () => click(tabId, params))
    case 'page.type':
      return withPage(tabId, source, () => type(tabId, params, params.text || '', !!params.clear, !!params.submit))
    case 'page.press':
      return withPage(tabId, source, () => press(tabId, params.key, params.modifiers))
    case 'page.hover':
      return withPage(tabId, source, () => hover(tabId, params))
    case 'page.scroll':
      return withPage(tabId, source, () => scroll(tabId, params, params.deltaY))
    case 'page.select':
      return withPage(tabId, source, () => select(tabId, params, params.value))
    case 'page.wait':
      return withPage(tabId, source, () => wait(tabId, params.selector, params.ms))
    case 'page.logs':
      return withPage(tabId, source, () => logs(tabId, params.limit))
    case 'page.clearLogs':
      return withPage(tabId, source, () => clearLogs(tabId))
    case 'page.eval':
      return withPage(tabId, source, () => evalScript(tabId, params.expression))
    case 'page.screenshot':
      return withPage(tabId, source, () => screenshot(tabId, !!params.fullPage))
    default:
      throw new Error('未知指令: ' + method)
  }
}

// 每次 Agent 页面操作后主动截一帧：浏览器页不用轮询也能看到动作结果。
function maybePreview(method, params) {
  if (!PANEL_ACTIONS.has(method)) return
  const tabId = Number(params.tabId) || 0
  if (!tabId) return
  const source = params.source === 'human' ? 'human' : 'agent'
  schedulePreview(tabId, source)
}

function schedulePreview(tabId, source) {
  const old = previewTimers.get(tabId)
  if (old) clearTimeout(old)
  const timer = setTimeout(async () => {
    previewTimers.delete(tabId)
    try {
      const tab = await getTab(tabId)
      if (!tab || !isHTTPURL(tab.url)) return
      const meta = await getMeta(tabId)
      if (source === 'agent' && !meta.agentVisible) return
      if (source === 'agent' && blockedByOrigin(tab.url)) return
      const shot = await withTabLock(tabId, async () => {
        await ensureAttached(tabId, tab.url)
        return screenshot(tabId, false)
      })
      send({
        type: 'event',
        event: 'preview',
        data: { tabId, data: shot.data, mimeType: shot.mimeType }
      })
    } catch {
      /* 预览是附加能力，失败不影响 Agent 操作 */
    }
  }, 600)
  previewTimers.set(tabId, timer)
}

async function refreshTabs(reason) {
  try {
    const tabs = await snapshotTabs()
    send({ type: 'event', event: 'tabs', data: { tabs, reason: reason || '' } })
  } catch {
    /* 扩展刚启动时读取标签偶尔失败，等下一次事件 */
  }
}

function scheduleTabs(reason) {
  if (tabsTimer) clearTimeout(tabsTimer)
  tabsTimer = setTimeout(() => {
    tabsTimer = null
    refreshTabs(reason)
  }, 200)
}

async function statusWithCounts() {
  const base = { ...status, panelUrl: cfg.panelUrl, tokenSet: !!cfg.token, version: chrome.runtime.getManifest().version }
  try {
    const counts = await visibleCount()
    return { ...base, tabCount: counts.tabs, visibleCount: counts.visible }
  } catch {
    return { ...base, tabCount: 0, visibleCount: 0 }
  }
}

async function handleRuntimeMessage(msg) {
  switch (msg && msg.type) {
    case 'getStatus':
      return statusWithCounts()
    case 'getConfig':
      return { panelUrl: cfg.panelUrl, token: cfg.token, name: cfg.name }
    case 'saveConfig': {
      const panelUrl = normalizePanelBase(msg.panelUrl)
      const token = String(msg.token || '').trim()
      if (!token) throw new Error('请填写配对令牌')
      await saveCfg({ panelUrl, token, name: String(msg.name || '').trim() })
      setStatus({ state: 'connecting', error: '', profileId: 0 })
      connect(true)
      return statusWithCounts()
    }
    case 'reconnect':
      setStatus({ state: 'connecting', error: '' })
      connect(true)
      return statusWithCounts()
    case 'openPanel':
      if (!cfg.panelUrl) throw new Error('尚未配置面板地址')
      await chrome.tabs.create({ url: panelPageURL(cfg.panelUrl) })
      return { ok: true }
    case 'openOptions':
      chrome.runtime.openOptionsPage()
      return { ok: true }
    default:
      throw new Error('未知消息')
  }
}

chrome.runtime.onMessage.addListener((msg, _sender, sendResponse) => {
  handleRuntimeMessage(msg)
    .then((res) => sendResponse(res))
    .catch((err) => sendResponse({ error: errText(err) }))
  return true
})

chrome.storage.onChanged.addListener((changes, areaName) => {
  if (areaName !== 'local' || !changes[CFG_KEY]) return
  const next = changes[CFG_KEY].newValue || {}
  const changed = next.token !== cfg.token || next.panelUrl !== cfg.panelUrl
  cfg = { panelUrl: '', token: '', name: '', ...next }
  if (changed) {
    setStatus({ state: 'connecting', error: '' })
    connect(true)
  }
})

chrome.tabs.onCreated.addListener((tab) => {
  handleTabCreated(tab)
    .catch(() => {})
    .finally(() => scheduleTabs('created'))
})
chrome.tabs.onUpdated.addListener(() => scheduleTabs('updated'))
chrome.tabs.onRemoved.addListener((tabId) => {
  delMeta(tabId).catch(() => {})
  detachTab(tabId)
  scheduleTabs('removed')
})
chrome.tabs.onActivated.addListener(() => scheduleTabs('activated'))
chrome.tabs.onMoved.addListener(() => scheduleTabs('moved'))
chrome.tabs.onAttached.addListener(() => scheduleTabs('attached'))
chrome.tabs.onDetached.addListener(() => scheduleTabs('detached'))
chrome.windows.onFocusChanged.addListener(() => scheduleTabs('focused'))

chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name !== ALARM) return
  cleanupIdle()
  if (!ws && status.state !== 'auth-error') connect()
})

chrome.runtime.onInstalled.addListener((detail) => {
  ensureAlarm()
  if (detail.reason === 'install') {
    Promise.resolve(chrome.runtime.openOptionsPage()).catch(() => {})
  }
})

async function boot() {
  ensureAlarm()
  await loadCfg()
  updateBadge()
  connect()
}

boot().catch(() => { /* storage 读取失败时保持未配对态 */ })
