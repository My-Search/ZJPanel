// 用真实分页逻辑、Vue 响应式状态和模拟游标接口重放长会话。无需浏览器或测试框架。
import assert from 'node:assert/strict'
import { reactive } from 'vue'
import { createMessagePager, type MessageState } from '../src/store/messagePager.ts'
import type { OpsMessage } from '../src/store/opsagent.ts'

const row = (id: number, content = '') => ({ id, content, sessionId: 1, role: 'assistant' } as OpsMessage)
// 不连续的 ID：会话之间共用自增序列，不能靠 id ± 1 翻页。
const rows = Array.from({ length: 5400 }, (_, i) => row(3 * (i + 1)))
const state: MessageState = reactive({ messages: {}, msgHasOlder: {}, msgTail: {} })
let pause: Promise<void> | undefined
let unblock: () => void
function delay() { pause = new Promise<void>(resolve => { unblock = resolve }) }
const pager = createMessagePager(state, async (id, query) => {
  const params = new URLSearchParams(query)
  const after = Number(params.get('afterId'))
  const before = Number(params.get('beforeId')) || Infinity
  const limit = Number(params.get('limit')) || 200
  const data = id === 1 ? rows : rows.slice(0, 10)
  const page = after ? data.filter(m => m.id > after).slice(0, limit) : data.filter(m => m.id < before).slice(-limit)
  await pause
  return structuredClone(page)
})
function checkWindow() {
  const shown = state.messages[1]
  const tail = state.msgTail[1] || []
  assert.ok(shown.length + tail.length <= 5000)
  const start = rows.findIndex(m => m.id === shown[0].id)
  assert.deepEqual(shown.map(m => m.id), rows.slice(start, start + shown.length).map(m => m.id))
}
await pager.sync(1)
assert.equal(state.messages[1].length, 200)
for (let i = 0; i < 26; i++) {
  const first = state.messages[1][0].id
  assert.equal(await pager.page(1, 'older'), 200)
  assert.ok(state.messages[1][0].id < first, '每次翻页都要推进游标')
  checkWindow()
}
assert.equal(state.messages[1][0].id, rows[0].id)
assert.equal(state.msgHasOlder[1], false)
assert.ok(state.msgTail[1])
const historyEnd = state.messages[1].at(-1)!.id
const next = row(18000, 'live')
rows.push(next)
pager.upsert(1, { ...next })
await pager.sync(1)
assert.equal(state.messages[1].at(-1)!.id, historyEnd, 'WS 和重连不拼接有缺口的历史')
assert.equal(pager.live(1).at(-1)!.id, next.id)
for (let i = 0; state.msgTail[1]; i++) {
  assert.ok(i < 5)
  assert.ok(await pager.page(1, 'newer') > 0)
  checkWindow()
}
assert.equal(state.messages[1].at(-1)!.id, next.id)
assert.equal(state.msgHasOlder[1], true)
const boundary = state.messages[1][0].id
assert.equal(await pager.previous(1, boundary), rows.findLast(m => m.id < boundary)!.id)
await pager.page(1, 'older')
pager.latest(1)
assert.equal(state.messages[1].at(-1)!.id, next.id)
assert.equal(state.msgTail[1], undefined)

// 恰好满 5000 条时，翻页请求在途收到 WS，仍须保留请求时的分页边界。
for (let i = 0; i < 24; i++) await pager.page(1, 'older')
assert.equal(state.messages[1].length, 5000)
const beforePush = state.messages[1][0].id
delay()
const pendingPage = pager.page(1, 'older')
const pushed = row(18003, 'during page')
rows.push(pushed)
pager.upsert(1, { ...pushed })
unblock!()
assert.equal(await pendingPage, 200)
assert.ok(state.messages[1][0].id < beforePush)
assert.equal(pager.live(1).at(-1)?.id, pushed.id)
checkWindow()
pager.latest(1)
checkWindow()

// HTTP 快照可能落后于已显示的流式增量，但不能覆盖随后到达的服务端定稿。
const streaming = { ...row(18006, 'abc'), meta: '{"streaming": true}' }
rows.push(streaming)
pager.upsert(1, { ...streaming, content: 'abcdef' })
await pager.sync(1)
assert.equal(pager.live(1).at(-1)!.content, 'abcdef')
streaming.meta = '{}'
streaming.content = 'done'
await pager.sync(1)
assert.equal(pager.live(1).at(-1)!.content, 'done')

// HTTP 回补在途时，WS 定稿优先；回退和删除使在途响应失效。
const finalRow = row(18009, 'final')
rows.push(finalRow)
delay()
const stale = pager.sync(1)
pager.upsert(1, { ...finalRow })
unblock!()
await stale
assert.equal(pager.live(1).at(-1)!.content, 'final')
delay()
const older = pager.page(1, 'older')
pager.rewind(1, 0)
unblock!()
await older
assert.equal(state.messages[1].length, 0)
assert.equal(state.msgHasOlder[1], false)
await pager.sync(2)
assert.equal(await pager.previous(2, state.messages[2][0].id), 0)
delay()
const deleted = pager.sync(2)
pager.remove(2)
unblock!()
await deleted
assert.equal(state.messages[2], undefined)
console.log('OK: 5400 messages, bidirectional paging, WS, resync, edit, rewind and removal')
