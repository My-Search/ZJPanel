import type { OpsMessage } from './opsagent'

export interface MessageState {
  messages: Record<number, OpsMessage[]>
  msgHasOlder: Record<number, boolean>
  // 仅在向前翻页导致尾部被裁掉时存在。实时帧与后台回补写到这里，不拼接两个不连续的区间。
  msgTail: Record<number, OpsMessage[]>
}

const pageSize = 200
const maxRows = 5000
const historySize = maxRows - pageSize

function merge(base: OpsMessage[], incoming: OpsMessage[]) {
  const map = new Map(base.map(m => [m.id, m]))
  for (const m of incoming) map.set(m.id, m)
  return [...map.values()].sort((a, b) => a.id - b.id)
}

// 额外请求一行判断边界，避免整页恰好填满时再翻出一个空页。
export function createMessagePager(state: MessageState, request: (id: number, query: string) => Promise<OpsMessage[]>) {
  const pages = new Map<number, symbol>()
  const syncs = new Map<number, Set<number>>()
  const live = (id: number) => state.msgTail[id] ?? state.messages[id] ?? []

  function setLive(id: number, rows: OpsMessage[]) {
    if (state.msgTail[id]) {
      state.msgTail[id] = rows.slice(-pageSize)
    } else {
      if (rows.length > maxRows) state.msgHasOlder[id] = true
      state.messages[id] = rows.slice(-maxRows)
    }
  }

  function upsert(id: number, row: OpsMessage) {
    syncs.get(id)?.add(row.id)
    setLive(id, merge(live(id), [row]))
  }

  async function sync(id: number, afterId = 0): Promise<OpsMessage[]> {
    // 同一会话只有最新请求可以落地；请求发出后到达的 WS 行优先于 HTTP 快照。
    const touched = new Set<number>()
    syncs.set(id, touched)
    try {
      const rows = await request(id, `afterId=${afterId}&limit=${pageSize + 1}`)
      if (syncs.get(id) !== touched) return rows
      if (afterId && rows.length > pageSize) return sync(id) // 离线期间新增超过一页，直接同步尾页
      const cur = live(id)
      const fresh = rows.slice(-pageSize)
      const first = fresh[0]?.id
      // 若断线超过一页，两段没有共同游标，不能把新尾页直接拼在断线前的末行之后。
      const connected = afterId > 0 || (rows.length > pageSize && cur.some(m => m.id === first))
      const keep = cur.filter(m => touched.has(m.id) || (connected && m.id < (first ?? Infinity)))
      // 流式内容每隔一段时间才落库，不能用较短的快照覆盖已经收到的增量。
      for (const m of fresh) {
        if (m.role !== 'assistant' || !m.meta) continue
        try { if (JSON.parse(m.meta)?.streaming !== true) continue } catch { continue }
        const local = cur.find(r => r.id === m.id)
        if (!local) continue
        if (local.content.startsWith(m.content)) m.content = local.content
        if (local.reasoning?.startsWith(m.reasoning ?? '')) m.reasoning = local.reasoning
      }
      if (!afterId && !state.msgTail[id] && (!connected || state.msgHasOlder[id] == null)) {
        state.msgHasOlder[id] = rows.length > pageSize
      }
      setLive(id, merge(fresh, keep))
      return fresh
    } finally {
      if (syncs.get(id) === touched) syncs.delete(id)
    }
  }

  async function page(id: number, direction: 'older' | 'newer'): Promise<number> {
    const older = direction === 'older'
    const cur = state.messages[id]
    if (!cur?.length || (!older && !state.msgTail[id])) return 0
    const token = Symbol()
    pages.set(id, token)
    const cursor = older ? cur[0].id : cur[cur.length - 1].id
    try {
      const rows = await request(id, `${older ? 'beforeId' : 'afterId'}=${cursor}&limit=${pageSize + 1}`)
      if (pages.get(id) !== token) return 0
      const shown = state.messages[id]
      const more = rows.length > pageSize
      const added = older ? rows.slice(-pageSize) : rows.slice(0, pageSize)
      if (older) {
        // 满窗口请求在途时，WS 追加会挤掉首行。保留请求时的连续区间，
        // 最新页则必须取响应到达时的状态，否则会丢实时消息或反复翻同一页。
        const moved = shown[0]?.id !== cursor
        const joined = [...added, ...(moved ? cur : shown)]
        if (!state.msgTail[id] && (moved || joined.length > maxRows)) state.msgTail[id] = shown.slice(-pageSize)
        state.messages[id] = joined.slice(0, state.msgTail[id] ? historySize : maxRows)
        state.msgHasOlder[id] = more
      } else {
        let joined = [...shown, ...added]
        if (!more) {
          // 已追到实时区间。翻页期间到达的 WS 消息也要保留。
          joined = merge(joined, state.msgTail[id])
          delete state.msgTail[id]
        }
        const limit = more ? historySize : maxRows
        if (joined.length > limit) state.msgHasOlder[id] = true
        state.messages[id] = joined.slice(-limit)
      }
      return added.length
    } finally {
      if (pages.get(id) === token) pages.delete(id)
    }
  }

  function latest(id: number) {
    pages.delete(id)
    if (!state.msgTail[id]) return
    state.messages[id] = state.msgTail[id]
    delete state.msgTail[id]
    state.msgHasOlder[id] = true
  }

  function rewind(id: number, cut: number) {
    pages.delete(id)
    syncs.delete(id)
    if (state.msgTail[id] && cut > (state.messages[id].at(-1)?.id ?? 0)) latest(id)
    delete state.msgTail[id]
    state.messages[id] = (state.messages[id] || []).filter(m => m.id <= cut)
    if (!state.messages[id].length) state.msgHasOlder[id] = cut > 0
  }

  function remove(id: number) {
    pages.delete(id)
    syncs.delete(id)
    delete state.messages[id]
    delete state.msgTail[id]
    delete state.msgHasOlder[id]
  }

  async function previous(id: number, messageId: number): Promise<number> {
    const rows = state.messages[id] || []
    const index = rows.findIndex(m => m.id === messageId)
    if (index > 0) return rows[index - 1].id
    if (index === 0 && state.msgHasOlder[id] === false) return 0
    // 不能把分页边界误当成会话开头：回退到 0 会清空整个会话。
    const [prev] = await request(id, `beforeId=${messageId}&limit=1`)
    if (!prev) throw new Error('missing_previous_message')
    return prev.id
  }

  // WS 流式增量直接追加到响应式行上，也应阻止迟到的 HTTP 快照覆盖。
  const touch = (id: number, messageId: number) => syncs.get(id)?.add(messageId)
  return { live, upsert, touch, sync, page, latest, rewind, remove, previous }
}
