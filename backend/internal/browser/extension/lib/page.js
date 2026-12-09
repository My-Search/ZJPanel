import { sleep } from './util.js'

function chromeCall(fn, ...args) {
  return new Promise((resolve, reject) => {
    fn(...args, (result) => {
      const err = chrome.runtime.lastError
      if (err) reject(new Error(err.message))
      else resolve(result)
    })
  })
}

const attached = new Set()
const lastUsed = new Map()
const chains = new Map()
const diagnostics = new Map()

function ensureDiagnostics(tabId) {
  let d = diagnostics.get(tabId)
  if (!d) {
    d = { console: [], exceptions: [], network: [], requests: new Map(), startedAt: Date.now() }
    diagnostics.set(tabId, d)
  }
  return d
}

function pushCapped(list, item, max = 300) {
  list.push(item)
  if (list.length > max) list.splice(0, list.length - max)
}

function formatArg(arg) {
  if (!arg) return ''
  if (Object.prototype.hasOwnProperty.call(arg, 'value')) {
    const v = arg.value
    if (typeof v === 'string') return v
    try { return JSON.stringify(v) } catch { return String(v) }
  }
  if (arg.unserializableValue) return arg.unserializableValue
  return arg.description || arg.type || ''
}

function firstFrame(params) {
  const frame = params && params.stackTrace && params.stackTrace.callFrames && params.stackTrace.callFrames[0]
  return frame ? { url: frame.url || '', line: (frame.lineNumber || 0) + 1 } : { url: '', line: 0 }
}

function diagSummary(tabId) {
  const d = diagnostics.get(tabId)
  if (!d) return { console: 0, errors: 0, network: 0, failures: 0 }
  let errors = 0
  for (const item of d.console) if (item.level === 'error' || item.level === 'assert') errors++
  errors += d.exceptions.length
  let failures = 0
  for (const item of d.network) if (item.ok === false) failures++
  return { console: d.console.length, errors, network: d.network.length, failures }
}

// 调试日志：只在扩展附加 chrome.debugger 后采集。
// Runtime.enable 会补发 attach 之后的 console/exception；Network.enable 采集响应与失败。
chrome.debugger.onEvent.addListener((source, method, params) => {
  const tabId = source && source.tabId
  if (!tabId) return
  if (!attached.has(tabId)) return
  const d = ensureDiagnostics(tabId)
  if (method === 'Runtime.consoleAPICalled') {
    const frame = firstFrame(params)
    const text = (params.args || []).map(formatArg).join(' ').slice(0, 600)
    pushCapped(d.console, {
      at: Date.now(), level: params.type || 'log', text,
      url: frame.url, line: frame.line
    })
    return
  }
  if (method === 'Runtime.exceptionThrown') {
    const det = params.exceptionDetails || {}
    const text = String((det.exception && (det.exception.description || det.exception.value)) || det.text || '')
    pushCapped(d.exceptions, {
      at: Date.now(), text: text.slice(0, 1200),
      url: det.url || '', line: (det.lineNumber || 0) + 1
    })
    return
  }
  if (method === 'Log.entryAdded') {
    const entry = params.entry || {}
    if (entry.level === 'verbose') return
    pushCapped(d.console, {
      at: Date.now(), level: entry.level || 'info',
      text: String(entry.text || '').slice(0, 600),
      url: entry.url || '', line: entry.lineNumber || 0
    })
    return
  }
  if (method === 'Network.requestWillBeSent') {
    const req = params.request || {}
    if (req.url && !req.url.startsWith('data:')) {
      d.requests.set(params.requestId, { url: req.url, method: req.method || 'GET', type: params.type || '' })
      if (d.requests.size > 500) {
        const first = d.requests.keys().next().value
        if (first) d.requests.delete(first)
      }
    }
    return
  }
  if (method === 'Network.responseReceived') {
    const res = params.response || {}
    const req = d.requests.get(params.requestId) || {}
    const status = res.status || 0
    pushCapped(d.network, {
      at: Date.now(), kind: 'response', ok: status > 0 && status < 400,
      status, statusText: res.statusText || '',
      method: req.method || '', url: res.url || req.url || '',
      mimeType: res.mimeType || '', type: params.type || req.type || '',
      fromCache: !!res.fromDiskCache
    })
    d.requests.delete(params.requestId)
    return
  }
  if (method === 'Network.loadingFailed') {
    const req = d.requests.get(params.requestId) || {}
    pushCapped(d.network, {
      at: Date.now(), kind: 'failed', ok: false,
      status: 0, statusText: params.errorText || '加载失败',
      method: req.method || '', url: req.url || '',
      mimeType: '', type: params.type || req.type || '',
      canceled: !!params.canceled
    })
    d.requests.delete(params.requestId)
  }
})

