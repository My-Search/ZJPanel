const $ = (id) => document.getElementById(id)

function send(msg) {
  return chrome.runtime.sendMessage(msg).then((res) => {
    if (res && res.error) throw new Error(res.error)
    return res || {}
  })
}

function label(state) {
  return {
    connected: '已连接',
    connecting: '正在连接…',
    disconnected: '未连接',
    unpaired: '未配对',
    'auth-error': '配对失效',
    error: '连接异常'
  }[state] || state
}

function renderStatus(st) {
  const el = $('status')
  el.className = 'status ' + (st.state || 'unknown')
  el.textContent = st.error ? `${label(st.state)} · ${st.error}` : label(st.state)
}

async function load() {
  const cfg = await send({ type: 'getConfig' })
  $('panelUrl').value = cfg.panelUrl || ''
  $('token').value = cfg.token || ''
  $('name').value = cfg.name || ''
  const st = await send({ type: 'getStatus' })
  renderStatus(st)
}

$('save').addEventListener('click', async () => {
  try {
    const st = await send({
      type: 'saveConfig',
      panelUrl: $('panelUrl').value,
      token: $('token').value,
      name: $('name').value
    })
    renderStatus(st)
    setTimeout(async () => renderStatus(await send({ type: 'getStatus' })), 1200)
  } catch (err) {
    $('status').className = 'status error'
    $('status').textContent = String(err.message || err)
  }
})

$('reconnect').addEventListener('click', async () => {
  try {
    renderStatus(await send({ type: 'reconnect' }))
  } catch (err) {
    $('status').className = 'status error'
    $('status').textContent = String(err.message || err)
  }
})

$('openPanel').addEventListener('click', async () => {
  try {
    await send({ type: 'openPanel' })
  } catch (err) {
    $('status').className = 'status error'
    $('status').textContent = String(err.message || err)
  }
})

load().catch((err) => {
  $('status').className = 'status error'
  $('status').textContent = String(err.message || err)
})
