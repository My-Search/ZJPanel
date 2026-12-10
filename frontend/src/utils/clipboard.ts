// 剪贴板工具：面板常见部署形态是 http://<内网IP>:9000（非 localhost、非 HTTPS），
// 此时 navigator.clipboard 不存在或直接抛错。原实现只调 clipboard.writeText，
// 结果「复制安装命令」这类关键路径必然失败——而它正是主机接入的第一步。
//
// 这里统一走「安全上下文优先 → textarea + execCommand 回退」，
// 调用方只按返回值决定成功/失败提示。
export async function copyText(text: string): Promise<boolean> {
  if (!text) return false
  try {
    if (window.isSecureContext && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch {
    // 权限被拒 / 浏览器实现差异：继续尝试回退路径
  }
  try {
    const ta = document.createElement('textarea')
    ta.value = text
    ta.setAttribute('readonly', '')
    // 固定在视口外且透明，避免页面滚动与闪烁
    ta.style.position = 'fixed'
    ta.style.top = '-1000px'
    ta.style.left = '-1000px'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.focus()
    ta.select()
    ta.setSelectionRange(0, ta.value.length)
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    return ok
  } catch {
    return false
  }
}