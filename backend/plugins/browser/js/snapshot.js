(function (options) {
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
    viewport: { width: window.innerWidth, height: window.innerHeight },
    scroll: {
      x: window.scrollX,
      y: window.scrollY,
      height: document.documentElement.scrollHeight,
      viewportHeight: window.innerHeight
    }
  }
})