export function logs(tabId, limit) {
  const d = diagnostics.get(tabId)
  const max = Math.max(1, Math.min(300, Number(limit) || 100))
  if (!d) return { console: [], exceptions: [], network: [], summary: diagSummary(tabId) }
  return {
    console: d.console.slice(-max),
    exceptions: d.exceptions.slice(-max),
    network: d.network.slice(-max),
    summary: diagSummary(tabId)
  }
}

export function clearLogs(tabId) {
  const d = diagnostics.get(tabId)
  if (d) {
    d.console = []
    d.exceptions = []
    d.network = []
    d.requests.clear()
    d.startedAt = Date.now()
  }
  return { ok: true }
}

const dbgAttach = (target, version) => chromeCall(chrome.debugger.attach.bind(chrome.debugger), target, version)
const dbgDetach = (target) => chromeCall(chrome.debugger.detach.bind(chrome.debugger), target)
const dbgCommand = (target, method, params) =>
  chromeCall(chrome.debugger.sendCommand.bind(chrome.debugger), target, method, params || {})

chrome.debugger.onDetach.addListener((source) => {
  if (source && source.tabId) attached.delete(source.tabId)
})



export function detachTab(tabId) {
  if (!tabId) return
  attached.delete(tabId)
  lastUsed.delete(tabId)
  diagnostics.delete(tabId)
  dbgDetach({ tabId }).catch(() => {})
}

export function cleanupIdle(maxIdleMs = 5 * 60 * 1000) {
  const now = Date.now()
  for (const [tabId, at] of lastUsed.entries()) {
    if (now - at > maxIdleMs) detachTab(tabId)
  }
}

export function withTabLock(tabId, fn) {
  const prev = chains.get(tabId) || Promise.resolve()
  const run = prev.catch(() => {}).then(fn)
  const tail = run.catch(() => {})
  chains.set(tabId, tail)
  tail.finally(() => {
    if (chains.get(tabId) === tail) chains.delete(tabId)
  })
  return run
}

function touch(tabId) {
  lastUsed.set(tabId, Date.now())
}

export async function ensureAttached(tabId, tabURL) {
  if (attached.has(tabId)) return
  const url = String(tabURL || '')
  if (!/^https?:/i.test(url) && url !== 'about:blank') {
    throw new Error('只能操作 http/https 页面；浏览器内部页、扩展页无法调试')
  }
  try {
    await dbgAttach({ tabId }, '1.3')
  } catch (err) {
    throw new Error(`无法附加调试器：${err.message || err}（若已打开 DevTools，请先关闭该标签页的开发者工具）`)
  }
  attached.add(tabId)
  try {
    await dbgCommand({ tabId }, 'Page.enable')
    await dbgCommand({ tabId }, 'Runtime.enable')
    await dbgCommand({ tabId }, 'Log.enable').catch(() => {})
    await dbgCommand({ tabId }, 'Network.enable').catch(() => {})
  } catch (err) {
    attached.delete(tabId)
    throw err
  }
}

async function sendCdp(tabId, method, params) {
  return dbgCommand({ tabId }, method, params)
}

async function evaluate(tabId, expression) {
  const res = await sendCdp(tabId, 'Runtime.evaluate', {
    expression,
    returnByValue: true,
    awaitPromise: true,
    userGesture: true
  })
  if (res && res.exceptionDetails) {
    const detail = res.exceptionDetails.exception?.description || res.exceptionDetails.text || '页面脚本执行失败'
    throw new Error(detail)
  }
  if (res && res.result) {
    if (Object.prototype.hasOwnProperty.call(res.result, 'value')) return res.result.value
    if (res.result.description) return res.result.description
  }
  return null
}

