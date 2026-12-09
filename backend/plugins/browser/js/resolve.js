(function (target) {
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
    el = document.activeElement
  }
  if (el) {
    el.scrollIntoView({ block: 'center', inline: 'center' })
    const rect = el.getBoundingClientRect()
    const tag = el.tagName.toLowerCase()
    return {
      found: true,
      x: rect.left + rect.width / 2,
      y: rect.top + rect.height / 2,
      tag,
      text: String(el.innerText || el.value || '').replace(/\s+/g, ' ').trim().slice(0, 140),
      editable: (tag === 'input' || tag === 'textarea' || tag === 'select' || el.isContentEditable) && !el.disabled && !el.readOnly
    }
  }
  if (target && typeof target.x === 'number' && typeof target.y === 'number') {
    return { found: true, x: target.x, y: target.y, tag: 'point', text: '', editable: false }
  }
  return { found: false, error: '元素不存在（页面可能已变化，请重新 snapshot）' }
})