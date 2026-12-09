/*
 * ZJPanel 插件页共享 i18n 运行时。
 * 页面用法：
 *   <script src="/plugin-shared/zjp-i18n.js" data-catalog="./i18n"></script>
 *   <span data-i18n="db.title">数据库管理</span>
 *   ZJPI18n.t('db.saved', { name: 'demo' })
 *   await ZJPI18n.ready
 *
 * 语言跟随浏览器：zh* → zh-CN，其余 → en-US。?lang= 仅用于调试。
 * 目录文件为 plugin-assets/<id>/i18n/<locale>.json（嵌套对象，点分 key）。
 */
(function () {
  'use strict'

  var script = document.currentScript
  var catalogBase = (script && script.dataset && script.dataset.catalog) || './i18n'
  // 页面 URL 可能是 /plugin-assets/<id>（无尾斜杠）或 /plugin-assets/<id>/<tab>；
  // 相对 ./i18n 在无尾斜杠时会落到 /plugin-assets/i18n。统一按插件 ID 推导绝对目录。
  var pluginPath = location.pathname.match(/^\/plugin-assets\/([^/]+)/)
  if (pluginPath) catalogBase = '/plugin-assets/' + pluginPath[1] + '/i18n'
  var supported = [
    { code: 'zh-CN', test: /^zh($|-)/i },
    { code: 'en-US', test: /^en($|-)/i },
  ]
  var fallbackLocale = 'en-US'

  function negotiate(tags) {
    for (var i = 0; i < tags.length; i++) {
      var tag = String(tags[i] || '')
      for (var j = 0; j < supported.length; j++) {
        if (supported[j].test.test(tag)) return supported[j].code
      }
    }
    return fallbackLocale
  }

  var override = new URLSearchParams(location.search).get('lang')
  var tags = override ? [override] : (navigator.languages && navigator.languages.length ? navigator.languages : [navigator.language || 'en'])
  var locale = negotiate(tags)
  var messages = {}
  var fallbackMessages = {}

  function lookup(obj, key) {
    var cur = obj
    var parts = String(key).split('.')
    for (var i = 0; i < parts.length; i++) {
      if (cur == null || typeof cur !== 'object') return undefined
      cur = cur[parts[i]]
    }
    return typeof cur === 'string' ? cur : undefined
  }

  function render(tpl, params) {
    if (!params) return tpl
    return String(tpl).replace(/\{(\w+)\}/g, function (m, k) {
      return params[k] == null ? m : String(params[k])
    })
  }

  function t(key, params) {
    var v = lookup(messages, key)
    if (v == null) v = lookup(fallbackMessages, key)
    if (v == null) return key
    return render(v, params)
  }

  function apply(root) {
    root = root || document
    var nodes = root.querySelectorAll('[data-i18n]')
    for (var i = 0; i < nodes.length; i++) nodes[i].textContent = t(nodes[i].getAttribute('data-i18n'))
    nodes = root.querySelectorAll('[data-i18n-html]')
    for (var j = 0; j < nodes.length; j++) nodes[j].innerHTML = t(nodes[j].getAttribute('data-i18n-html'))
    nodes = root.querySelectorAll('[data-i18n-placeholder]')
    for (var k = 0; k < nodes.length; k++) nodes[k].setAttribute('placeholder', t(nodes[k].getAttribute('data-i18n-placeholder')))
    nodes = root.querySelectorAll('[data-i18n-title]')
    for (var l = 0; l < nodes.length; l++) nodes[l].setAttribute('title', t(nodes[l].getAttribute('data-i18n-title')))
    nodes = root.querySelectorAll('[data-i18n-aria-label]')
    for (var m = 0; m < nodes.length; m++) nodes[m].setAttribute('aria-label', t(nodes[m].getAttribute('data-i18n-aria-label')))
  }

  function load(loc) {
    return fetch(catalogBase + '/' + loc + '.json', { credentials: 'same-origin' })
      .then(function (r) { if (!r.ok) throw new Error('catalog ' + loc + ' ' + r.status); return r.json() })
  }

  var ready = load(locale)
    .catch(function () { return locale === fallbackLocale ? Promise.reject(new Error('missing catalog')) : load(fallbackLocale) })
    .then(function (data) {
      messages = data || {}
      if (locale !== fallbackLocale) {
        return load(fallbackLocale).then(function (data2) { fallbackMessages = data2 || {} }).catch(function () { fallbackMessages = messages })
      }
      fallbackMessages = messages
    })
    .then(function () {
      document.documentElement.lang = locale
      if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', function () { apply(document) })
      } else {
        apply(document)
      }
    })
    .catch(function (err) {
      // 目录缺失时页面仍可用：中文源文案保留，控制台给出定位线索。
      if (window.console) console.warn('[zjp-i18n]', err)
    })

  function fmtDate(value, opts) {
    if (!value) return '-'
    return new Date(value).toLocaleDateString(locale, opts || {})
  }
  function fmtDateTime(value, opts) {
    if (!value) return '-'
    return new Date(value).toLocaleString(locale, opts || { hour12: false })
  }
  function fmtNumber(n, opts) {
    return new Intl.NumberFormat(locale, opts || {}).format(n)
  }
  function fmtDuration(totalSeconds) {
    var n = Math.max(0, Math.floor(totalSeconds || 0))
    var units = [['day', 86400], ['hour', 3600], ['minute', 60], ['second', 1]]
    var parts = []
    for (var i = 0; i < units.length; i++) {
      var size = units[i][1]
      if (n < size) continue
      var v = Math.floor(n / size)
      n -= v * size
      parts.push(new Intl.NumberFormat(locale, { style: 'unit', unit: units[i][0], unitDisplay: 'narrow' }).format(v))
    }
    return parts.length ? parts.join(' ') : new Intl.NumberFormat(locale, { style: 'unit', unit: 'second', unitDisplay: 'narrow' }).format(0)
  }
  function fmtBytes(n) {
    if (n == null) return '-'
    var units = ['B', 'KB', 'MB', 'GB', 'TB']
    var i = 0
    while (n >= 1024 && i < units.length - 1) { n /= 1024; i++ }
    return n.toFixed(i === 0 ? 0 : 1) + units[i]
  }

  window.ZJPI18n = {
    locale: locale,
    t: t,
    apply: apply,
    ready: ready,
    fmtDate: fmtDate,
    fmtDateTime: fmtDateTime,
    fmtNumber: fmtNumber,
    fmtDuration: fmtDuration,
    fmtBytes: fmtBytes,
  }
})()