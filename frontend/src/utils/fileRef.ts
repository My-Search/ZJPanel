// 从自然语言里识别文件路径：`主机名:/绝对路径`、Windows 盘符路径、POSIX 绝对路径。
//
// 只做纯文本扫描，markdown 结构（围栏代码块、已有链接）由调用方排除。
// 识别规则必须克制：中文回复里路径后经常直接跟标点与说明文字，
// 多吞一个字就会定位到不存在的路径（表现为点击后 404 / 看不出发生了什么）。

export interface FileRef { start: number; end: number; path: string; host: string }

// 路径正文到此为止：空白、引号/反引号、尖括号，以及中文标点与全角括号。
// 中文标点几乎不会出现在真实路径里，却能可靠地把后面的说明文字切开。
const HOST_PATH_RE = /(#?[\w.@\-\u4e00-\u9fa5]{2,64}):(\/[^\s<>"'`“”‘’（）【】《》「」『』〈〉…·，。、；：！？｜]+)/gu
const WIN_PATH_RE = /([A-Za-z]:[\\/][^\s<>"'`“”‘’（）【】《》「」『』〈〉…·，。、；：！？｜]+)/g
const POSIX_PATH_RE = /\/(?:[\w.@~+\-\u4e00-\u9fa5]+\/)+[\w.@~+\-\u4e00-\u9fa5]*/g
// 这些前缀是 URL / 协议，不是主机名（如 https://…）
const SCHEME_HOSTS = new Set(['http', 'https', 'ftp', 'ftps', 'ssh', 'sftp', 'file', 'mailto', 'tel', 'ws', 'wss'])

/** 去掉路径末尾的句读与不配对的右括号（中文语境下最常见） */
export function trimPathTail(p: string): string {
  let s = p
  for (;;) {
    const last = s[s.length - 1]
    if (!last) return s
    if ('.,;:!?、，。；：！？…·'.includes(last)) { s = s.slice(0, -1); continue }
    const pairs: Record<string, string> = {
      ')': '(', ']': '[', '}': '{', '”': '“', '’': '‘', '»': '«',
      '）': '（', '】': '【', '》': '《', '」': '「', '』': '『', '〉': '〈',
    }
    const open = pairs[last]
    if (open) {
      const opens = s.split(open).length - 1
      const closes = s.split(last).length - 1
      if (closes > opens) { s = s.slice(0, -1); continue }
    }
    return s
  }
}

/** 扫描一段纯文本里的文件路径，重叠时保留靠前的（主机声明优先于裸路径） */
export function scanFileRefs(text: string): FileRef[] {
  const refs: FileRef[] = []
  for (const m of text.matchAll(HOST_PATH_RE)) {
    // 前缀必须是独立单词：避免从 https:// 中间截出一段当成主机名
    if (m.index! > 0 && /[\w.:@/\-]/.test(text[m.index! - 1])) continue
    const host = m[1]
    if (SCHEME_HOSTS.has(host.toLowerCase())) continue
    const path = trimPathTail(m[2])
    if (path.length < 2) continue
    refs.push({ start: m.index!, end: m.index! + host.length + 1 + path.length, path, host })
  }
  for (const m of text.matchAll(WIN_PATH_RE)) {
    // x:/ 这种单字母开头基本是 URL 协议（https://），真正的盘符路径后面不会紧跟第二个斜杠
    if (m.index! > 0 && /[\w.:/]/.test(text[m.index! - 1])) continue
    if (m[1][2] === '/' && m[1][3] === '/') continue
    const path = trimPathTail(m[1])
    if (path.length < 4) continue
    refs.push({ start: m.index!, end: m.index! + path.length, path, host: '' })
  }
  for (const m of text.matchAll(POSIX_PATH_RE)) {
    const start = m.index!
    // 路径前面不能紧跟着单词字符或分隔符，否则只是更长 token 的一截（如 URL）
    if (start > 0 && /[\w.:/~\-]/.test(text[start - 1])) continue
    const path = trimPathTail(m[0])
    if (path.length < 4) continue
    refs.push({ start, end: start + path.length, path, host: '' })
  }
  refs.sort((a, b) => a.start - b.start || b.end - a.end)
  const kept: FileRef[] = []
  for (const r of refs) {
    if (kept.some(k => r.start < k.end && r.end > k.start)) continue
    kept.push(r)
  }
  return kept
}