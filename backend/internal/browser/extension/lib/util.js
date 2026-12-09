export const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))



export function errText(err) {
  if (!err) return '未知错误'
  if (typeof err === 'string') return err
  return String(err.message || err)
}

// 面板地址：保留用户填写的前缀（安全入口可能是 /zjpanel），API/WS 仍走站点根。
export function normalizePanelBase(input) {
  const raw = String(input || '').trim()
  if (!raw) throw new Error('请填写面板地址')
  let u
  try {
    u = new URL(raw)
  } catch {
    throw new Error('面板地址格式无效，例如 https://panel.example.com')
  }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') {
    throw new Error('面板地址只支持 http/https')
  }
  return (u.origin + u.pathname).replace(/\/+$/, '')
}

export function panelOrigin(base) {
  return new URL(normalizePanelBase(base)).origin
}

export function panelPageURL(base, page = '/browser') {
  const root = normalizePanelBase(base)
  return root + (page.startsWith('/') ? page : '/' + page)
}

export function wsEndpoint(base) {
  const u = new URL(panelOrigin(base))
  u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:'
  u.pathname = '/api/browser/ext/ws'
  u.search = ''
  u.hash = ''
  return u.toString()
}

export function isHTTPURL(raw) {
  try {
    const u = new URL(String(raw || ''))
    return (u.protocol === 'http:' || u.protocol === 'https:') && !!u.host
  } catch {
    return false
  }
}

export function browserLabel(ua = navigator.userAgent) {
  let name = 'Chrome/Edge'
  if (ua.includes('Edg/')) name = 'Microsoft Edge'
  else if (ua.includes('Chrome/')) name = 'Google Chrome'
  else if (ua.includes('Firefox/')) name = 'Firefox'
  let os = ''
  if (ua.includes('Windows')) os = 'Windows'
  else if (ua.includes('Macintosh') || ua.includes('Mac OS X')) os = 'macOS'
  else if (ua.includes('Linux')) os = 'Linux'
  return os ? `${name} · ${os}` : name
}
