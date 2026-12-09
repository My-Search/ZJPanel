const statusEl = document.getElementById('status')
const metaEl = document.getElementById('meta')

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

async function render() {
  try {
    const st = await send({ type: 'getStatus' })
    statusEl.className = 'status ' + (st.state || 'unknown')
    statusEl.textContent = st.error ? `${label(st.state)} · ${st.error}` : label(st.state)
    if (st.panelUrl) {
      const online = st.state === 'connected' ? '扩展在线' : '扩展离线'
      metaEl.innerHTML = ''
      const line1 = document.createElement('div')
      line1.className = 'mono'
      line1.textContent = st.panelUrl
      const line2 = document.createElement('div')
      line2.textContent = `${online} · 可见标签 ${st.visibleCount || 0}/${st.tabCount || 0} · v${st.version || ''}`
      metaEl.append(line1, line2)
    } else {
      metaEl.textContent = '尚未填写面板地址与配对令牌'
    }
  } catch (err) {
    statusEl.className = 'status error'
    statusEl.textContent = String(err.message || err)
  }
}

document.getElementById('openPanel').addEventListener('click', async () => {
  try {
    await send({ type: 'openPanel' })
    window.close()
  } catch (err) {
    statusEl.textContent = String(err.message || err)
  }
})

document.getElementById('reconnect').addEventListener('click', async () => {
  await send({ type: 'reconnect' }).catch((err) => {
    statusEl.textContent = String(err.message || err)
  })
  render()
})

document.getElementById('options').addEventListener('click', async () => {
  await send({ type: 'openOptions' })
  window.close()
})

render()
setInterval(render, 2000)
