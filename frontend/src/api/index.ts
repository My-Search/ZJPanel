import axios from 'axios'
import { message } from 'ant-design-vue'
import { currentLocale, t } from '../i18n'

export { fmtBytes, fmtTime, fmtVer } from '../utils/format'

// 安全入口前缀（后端注入）；未启用为空串。401 跳登录页时需带上该前缀，否则会落到根路径被 404。
const ENTRY_BASE: string = (window as any).__ZJPANEL_BASE__ || ''

export const http = axios.create({ baseURL: '', timeout: 30000, withCredentials: true })

// 前端协商结果显式带给后端：前端按 navigator.languages 归一（zh-TW→zh-CN 等），
// 与后端解析保持完全一致，不依赖各浏览器 header 细节。
http.interceptors.request.use((config) => {
  config.headers.set('X-ZJPanel-Locale', currentLocale())
  return config
})

// 同文案短时去重：断网/面板重启时页面多路并发请求会同时失败，同一句提示只留一条，
// 避免一次闪断叠出好几条一模一样的 toast。
const TOAST_DEDUPE_MS = 2000
let lastToastText = ''
let lastToastAt = 0

http.interceptors.response.use(
  (resp) => resp,
  (err) => {
    const status = err.response?.status
    const serverMsg = err.response?.data?.error
    const msg = serverMsg || (err.code === 'ECONNABORTED'
      ? t('errors.timeout')
      : err.response ? t('errors.server') : t('errors.network'))
    const silent = (err.config as any)?.silent === true
    if (status === 401 && !location.pathname.startsWith(ENTRY_BASE + '/login')) {
      location.href = ENTRY_BASE + '/login'
    } else if (msg && !silent) {
      const text = String(msg).slice(0, 200)
      const now = Date.now()
      if (text !== lastToastText || now - lastToastAt > TOAST_DEDUPE_MS) {
        lastToastText = text
        lastToastAt = now
        message.error(text)
      }
    }
    return Promise.reject(err)
  },
)

// 请求附加配置：timeout 覆写（备份恢复等大文件上传传 0 = 不限时）、silent 静默错误提示。
export type ReqCfg = { timeout?: number; silent?: boolean }

export const get = <T = any>(url: string, params?: any, cfg?: ReqCfg) => http.get<T>(url, { params, ...cfg }).then(r => r.data)
// 后台自动请求用（轮询 / 定时刷新 / WS 重连回补 / 可见性恢复后的补拉 / 首屏并发铺数据）：
// 失败不弹全局 toast，由调用方就地展示或静默等下一轮自愈。
// 反之，用户点击/提交触发的请求用 get/post/put/del，失败时保留全局提示。
export const getQuiet = <T = any>(url: string, params?: any) =>
  http.get<T>(url, { params, silent: true } as any).then(r => r.data)
export const post = <T = any>(url: string, data?: any, cfg?: ReqCfg) => http.post<T>(url, data, cfg as any).then(r => r.data)
export const put = <T = any>(url: string, data?: any, cfg?: ReqCfg) => http.put<T>(url, data, cfg as any).then(r => r.data)
export const del = <T = any>(url: string, cfg?: ReqCfg) => http.delete<T>(url, cfg as any).then(r => r.data)
export const upload = (url: string, file: File, field = 'file', cfg?: ReqCfg) => {
  const fd = new FormData()
  fd.append(field, file)
  return http.post(url, fd, { headers: { 'Content-Type': 'multipart/form-data' }, ...cfg } as any).then(r => r.data)
}

// WebSocket 主题订阅（统一 /api/ws?topic=xxx，带自动重连）。
// 重连用指数退避（1s→2s→4s…上限 30s + 随机抖动，连上即重置）：
// 固定 3s 重试在后端宕机/网络中断时会形成重连风暴，白耗前后端 CPU。
export function wsTopic(
  topic: string,
  onData: (msg: any) => void,
  isBinary = false,
  hooks: { onOpen?: (reconnected: boolean) => void; onClose?: () => void } = {},
): () => void {
  let ws: WebSocket | null = null
  let closed = false
  let timer: any = null
  let attempt = 0
  let everOpened = false
  const connect = () => {
    if (closed) return
    const proto = location.protocol === 'https:' ? 'wss' : 'ws'
    const sock = new WebSocket(`${proto}://${location.host}/api/ws?topic=${encodeURIComponent(topic)}&locale=${encodeURIComponent(currentLocale())}`)
    ws = sock
    sock.onopen = () => {
      if (sock !== ws) return
      attempt = 0
      hooks.onOpen?.(everOpened)
      everOpened = true
    }
    sock.onmessage = (ev) => {
      if (isBinary) onData(ev.data)
      else {
        try { onData(JSON.parse(ev.data)) } catch { /* ignore */ }
      }
    }
    sock.onclose = () => {
      if (sock !== ws) return // 被强制重建的旧连接：关闭事件不再触发退避重连
      ws = null
      if (closed) return
      hooks.onClose?.()
      attempt++
      const delay = Math.min(30000, 1000 * 2 ** Math.min(attempt, 5)) + Math.random() * 500
      clearTimeout(timer)
      timer = setTimeout(connect, delay)
    }
    sock.onerror = () => sock.close()
  }
  connect()
  // 后台往返自愈：标签页隐藏期间连接可能被系统/中间层静默掐断（僵尸连接 onclose 不触发），
  // 退避重连定时器在隐藏页还会被节流到分钟级——回前台且离开超过 5s 直接重建连接，
  // 不等 onclose、不赌 readyState（僵尸连接状态仍是 OPEN）。
  let hiddenAt = 0
  const onVisibility = () => {
    if (closed) return
    if (document.visibilityState === 'hidden') { hiddenAt = Date.now(); return }
    const away = hiddenAt ? Date.now() - hiddenAt : 0
    hiddenAt = 0
    if (away < 5000) return
    clearTimeout(timer)
    attempt = 0
    const old = ws
    ws = null
    if (old) { try { old.close() } catch { /* ignore */ } }
    connect()
  }
  document.addEventListener('visibilitychange', onVisibility)
  return () => {
    closed = true
    document.removeEventListener('visibilitychange', onVisibility)
    clearTimeout(timer)
    ws?.close()
  }
}

// SSE 事件流订阅（同源 EventSource 自动携带登录 Cookie）。
// 看门狗：超过 STALL_MS 没有任何 message 就主动重建连接。后端 summary 每 10s 一帧、
// 心跳 15s 一帧（注释帧不触发 message），35s 静默即视为流僵死——自愈代理超时断流、
// 连接被中间层静默丢弃、原生重连失效等一切「流死了但没人重建」的场景。
export function sseTopic(url: string, onData: (msg: any) => void): () => void {
  let es: EventSource | null = null
  let closed = false
  let watchdog: any = null
  const STALL_MS = 35000
  const arm = () => {
    clearTimeout(watchdog)
    watchdog = setTimeout(() => {
      if (closed) return
      es?.close()
      connect() // 僵死自愈：重建连接
    }, STALL_MS)
  }
  const connect = () => {
    if (closed) return
    es = new EventSource(url)
    es.onmessage = (ev) => {
      arm()
      try { onData(JSON.parse(ev.data)) } catch { /* ignore */ }
    }
    es.onerror = () => { if (closed) es?.close() } // 未手动关闭时交给原生自动重连，看门狗兜底
    arm()
  }
  connect()
  return () => { closed = true; clearTimeout(watchdog); es?.close() }
}

