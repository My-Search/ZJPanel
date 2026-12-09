// 标签页元数据：owner=agent|human，agentVisible 决定 MCP 是否可见/可操作。
// 存 chrome.storage.session：Service Worker 被回收后仍在，浏览器重启后清空
// （重启后所有已恢复标签默认回到人工、对 Agent 不可见，这是更安全的默认值）。
const KEY = 'zjTabMeta'
let cache = null
let loading = null
let agentActionUntil = 0

function area() {
  return chrome.storage.session || chrome.storage.local
}

async function load() {
  if (cache) return cache
  if (!loading) {
    loading = area()
      .get(KEY)
      .then((obj) => {
        cache = (obj && obj[KEY]) || {}
        return cache
      })
      .finally(() => {
        loading = null
      })
  }
  return loading
}

async function save() {
  try {
    await area().set({ [KEY]: cache || {} })
  } catch {
    /* 存储满/权限异常时至少保留内存态 */
  }
}

export async function getMeta(tabId) {
  const m = await load()
  return m[String(tabId)] || { owner: 'human', agentVisible: false }
}

// peekMeta 区分“没有元数据”和默认值：onCreated 用它避免覆盖 openTab 已写入的归属。
export async function peekMeta(tabId) {
  const m = await load()
  return m[String(tabId)] || null
}

export async function ensureMeta(tabId) {
  const m = await load()
  const k = String(tabId)
  if (!m[k]) {
    m[k] = { owner: 'human', agentVisible: false, createdAt: Date.now() }
    await save()
  }
  return m[k]
}

// Agent 页面操作后的短窗口：用于识别 Agent 点击链接触发的新标签。
export function markAgentAction() {
  agentActionUntil = Date.now() + 2000
}

export function inAgentActionWindow() {
  return Date.now() < agentActionUntil
}

export async function setMeta(tabId, patch) {
  const m = await load()
  const k = String(tabId)
  m[k] = { ...(m[k] || {}), ...patch, updatedAt: Date.now() }
  await save()
  return m[k]
}

export async function delMeta(tabId) {
  const m = await load()
  delete m[String(tabId)]
  await save()
}

