// 外部页面只有一个由父面板交付的 MessagePort，不读取 cookie、localStorage 或父窗口 DOM。
(() => {
  let port, seq = 0, init
  const ready = new Promise(resolve => { init = resolve })
  const pending = new Map()
  const events = new EventTarget()
  const style = document.createElement('style')
  style.textContent = `:root{color-scheme:light;--zjp-primary:#1677ff;--zjp-border:#d9d9d9;--zjp-bg:#fff;--zjp-fg:#172033}
  :root[data-theme=dark]{color-scheme:dark;--zjp-primary:#4096ff;--zjp-border:#434343;--zjp-bg:#141414;--zjp-fg:#eee}
  body{background:var(--zjp-bg);color:var(--zjp-fg);font:14px/1.6 system-ui;margin:18px}
  button,input,select,textarea,.zjp-card{font:inherit;color:inherit;background:var(--zjp-bg);border:1px solid var(--zjp-border);border-radius:6px;padding:5px 12px}
  button{cursor:pointer}button:hover{color:var(--zjp-primary);border-color:currentColor}button.primary{background:var(--zjp-primary);color:white}
  .zjp-card{padding:16px}table{width:100%;border-collapse:collapse}th,td{padding:8px;text-align:left;border-bottom:1px solid var(--zjp-border)}`
  document.head.append(style)
  function theme(value) {
    document.documentElement.dataset.theme = value
    events.dispatchEvent(new CustomEvent('theme.changed', {detail:value}))
  }
  const connect = e => {
    if (e.source !== parent || e.data?.type !== 'zjp.connect' || !e.ports[0]) return
    window.removeEventListener('message', connect)
    port = e.ports[0]
    port.onmessage = ({data}) => {
      if (data.type === 'theme') return theme(data.value)
      const request = pending.get(data.id)
      if (!request) return
      clearTimeout(request.timer)
      pending.delete(data.id)
      if (data.error) request.reject(new Error(data.error)); else request.resolve(data.value)
    }
    document.documentElement.lang = e.data.locale
    theme(e.data.theme)
    init(Object.freeze({locale:e.data.locale, path:e.data.path}))
  }
  window.addEventListener('message', connect)
  async function call(action, args) {
    await ready
    const id = ++seq
    return new Promise((resolve, reject) => {
      port.postMessage({id,action,args})
      const timer = setTimeout(() => { pending.delete(id); reject(new Error('SDK timeout')) }, 60000)
      pending.set(id, {resolve, reject, timer})
    })
  }
  window.ZJP = Object.freeze({
    ready,
    request: (path, method='GET', body) => call('request', {path,method,body}),
    message: text => call('message', String(text)),
    confirm: text => call('confirm', String(text)),
    navigate: path => call('navigate', path),
    selectHost: () => call('host'),
    selectFile: () => new Promise(resolve => {
      const input = document.createElement('input')
      input.type = 'file'; input.onchange = () => resolve(input.files[0]); input.oncancel = () => resolve(null); input.click()
    }),
    on(name, fn) {
      const cb = e => fn(e.detail)
      events.addEventListener(name, cb)
      return () => events.removeEventListener(name, cb)
    },
    t(catalog, key) { return catalog[document.documentElement.lang]?.[key] ?? catalog['en-US']?.[key] ?? key },
    date: value => new Intl.DateTimeFormat(document.documentElement.lang, {dateStyle:'medium', timeStyle:'short'}).format(new Date(value))
  })
})()
