// 双语 catalog 门禁：key 集合、占位符必须完全一致，消息语法必须可被 vue-i18n 编译。
// 覆盖主面板 src/i18n/locales/<locale>/*.json 与内置插件页 plugin-assets/<id>/dist/i18n/<locale>.json。
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { baseCompile } from '@intlify/message-compiler'

const root = new URL('../src/i18n/locales/', import.meta.url)
const pluginRoot = new URL('../../plugin-assets/', import.meta.url)

const readLocaleDir = (dir) => {
  const out = {}
  for (const file of readdirSync(dir).filter(f => f.endsWith('.json')).sort()) {
    out[file] = JSON.parse(readFileSync(new URL(file, dir), 'utf8'))
  }
  return out
}
const flatten = (obj, prefix = '', out = new Map()) => {
  for (const [k, v] of Object.entries(obj)) {
    const key = prefix ? `${prefix}.${k}` : k
    if (v && typeof v === 'object' && !Array.isArray(v)) flatten(v, key, out)
    else out.set(key, String(v))
  }
  return out
}
const placeholders = (s) => new Set([...s.matchAll(/\{(\w+)\}/g)].map(m => m[1]))

let failed = false
let files = 0
let keys = 0

function compare(label, zh, en) {
  const zhFiles = new Set(Object.keys(zh))
  const enFiles = new Set(Object.keys(en))
  files += zhFiles.size
  for (const file of zhFiles) if (!enFiles.has(file)) { console.error(`${label}: 缺少英文文件 ${file}`); failed = true }
  for (const file of enFiles) if (!zhFiles.has(file)) { console.error(`${label}: 多出英文文件 ${file}`); failed = true }

  for (const file of [...zhFiles].filter(f => enFiles.has(f)).sort()) {
    const z = flatten(zh[file])
    const e = flatten(en[file])
    keys += z.size
    for (const key of z.keys()) if (!e.has(key)) { console.error(`${label}/${file}: 英文缺 key ${key}`); failed = true }
    for (const key of e.keys()) if (!z.has(key)) { console.error(`${label}/${file}: 英文多 key ${key}`); failed = true }
    for (const [key, zv] of z) {
      if (!e.has(key)) continue
      const zp = placeholders(zv), ep = placeholders(e.get(key))
      const miss = [...zp].filter(p => !ep.has(p))
      const extra = [...ep].filter(p => !zp.has(p))
      if (miss.length || extra.length) {
        console.error(`${label}/${file}: ${key} 占位符不一致 中文[${[...zp]}] 英文[${[...ep]}]`)
        failed = true
      }
    }
  }
}

// 面板文案由 vue-i18n 在首次 t() 时编译：@ 是链接语法、{{x}} 是嵌套占位符，
// 普通文本里出现会被判为非法并让整块渲染失败（如弹窗只剩空遮罩）。
function checkMessageSyntax(label, catalogs) {
  for (const [file, tree] of Object.entries(catalogs)) {
    for (const [key, value] of flatten(tree)) {
      const errs = []
      try {
        baseCompile(value, { location: false, onError: (e) => errs.push(e) })
      } catch (e) {
        errs.push(e)
      }
      if (errs.length) {
        console.error(`${label}/${file}: ${key} 消息语法非法（${errs[0].message}）; 字面 @ 请写成 {'@'}，字面 {{x}} 请拆成 {'{{'}x{'}}'}`)
        failed = true
      }
    }
  }
}

const zhPanel = readLocaleDir(new URL('zh-CN/', root))
const enPanel = readLocaleDir(new URL('en-US/', root))
compare('面板', zhPanel, enPanel)
checkMessageSyntax('面板', zhPanel)

for (const dirent of readdirSync(pluginRoot, { withFileTypes: true })) {
  if (!dirent.isDirectory() || dirent.name.startsWith('_')) continue
  const zhFile = new URL(`${dirent.name}/dist/i18n/zh-CN.json`, pluginRoot)
  const enFile = new URL(`${dirent.name}/dist/i18n/en-US.json`, pluginRoot)
  if (!existsSync(zhFile) || !existsSync(enFile)) {
    if (existsSync(zhFile) || existsSync(enFile)) {
      console.error(`插件 ${dirent.name}: i18n 只有单语文件`)
      failed = true
    }
    continue
  }
  compare(`插件 ${dirent.name}`, { 'catalog.json': JSON.parse(readFileSync(zhFile, 'utf8')) }, { 'catalog.json': JSON.parse(readFileSync(enFile, 'utf8')) })

  // 页面引用的 key 必须都能落到两种语言，避免运行时回落到源码里的中文兜底。
  const htmlFile = new URL(`${dirent.name}/dist/index.html`, pluginRoot)
  if (!existsSync(htmlFile)) continue
  const html = readFileSync(htmlFile, 'utf8')
  const used = new Set([
    ...[...html.matchAll(/data-i18n(?:-placeholder|-title|-aria-label|-html)?="([^"]+)"/g)].map(m => m[1]),
    ...[...html.matchAll(/ZJPI18n\.t\(\s*['"]([^'"]+)['"]/g)].map(m => m[1]),
  ])
  const zh = flatten(JSON.parse(readFileSync(zhFile, 'utf8')))
  const en = flatten(JSON.parse(readFileSync(enFile, 'utf8')))
  for (const key of used) {
    if (!zh.has(key)) { console.error(`插件 ${dirent.name}/index.html: 中文缺 key ${key}`); failed = true }
    if (!en.has(key)) { console.error(`插件 ${dirent.name}/index.html: 英文缺 key ${key}`); failed = true }
  }
}

if (failed) process.exit(1)
console.log(`i18n catalogs OK: ${files} files, ${keys} keys`)