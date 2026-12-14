// POSIX 远端路径工具（浏览器端没有 path 模块，这里只覆盖文件面板用到的语义）。
// 远端都是 Linux/Unix（SFTP），路径一律是绝对路径；Windows 盘符不在本模块处理。

// 零宽/格式控制符：Agent 回复里的路径常夹带 U+200B 等不可见字符，
// 按原样请求必然 404，面包屑还会多出一级看不见的目录。
const INVISIBLE = /[\u200b-\u200f\u2060\ufeff]/g

/**
 * 折叠重复斜杠、丢弃空段：`//opt//a/` → `/opt/a`。
 * 只整理分隔符，不改动各段内容，用于目录列表/面包屑等内部路径。
 */
export function collapsePath(p: string): string {
  return '/' + String(p || '').split('/').filter(Boolean).join('/')
}

/**
 * 规范化外部输入的路径（Agent 消息、地址栏输入）：
 * 在折叠空段之外，逐段去掉首尾空白与不可见字符。
 */
export function cleanPath(raw: unknown): string {
  const segs = String(raw ?? '')
    .replace(INVISIBLE, '')
    .split('/')
    .map(s => s.trim())
    .filter(Boolean)
  return '/' + segs.join('/')
}

/** 上一级目录；根目录返回 `/`。 */
export function parentPath(p: string): string {
  const parts = collapsePath(p).split('/').filter(Boolean)
  parts.pop()
  return '/' + parts.join('/')
}

/**
 * 拼接目录与条目名。条目名来自目录列表，必须原样保留（可能带空格），
 * 因此这里只折叠目录侧的重复斜杠，不对 name 做任何处理。
 */
export function joinPath(dir: string, name: string): string {
  const base = collapsePath(dir)
  return base === '/' ? '/' + name : base + '/' + name
}

/** 路径最后一段（文件名/目录名）。 */
export function baseName(p: string): string {
  return collapsePath(p).split('/').filter(Boolean).pop() || ''
}