async function getTab(tabId) {
  return chromeCall(chrome.tabs.get.bind(chrome.tabs), tabId)
}

async function waitComplete(tabId, timeoutMs = 12000) {
  const deadline = Date.now() + timeoutMs
  await sleep(250)
  while (Date.now() < deadline) {
    const tab = await getTab(tabId).catch(() => null)
    if (!tab || tab.status === 'complete') return
    await sleep(200)
  }
}

const snapshotFn = function (options) {
  const maxChars = Math.max(500, Math.min(40000, Number(options && options.maxChars) || 8000))
  const maxElements = Math.max(1, Math.min(300, Number(options && options.maxElements) || 120))
  const selector =
    'a[href],button,input,textarea,select,summary,[role="button"],[role="link"],[role="checkbox"],' +
    '[role="radio"],[role="tab"],[role="menuitem"],[contenteditable="true"],[tabindex]:not([tabindex="-1"])'
  if (!window.__zjpRefSeq) window.__zjpRefSeq = 0

  const isVisible = (el) => {
    const style = getComputedStyle(el)
    if (style.display === 'none' || style.visibility === 'hidden' || style.opacity === '0') return false
    if (el.getAttribute('aria-hidden') === 'true') return false
    const rect = el.getBoundingClientRect()
    return rect.width > 0 && rect.height > 0
  }

  const elements = []
  const nodes = Array.from(document.querySelectorAll(selector)).filter(isVisible)
  for (const el of nodes) {
    if (elements.length >= maxElements) break
    let ref = el.getAttribute('data-zjp-ref')
    if (!ref) {
      ref = 'e' + ++window.__zjpRefSeq
      el.setAttribute('data-zjp-ref', ref)
    }
    const rect = el.getBoundingClientRect()
    const tag = el.tagName.toLowerCase()
    const rawText = el.innerText || el.value || el.getAttribute('aria-label') || el.title || ''
    const text = String(rawText).replace(/\s+/g, ' ').trim().slice(0, 140)
    const inputType = String(el.getAttribute('type') || '').toLowerCase()
    elements.push({
      ref,
      tag,
      role: el.getAttribute('role') || '',
      type: inputType,
      name: el.getAttribute('name') || '',
      text,
      placeholder: el.getAttribute('placeholder') || '',
      href: tag === 'a' ? String(el.getAttribute('href') || '').slice(0, 300) : '',
      value: inputType === 'password' ? '***' : (tag === 'input' || tag === 'textarea' || tag === 'select' ? String(el.value || '').slice(0, 200) : ''),
      checked: !!el.checked,
      disabled: !!el.disabled,
      x: Math.round(rect.left),
      y: Math.round(rect.top),
      w: Math.round(rect.width),
      h: Math.round(rect.height)
    })
  }

  let text = document.body ? document.body.innerText : ''
  text = String(text || '').replace(/\n{3,}/g, '\n\n').trim()
  if (text.length > maxChars) text = text.slice(0, maxChars) + '…'
  return {
    url: location.href,
    title: document.title,
    text,
    elements,
    elementCount: nodes.length,
    scroll: {
      x: window.scrollX,
      y: window.scrollY,
      height: document.documentElement.scrollHeight,
      viewportHeight: window.innerHeight
    }
  }
}

