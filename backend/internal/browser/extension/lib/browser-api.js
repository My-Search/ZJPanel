import { ensureMeta, getMeta, peekMeta, setMeta, delMeta, inAgentActionWindow } from './meta.js'

function chromeCall(fn, ...args) {
  return new Promise((resolve, reject) => {
    fn(...args, (result) => {
      const err = chrome.runtime.lastError
      if (err) reject(new Error(err.message))
      else resolve(result)
    })
  })
}

const tabsQuery = (info = {}) => chromeCall(chrome.tabs.query.bind(chrome.tabs), info)
const tabsGet = (tabId) => chromeCall(chrome.tabs.get.bind(chrome.tabs), tabId)
const tabsCreate = (props) => chromeCall(chrome.tabs.create.bind(chrome.tabs), props)
const tabsRemove = (ids) => chromeCall(chrome.tabs.remove.bind(chrome.tabs), ids)
const tabsUpdate = (tabId, props) => chromeCall(chrome.tabs.update.bind(chrome.tabs), tabId, props)
const tabsReload = (tabId) => chromeCall(chrome.tabs.reload.bind(chrome.tabs), tabId, {})
const windowsUpdate = (windowId, props) => chromeCall(chrome.windows.update.bind(chrome.windows), windowId, props)

let nextOpen = null

export async function getTab(tabId) {
  return tabsGet(tabId)
}



export async function handleTabCreated(tab) {
  if (!tab || !tab.id) return null
  let meta
  const createdURL = tab.url || tab.pendingUrl || ''
  if (nextOpen && Date.now() < nextOpen.until && (!nextOpen.url || createdURL === nextOpen.url)) {
    meta = { owner: nextOpen.owner, agentVisible: nextOpen.agentVisible, createdAt: Date.now() }
    nextOpen = null
  } else {
    // onCreated 可能在 tabs.create 回调之后才到；此时 openTab 已写好归属，不能再用默认值覆盖。
    const existing = await peekMeta(tab.id)
    if (existing) return existing
    // 人工新增/打开/恢复的标签一律默认不对 Agent 可见。
    // 仅当新标签由“已对 Agent 可见”的页面打开（target=_blank/window.open）时，
    // 视作 Agent 操作产生的新标签。opener 不可见时绝不继承可见性。
    meta = { owner: 'human', agentVisible: false, createdAt: Date.now() }
    if (tab.openerTabId && inAgentActionWindow()) {
      const opener = await getMeta(tab.openerTabId).catch(() => null)
      if (opener && opener.agentVisible) {
        meta = { owner: 'agent', agentVisible: true, createdAt: Date.now() }
      }
    }
  }
  return setMeta(tab.id, meta)
}

export async function openTab(url, { active = true, owner = 'human', agentVisible = false } = {}) {
  nextOpen = { owner, agentVisible, url, until: Date.now() + 5000 }
  const tab = await tabsCreate({ url, active })
  await setMeta(tab.id, { owner, agentVisible, createdAt: Date.now() })
  return rawTab(tab, await getMeta(tab.id))
}

export async function closeTab(tabId) {
  await tabsRemove(tabId)
  await delMeta(tabId)
}

export async function activateTab(tabId) {
  const tab = await tabsGet(tabId)
  await tabsUpdate(tabId, { active: true })
  if (tab.windowId) await windowsUpdate(tab.windowId, { focused: true }).catch(() => {})
  return tab
}

export async function reloadTab(tabId) {
  return tabsReload(tabId)
}

export async function setTabVisible(tabId, visible) {
  await setMeta(tabId, { agentVisible: !!visible })
  return getRawTab(tabId)
}

export async function getRawTab(tabId) {
  const tab = await tabsGet(tabId)
  const meta = await ensureMeta(tabId)
  return rawTab(tab, meta)
}

export async function snapshotTabs() {
  const tabs = await tabsQuery({})
  const out = []
  for (const tab of tabs) {
    const meta = await ensureMeta(tab.id)
    out.push(rawTab(tab, meta))
  }
  return out
}

export async function visibleCount() {
  const tabs = await tabsQuery({})
  let n = 0
  for (const tab of tabs) {
    const meta = await ensureMeta(tab.id)
    if (meta.agentVisible) n++
  }
  return { tabs: tabs.length, visible: n }
}

function rawTab(tab, meta) {
  return {
    tabId: tab.id,
    windowId: tab.windowId,
    index: tab.index,
    title: tab.title || '',
    url: tab.url || '',
    favIconUrl: tab.favIconUrl || '',
    active: !!tab.active,
    status: tab.status || '',
    owner: meta.owner === 'agent' ? 'agent' : 'human',
    agentVisible: !!meta.agentVisible
  }
}