const resolveFn = function (target) {
  let el = null
  if (target && target.ref) {
    if (!/^e\d+$/.test(String(target.ref))) return { found: false, error: 'ref 格式无效' }
    el = document.querySelector('[data-zjp-ref="' + target.ref + '"]')
  } else if (target && target.selector) {
    try {
      el = document.querySelector(target.selector)
    } catch (err) {
      return { found: false, error: 'selector 无效: ' + err.message }
    }
  } else if (!target || (typeof target.x !== 'number' && typeof target.y !== 'number')) {
    const ae = document.activeElement
    if (ae && (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA' || ae.tagName === 'SELECT' || ae.isContentEditable)) el = ae
  }
  if (el) {
    el.scrollIntoView({ block: 'center', inline: 'center' })
    const rect = el.getBoundingClientRect()
    return {
      found: true,
      x: rect.left + rect.width / 2,
      y: rect.top + rect.height / 2,
      tag: el.tagName.toLowerCase(),
      text: String(el.innerText || el.value || '').replace(/\s+/g, ' ').trim().slice(0, 140)
    }
  }
  if (target && typeof target.x === 'number' && typeof target.y === 'number') {
    return { found: true, x: target.x, y: target.y, tag: 'point', text: '' }
  }
  return { found: false, error: '元素不存在（页面可能已变化，请重新 snapshot）' }
}

async function resolveRect(tabId, target) {
  const expr = '(' + resolveFn.toString() + ')(' + JSON.stringify(target || {}) + ')'
  const out = await evaluate(tabId, expr)
  if (!out || !out.found) throw new Error((out && out.error) || '元素不存在')
  return out
}

function modifierMask(list) {
  let mask = 0
  for (const item of list || []) {
    const s = String(item).toLowerCase()
    if (s === 'alt') mask |= 1
    else if (s === 'ctrl' || s === 'control') mask |= 2
    else if (s === 'meta' || s === 'cmd' || s === 'command') mask |= 4
    else if (s === 'shift') mask |= 8
  }
  return mask
}

const KEYS = {
  Enter: { key: 'Enter', code: 'Enter', vk: 13 },
  Tab: { key: 'Tab', code: 'Tab', vk: 9 },
  Escape: { key: 'Escape', code: 'Escape', vk: 27 },
  Esc: { key: 'Escape', code: 'Escape', vk: 27 },
  Backspace: { key: 'Backspace', code: 'Backspace', vk: 8 },
  Delete: { key: 'Delete', code: 'Delete', vk: 46 },
  ArrowUp: { key: 'ArrowUp', code: 'ArrowUp', vk: 38 },
  ArrowDown: { key: 'ArrowDown', code: 'ArrowDown', vk: 40 },
  ArrowLeft: { key: 'ArrowLeft', code: 'ArrowLeft', vk: 37 },
  ArrowRight: { key: 'ArrowRight', code: 'ArrowRight', vk: 39 },
  Home: { key: 'Home', code: 'Home', vk: 36 },
  End: { key: 'End', code: 'End', vk: 35 },
  PageUp: { key: 'PageUp', code: 'PageUp', vk: 33 },
  PageDown: { key: 'PageDown', code: 'PageDown', vk: 34 },
  Space: { key: ' ', code: 'Space', vk: 32, text: ' ' }
}

async function dispatchKey(tabId, rawKey, modifiers) {
  const mask = modifierMask(modifiers)
  const spec = KEYS[rawKey]
  if (!spec) {
    if (String(rawKey).length !== 1) throw new Error('不支持的按键: ' + rawKey)
    if (mask === 0) {
      await sendCdp(tabId, 'Input.insertText', { text: rawKey })
      return
    }
    await sendCdp(tabId, 'Input.dispatchKeyEvent', {
      type: 'keyDown', key: rawKey, text: rawKey, modifiers: mask
    })
    await sendCdp(tabId, 'Input.dispatchKeyEvent', { type: 'keyUp', key: rawKey, modifiers: mask })
    return
  }
  await sendCdp(tabId, 'Input.dispatchKeyEvent', {
    type: 'rawKeyDown', key: spec.key, code: spec.code,
    windowsVirtualKeyCode: spec.vk, nativeVirtualKeyCode: spec.vk, modifiers: mask
  })
  if (spec.text) {
    await sendCdp(tabId, 'Input.dispatchKeyEvent', {
      type: 'char', key: spec.key, code: spec.code, text: spec.text, modifiers: mask
    })
  }
  await sendCdp(tabId, 'Input.dispatchKeyEvent', {
    type: 'keyUp', key: spec.key, code: spec.code,
    windowsVirtualKeyCode: spec.vk, nativeVirtualKeyCode: spec.vk, modifiers: mask
  })
}

export async function navigate(tabId, url, waitMs = 15000) {
  touch(tabId)
  await sendCdp(tabId, 'Page.navigate', { url })
  await waitComplete(tabId, waitMs)
  const tab = await getTab(tabId)
  return { ok: true, url: tab.url || url, title: tab.title || '' }
}

export async function back(tabId, waitMs = 15000) {
  touch(tabId)
  const history = await sendCdp(tabId, 'Page.getNavigationHistory')
  const idx = history.currentIndex
  if (idx <= 0) return { ok: false, message: '没有可后退的历史' }
  await sendCdp(tabId, 'Page.navigateToHistoryEntry', { entryId: history.entries[idx - 1].id })
  await waitComplete(tabId, waitMs)
  return { ok: true, url: (await getTab(tabId)).url || '' }
}

export async function forward(tabId, waitMs = 15000) {
  touch(tabId)
  const history = await sendCdp(tabId, 'Page.getNavigationHistory')
  const idx = history.currentIndex
  if (idx < 0 || idx >= history.entries.length - 1) return { ok: false, message: '没有可前进的历史' }
  await sendCdp(tabId, 'Page.navigateToHistoryEntry', { entryId: history.entries[idx + 1].id })
  await waitComplete(tabId, waitMs)
  return { ok: true, url: (await getTab(tabId)).url || '' }
}

export async function reload(tabId, waitMs = 15000) {
  touch(tabId)
  await sendCdp(tabId, 'Page.reload', { ignoreCache: false })
  await waitComplete(tabId, waitMs)
  return { ok: true, url: (await getTab(tabId)).url || '' }
}

export async function snapshot(tabId, maxChars, maxElements) {
  touch(tabId)
  await waitComplete(tabId, 5000)
  const expr = '(' + snapshotFn.toString() + ')(' + JSON.stringify({ maxChars, maxElements }) + ')'
  const out = await evaluate(tabId, expr)
  if (out && typeof out === 'object') out.diagnostics = diagSummary(tabId)
  return out
}

export async function click(tabId, target) {
  touch(tabId)
  const rect = await resolveRect(tabId, target)
  await sendCdp(tabId, 'Input.dispatchMouseEvent', { type: 'mouseMoved', x: rect.x, y: rect.y })
  await sendCdp(tabId, 'Input.dispatchMouseEvent', {
    type: 'mousePressed', x: rect.x, y: rect.y, button: 'left', clickCount: 1
  })
  await sendCdp(tabId, 'Input.dispatchMouseEvent', {
    type: 'mouseReleased', x: rect.x, y: rect.y, button: 'left', clickCount: 1
  })
  await sleep(250)
  await waitComplete(tabId, 12000)
  return { ok: true, clicked: rect.text || rect.tag, x: Math.round(rect.x), y: Math.round(rect.y) }
}

export async function hover(tabId, target) {
  touch(tabId)
  const rect = await resolveRect(tabId, target)
  await sendCdp(tabId, 'Input.dispatchMouseEvent', { type: 'mouseMoved', x: rect.x, y: rect.y })
  return { ok: true, hovered: rect.text || rect.tag }
}

export async function type(tabId, target, text, clear, submit) {
  touch(tabId)
  const rect = await resolveRect(tabId, target)
  await sendCdp(tabId, 'Input.dispatchMouseEvent', { type: 'mouseMoved', x: rect.x, y: rect.y })
  await sendCdp(tabId, 'Input.dispatchMouseEvent', {
    type: 'mousePressed', x: rect.x, y: rect.y, button: 'left', clickCount: 1
  })
  await sendCdp(tabId, 'Input.dispatchMouseEvent', {
    type: 'mouseReleased', x: rect.x, y: rect.y, button: 'left', clickCount: 1
  })
  const selectAllMask = /Mac|iPhone|iPad/.test(navigator.platform) ? 4 : 2
  if (clear) {
    await sendCdp(tabId, 'Input.dispatchKeyEvent', {
      type: 'rawKeyDown', key: 'a', code: 'KeyA', windowsVirtualKeyCode: 65, modifiers: selectAllMask
    })
    await sendCdp(tabId, 'Input.dispatchKeyEvent', {
      type: 'keyUp', key: 'a', code: 'KeyA', windowsVirtualKeyCode: 65, modifiers: selectAllMask
    })
    await dispatchKey(tabId, 'Backspace', [])
  }
  if (text) await sendCdp(tabId, 'Input.insertText', { text })
  if (submit) await dispatchKey(tabId, 'Enter', [])
  await sleep(200)
  return { ok: true, chars: String(text || '').length, submitted: !!submit }
}

export async function press(tabId, key, modifiers) {
  touch(tabId)
  await dispatchKey(tabId, key, modifiers || [])
  await sleep(150)
  return { ok: true, key }
}

export async function scroll(tabId, target, deltaY) {
  touch(tabId)
  if (target && (target.ref || target.selector)) {
    const rect = await resolveRect(tabId, target)
    return { ok: true, scrolledTo: rect.text || rect.tag }
  }
  const tab = await getTab(tabId)
  const width = tab.width || 1280
  const height = tab.height || 800
  await sendCdp(tabId, 'Input.dispatchMouseEvent', {
    type: 'mouseWheel', x: Math.round(width / 2), y: Math.round(height / 2),
    deltaX: 0, deltaY: Number(deltaY) || 600
  })
  await sleep(200)
  return { ok: true, deltaY: Number(deltaY) || 600 }
}

export async function select(tabId, target, value) {
  touch(tabId)
  const payload = JSON.stringify({ target: target || {}, value })
  const expr =
    '(() => {' +
    'const p=' + payload + ';' +
    'let el=null;' +
    'if(p.target.ref){el=document.querySelector(\'[data-zjp-ref="\'+p.target.ref+\'"]\')}' +
    'else if(p.target.selector){try{el=document.querySelector(p.target.selector)}catch(e){return {ok:false,error:e.message}}}' +
    'if(!el) return {ok:false,error:"元素不存在"};' +
    'if(el.tagName.toLowerCase()!=="select") return {ok:false,error:"目标不是 select"};' +
    'el.value=p.value;' +
    'el.dispatchEvent(new Event("input",{bubbles:true}));' +
    'el.dispatchEvent(new Event("change",{bubbles:true}));' +
    'return {ok:true,value:el.value};' +
    '})()'
  const out = await evaluate(tabId, expr)
  if (!out || !out.ok) throw new Error((out && out.error) || '选择失败')
  return out
}

export async function wait(tabId, selector, ms) {
  touch(tabId)
  const start = Date.now()
  if (selector) {
    const deadline = start + Math.max(500, Number(ms) || 1000)
    while (Date.now() < deadline) {
      const found = await evaluate(tabId, '(() => { try { return !!document.querySelector(' + JSON.stringify(selector) + ') } catch { return false } })()')
      if (found) return { ok: true, found: true, waitedMs: Date.now() - start }
      await sleep(150)
    }
    return { ok: true, found: false, waitedMs: Date.now() - start }
  }
  await sleep(Math.max(0, Math.min(30000, Number(ms) || 1000)))
  return { ok: true, waitedMs: Date.now() - start }
}

export async function evalScript(tabId, expression) {
  touch(tabId)
  const value = await evaluate(tabId, String(expression || ''))
  return { ok: true, result: value === undefined ? null : value }
}

export async function screenshot(tabId, fullPage) {
  touch(tabId)
  const params = { format: 'jpeg', quality: 65, fromSurface: true, captureBeyondViewport: !!fullPage }
  if (fullPage) {
    const metrics = await sendCdp(tabId, 'Page.getLayoutMetrics')
    const size = metrics.cssContentSize || metrics.contentSize || { width: 1280, height: 800 }
    const width = Math.max(1, Math.min(6000, size.width))
    const height = Math.max(1, Math.min(8000, size.height))
    const scale = Math.min(1, 1600 / width)
    params.clip = { x: 0, y: 0, width, height, scale }
  }
  const res = await sendCdp(tabId, 'Page.captureScreenshot', params)
  return {
    data: res.data,
    mimeType: 'image/jpeg',
    fullPage: !!fullPage
  }
}
