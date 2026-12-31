import { reactive } from 'vue'
import { createMessagePager, type MessageState } from './messagePager'
import { get, getQuiet, post, put, del, upload } from '../api'
import { t } from '../i18n'

export interface OpsSession {
  id: number
  title: string
  source: string // manual | event:<topic> | inspect | fork
  status: 'running' | 'waiting_confirm' | 'idle' | 'interrupted' | 'error'
  defenseMode: OpsMode
  reasoningEffort: string // 会话级思考强度（default = 模型默认；空 = 未指定，运行时按配置默认/回落解析）
  hostId: number | null
  error: string
  createdAt: string
  updatedAt: string
  viewedAt: string | null // 最后打开会话的时间；为空或早于 updatedAt = 完成后未查看（列表分组依据）
}

// 上下文用量（估算 tokens / 模型窗口配置）。
// 单独存放而不是挂在会话对象上：会话列表刷新会用接口返回的新对象整表替换 sessions，
// 挂在上面的字段会被抹掉（表现为回复完成后上下文条消失）。
export interface OpsContextUsage { tokens: number; limit: number }
type DetailMode = 'check' | 'select' | 'resync'

// 防御模式是会话级授权级别（工作台创建/切换；巡检任务各自指定；事件会话用全局默认）。
export type OpsMode = 'observe' | 'confirm' | 'auto'
export const OPS_MODE_OPTIONS: { value: OpsMode; label: string; hint: string }[] = [
  { value: 'observe', label: t('opsagent.mode.observe'), hint: t('opsagent.mode.observeHint') },
  { value: 'confirm', label: t('opsagent.mode.confirm'), hint: t('opsagent.mode.confirmHint') },
  { value: 'auto', label: t('opsagent.mode.auto'), hint: t('opsagent.mode.autoHint') },
]
export const opsModeLabel = (m?: string) => OPS_MODE_OPTIONS.find(o => o.value === m)?.label || ''

// ---- 思考强度（OpenAI reasoning_effort）----
// 预设按强度升序（none < minimal < low < medium < high < xhigh < max）；
// 自定义值按列表位置排在预设之后（越靠后越强）。
const EFFORT_PRESET_RANK: Record<string, number> = { none: -1, minimal: 0, low: 1, medium: 2, high: 3, xhigh: 4, max: 5 }
export const DEFAULT_REASONING_EFFORTS = ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max']
// 模型默认：不发送 reasoning_effort，由模型/网关自身的默认思考强度决定（与后端 EffortModelDefault 一致）。
export const EFFORT_MODEL_DEFAULT = 'default'
// 首次安装/未配置时的默认档位（与后端 defaultReasoningEffort 一致）。
export const DEFAULT_REASONING_EFFORT = EFFORT_MODEL_DEFAULT
const EFFORT_LABELS: Record<string, string> = {
  default: t('opsagent.effort.levels.default'), none: t('opsagent.effort.levels.none'),
  minimal: t('opsagent.effort.levels.minimal'), low: t('opsagent.effort.levels.low'),
  medium: t('opsagent.effort.levels.medium'), high: t('opsagent.effort.levels.high'),
  xhigh: t('opsagent.effort.levels.xhigh'), max: t('opsagent.effort.levels.max'),
}
// 各档位的定位/适用场景/成本特征（设置页说明表；自定义档位不展示说明）。
export interface EffortDoc { key: string; name: string; desc: string }
export const EFFORT_DOCS: EffortDoc[] = [
  { key: 'default', name: t('opsagent.effort.docs.default.name'), desc: t('opsagent.effort.docs.default.desc') },
  { key: 'none', name: t('opsagent.effort.docs.none.name'), desc: t('opsagent.effort.docs.none.desc') },
  { key: 'minimal', name: t('opsagent.effort.docs.minimal.name'), desc: t('opsagent.effort.docs.minimal.desc') },
  { key: 'low', name: t('opsagent.effort.docs.low.name'), desc: t('opsagent.effort.docs.low.desc') },
  { key: 'medium', name: t('opsagent.effort.docs.medium.name'), desc: t('opsagent.effort.docs.medium.desc') },
  { key: 'high', name: t('opsagent.effort.docs.high.name'), desc: t('opsagent.effort.docs.high.desc') },
  { key: 'xhigh', name: t('opsagent.effort.docs.xhigh.name'), desc: t('opsagent.effort.docs.xhigh.desc') },
  { key: 'max', name: t('opsagent.effort.docs.max.name'), desc: t('opsagent.effort.docs.max.desc') },
]
/** 强度展示名：预设给本地化名称，自定义值原样展示。 */
export const effortLabel = (v?: string): string => EFFORT_LABELS[v || ''] || v || ''
export function effortRank(name: string, list: string[]): number {
  if (name in EFFORT_PRESET_RANK) return EFFORT_PRESET_RANK[name]
  const i = list.indexOf(name)
  if (i >= 0) return 10 + i
  return 1000 // 已移除/未知值按最强处理
}
/**
 * 从可用列表解析有效强度（与后端 resolveEffort 同规则）：
 * - EFFORT_MODEL_DEFAULT 是合法特殊值（不发送 effort，由模型自身默认决定），直接保留；
 * - 不在列表时先回落到更高的最近一档，没有更高再回落到更低的最近一档。
 */
export function resolveEffort(list: string[], want: string, def: string): string {
  if (want === EFFORT_MODEL_DEFAULT) return EFFORT_MODEL_DEFAULT
  if (!list.length) return ''
  const has = (v: string) => !!v && list.includes(v)
  if (has(want)) return want
  const w = want || def
  if (w === EFFORT_MODEL_DEFAULT) return EFFORT_MODEL_DEFAULT
  if (has(w)) return w
  if (!w) return list[list.length - 1]
  const wr = effortRank(w, list)
  let hi = '', hiR = 0, lo = '', loR = 0
  for (const e of list) {
    const r = effortRank(e, list)
    if (r > wr && (!hi || r < hiR)) { hi = e; hiR = r }
    if (r < wr && (!lo || r > loR)) { lo = e; loR = r }
  }
  return hi || lo || list[list.length - 1]
}

/**
 * 会话是否已查看：终态且 viewedAt 不早于 updatedAt。
 * 必须按时间戳解析比较、不能直接比字符串：服务端时间是「+08:00」偏移格式，
 * 而本地补写的是 toISOString() 的 UTC「Z」格式，跨格式字符串比较必错（表现为打开了仍显示未读）。
 * 进行中的会话天然属于「进行中」组，不算未读。
 */
export function isSessionRead(s: Pick<OpsSession, 'status' | 'viewedAt' | 'updatedAt'>): boolean {
  if (s.status === 'running' || s.status === 'waiting_confirm') return true
  if (!s.viewedAt) return false
  return new Date(s.viewedAt).getTime() >= new Date(s.updatedAt).getTime()
}

// 会话附件（图片/文件）：上传后只传 ID；图片缩略图/原图、文件下载都走鉴权接口。
export interface OpsAttachment {
  id: number
  name: string
  mimeType: string
  size: number
  width?: number
  height?: number
}
export const attachmentUrl = (id: number, thumb = false) =>
  `/api/opsagent/attachments/${id}${thumb ? '?variant=thumb' : ''}`
/** 图片附件走缩略图与内联预览；其它文件展示文件名并走下载。 */
export const isImageAttachment = (a?: Pick<OpsAttachment, 'mimeType'> | null) =>
  !!a && !!a.mimeType && a.mimeType.startsWith('image/')

// 资源引用（composer @ 选择器）：应用 / 网站 / 主机 / 主机文件或目录。
// 只存身份与展示标签，后端在发送时解析成资源事实注入模型上下文（前端不展示明细）。
export type OpsRefKind = 'app' | 'site' | 'host' | 'dir' | 'file'
export interface OpsRef {
  kind: OpsRefKind
  id?: number
  hostId?: number
  path?: string
  label: string
}

// 只来自服务端的活动审批；展示与提交使用同一份不可变身份，不从消息列表推算。
export interface OpsRun {
  id: number; sessionId: number; source: string; mode: string; status: string
  steps: number; tokens: number; durationMs: number; createdAt: string; updatedAt: string
}
export interface OpsChange {
  id: number; sessionId: number; runId: number; messageId: number; hostId: number; siteId: number
  tool: string; action: string; operation?: string; hostName?: string; target: string; reason: string; status: string; approval: string
  risk: string; check: string; evidence: string; recovery: string; before: string; after: string
  createdAt: string; updatedAt: string; diff?: string; siteNames?: string[]
}
export interface OpsApproval {
  readonly plan?: OpsChange
  readonly sessionId: number
  readonly callId: string
  readonly messageId: number
  readonly toolName: string
  readonly toolArgs: string
}

// ask_user 挂起卡片的数据（来自工具行 meta.ask）。
export interface OpsAskOption { label: string; description?: string }
export interface OpsAskQuestion {
  question: string
  header?: string
  options: OpsAskOption[]
  multiSelect?: boolean
}

// subagent 工具进度（来自工具行 meta.subagent）。
export interface OpsSubAgentInfo {
  sessionId: number
  type: string
  description: string
  status: 'running' | 'completed' | 'failed' | 'interrupted'
  tokens?: number
  toolUses?: number
  durationMs?: number
  error?: string
}

// 后台命令任务（host_exec 前台等待超时后转后台）。工作台输入框上方展示运行中命令，
// 列表只含已转后台任务；outputTail 为有界尾部，完整输出由 Agent 的 await 领取。
export interface OpsJob {
  id: number
  sessionId: number
  kind: string
  hostId: number
  hostName: string
  command: string
  status: 'running' | 'completed' | 'failed' | 'cancelled' | 'interrupted'
  background: boolean
  exitCode: number
  error?: string
  outputTail?: string
  blockingWaitSec?: number
  startedAt: string
  finishedAt?: string
  durationMs: number
}

export interface OpsMessage {
  id: number
  sessionId: number
  role: 'user' | 'assistant' | 'tool' | 'event' | 'summary' | 'note'
  content: string
  reasoning?: string // 思考模型的推理过程（仅 assistant，前端折叠卡展示）
  toolName?: string
  toolArgs?: string
  meta?: string | null // JSON：assistant→{toolCalls:[…],streaming?}；tool→{callId,pending?}；summary→{toId,count}；note→{rewind,targetId,files}
  attachments?: OpsAttachment[]
  references?: OpsRef[]
  createdAt: string
}

// 回退清单里的一条文件变更（后端 OpsAgentFileChange 的展示形态）。
export interface OpsFileChange {
  tool: string // write_file | edit_file
  path: string
  hostId: number
  arguments: string // 完整原始参数 JSON
  messageId: number
  occurredAt: string
}
export interface OpsRewindResult {
  truncated: number
  files: OpsFileChange[]
  doc: string
  note: OpsMessage
  session: OpsSession
}

// 可订阅事件：Key 是配置标识（细分事件为 topic.slug），Kind 非空表示只匹配载荷 kind。
export interface OpsEventDesc { key: string; topic: string; kind?: string; group: string; desc: string }

// 排队中的待发送消息：会话运行中继续输入 → 落库排队，当前任务结束后由后端逐条发送；
// priority=true 是「立即发送」项（会打断当前任务优先下发）。刷新页面后由 /queue 回填。
export interface OpsQueueItem {
  id: number
  sessionId: number
  content: string
  priority: boolean
  attachments?: OpsAttachment[]
  references?: OpsRef[]
  createdAt: string
}

// 暂存区草稿：输入框里来不及发送、或被「编辑排队消息」换下来的内容。
// 存服务端（换一台电脑打开同一会话也能看到并点回输入框），按会话归属（附件随会话）。
export interface OpsDraft {
  id: number
  sessionId: number
  content: string
  attachments?: OpsAttachment[]
  references?: OpsRef[]
  createdAt: string
  updatedAt: string
}

// 换下输入框内容时一起提交的「暂存」载荷：编辑排队项 / 点回暂存前把输入框现有内容带过去，
// 由后端在同一事务里先落暂存再执行操作，避免覆盖用户敲了一半的内容。
export interface OpsComposerStash {
  message: string
  attachmentIds?: number[]
  references?: OpsRef[]
}

// 会话任务清单（内置 todo_write 工具维护）
export type OpsTodoStatus = 'pending' | 'in_progress' | 'completed'
export interface OpsTodo { id: string; content: string; status: OpsTodoStatus }

// 当前可用工具（按会话防御模式过滤后由后端返回）
export interface OpsToolInfo { name: string; desc: string; mutating: boolean; builtin: boolean; source?: 'builtin' | 'panel' | 'ext'; server?: string }

// 外部 MCP（第三方 Server，仅运维 Agent 可见）
export interface ExtMCPStatus {
  syncedAt: string
  protocol: string
  serverName: string
  toolCount: number
  readOnlyCount: number
  error: string
  stale: boolean
  circuitOpenUntil: string
  lastCallError: string
}
export interface ExtMCPServerView {
  id: string
  name: string
  enabled: boolean
  transport: 'http' | 'sse' | 'stdio' | string
  url: string
  command: string
  args: string[]
  cwd: string
  env: Record<string, string>
  secretEnvKeys: string[]
  authMode: 'none' | 'bearer' | 'header'
  authHeader: string
  tokenSet: boolean
  headers: Record<string, string>
  secretHeaderKeys: string[]
  timeoutSec: number
  proxy: string
  allowPrivate: boolean
  toolMode: 'all' | 'readonly'
  enabledTools: string[]
  readOnlyTools: string[]
  allowBackgroundAuto: boolean
  status: ExtMCPStatus
}
export interface ExtMCPView { servers: ExtMCPServerView[]; allowStdio: boolean }
export interface ExtMCPImportResult { added: string[]; updated: string[]; skipped: string[] }
export interface ExtMCPToolOption {
  name: string
  description: string
  readOnlyHint: boolean
  destructiveHint: boolean
  enabled: boolean
  readOnly: boolean
}
export interface ExtMCPTestResult {
  ok: boolean
  error?: string
  protocol?: string
  serverName?: string
  elapsedMs: number
  tools: ExtMCPToolOption[]
}
// 编辑草稿：token 留空=沿用旧密文；secretHeaders 值为空=沿用旧值，__DELETE__=删除
export interface ExtMCPServerDraft {
  id: string
  prevId?: string // 编辑已有 Server 时携带原 ID（后端据此强制 ID 不可变）
  name: string
  enabled: boolean
  transport: 'http' | 'sse' | 'stdio'
  url: string
  command: string
  args: string[]
  cwd: string
  env: Record<string, string>
  secretEnv: Record<string, string>
  authMode: 'none' | 'bearer' | 'header'
  authHeader: string
  token: string
  headers: Record<string, string>
  secretHeaders: Record<string, string>
  timeoutSec: number
  proxy: string
  allowPrivate: boolean
  toolMode: 'all' | 'readonly'
  enabledTools: string[]
  readOnlyTools: string[]
  allowBackgroundAuto: boolean
}

export interface LLMProviderView {
  id: string
  name: string
  baseURL: string
  model: string
  apiKeySet: boolean
  contextTokens: number
  active: boolean // 当前「使用」中的提供商
  ready: boolean
  hint: string
}

export interface OpsAgentSettings {
  llm: {
    providers: LLMProviderView[]
    activeId: string
    // 兼容字段：当前使用提供商的扁平视图（工作台只读 ready 提示未配置）
    baseURL: string; model: string; apiKeySet: boolean; ready: boolean; hint: string; contextTokens: number
    reasoningEfforts: string[] // 可选思考强度（升序）
    defaultReasoningEffort: string // 默认思考强度
  }
  agent: { defenseMode: string; attackMode: string; eventEnabled: boolean; events: Record<string, boolean>; allowSSHExec: boolean; allowDestructive: boolean; sessionRetentionDays: number; reasoningEffort?: string; customEffort?: string }
  events: OpsEventDesc[]
}

export interface OpsMemory { kind?: string; source?: string; expiresAt?: string; id: number; scope: string; refId: string; key: string; content: string; updatedAt: string }

// 运维知识库条目：人工维护的操作规范/手册/约定（区别于智能体自动积累的记忆）。
// persistent=true 为常驻知识：每次会话自动注入系统提示词。
export interface OpsKnowledge { id: number; title: string; tags: string; content: string; persistent: boolean; updatedAt: string }

export interface InspectItem { key: string; title: string; hint: string }
export interface InspectTask { id: string; name: string; cron: string; items: string[]; customPrompt: string; hostId: number | null; defenseMode: OpsMode; enabled: boolean }
export interface InspectTaskView extends InspectTask {
  next: string // Go time.Time：零值 = "0001-01-01T00:00:00Z"（未排程）
}

/**
 * AI 运维智能体全局状态（模块级单例，语义等同 pinia store）。
 * 不用 defineStore 的原因：pinia 的 Store 交叉类型（UnwrapRef + PiniaCustomProperties）
 * 在模板表达式较多时会把 vue-tsc 的类型实例化推过深度上限，导致整个模板推断降级
 * 报出成片的假错误；这里用显式浅层接口 + reactive 对象，类型便宜且行为一致。
 *
 * 注意：方法必须直接读写 api 自身字段——不能再用「state 定义 + 展开进 reactive」的写法，
 * 展开是一次性浅拷贝，组件读到的 api.* 会与被修改的 state.* 脱钩，表现为接口全部成功但界面纹丝不动。
 */
export interface OpsAgentAPI extends MessageState {
  open: boolean
  sessions: OpsSession[]
  sessionsTotal: number // 后端命中的会话总数（搜索/分页「加载更多」依据）
  sessionQuery: string  // 当前会话搜索关键词（侧栏搜索框）
  currentId: number | null
  queues: Record<number, OpsQueueItem[]> // 各会话的服务端排队消息（刷新/后台不丢）
  drafts: Record<number, OpsDraft[]> // 各会话的暂存草稿（服务端持久化，换电脑可见）
  todos: Record<number, OpsTodo[]>
  context: Record<number, OpsContextUsage> // 各会话上下文用量（WS context 帧 / 会话详情回填）
  running: number // 运行中/待确认会话数（顶栏角标）
  jobs: Record<number, OpsJob[]> // 各会话后台命令任务（运行中优先，含最近完成）
  settings: OpsAgentSettings | null
  memories: OpsMemory[]
  knowledge: OpsKnowledge[]
  inspects: InspectTaskView[]
  inspectCatalog: InspectItem[]
  extmcp: ExtMCPView | null
  fetchRunning(): Promise<void>
  fetchSessions(opts?: { limit?: number; offset?: number; append?: boolean }): Promise<void>
  searchSessions(q: string): Promise<void>
  loadMoreSessions(): Promise<void>
  markViewed(id: number): Promise<void>
  markAllViewed(): Promise<void>
  fetchMessages(id: number, afterId?: number): Promise<OpsMessage[]>
  fetchOlderMessages(id: number): Promise<number>
  fetchNewerMessages(id: number): Promise<number>
  showLatest(id: number): void
  previousMessageId(id: number, messageId: number): Promise<number>
  fetchQueue(id: number): Promise<void>
  fetchTodos(id: number): Promise<void>
  fetchJobs(id: number): Promise<void>
  cancelJob(id: number, jobId: number): Promise<void>
  selectSession(id: number | null, refreshMessages?: boolean): Promise<void>
  fetchSessionDetail(id: number, mode?: DetailMode): Promise<void>
  uploadAttachment(file: File): Promise<OpsAttachment>
  newSession(message: string, hostId?: number, defenseMode?: OpsMode, attachmentIds?: number[], reasoningEffort?: string, references?: OpsRef[]): Promise<any>
  sendMessage(id: number, message: string, attachmentIds?: number[], references?: OpsRef[]): Promise<void>
  enqueueMessage(id: number, message: string, attachmentIds?: number[], references?: OpsRef[]): Promise<void>
  interruptSend(id: number, message: string, attachmentIds?: number[], references?: OpsRef[]): Promise<{ interrupted?: boolean }>
  promoteQueued(id: number, itemId: number): Promise<{ interrupted?: boolean }>
  removeQueued(id: number, itemId: number): Promise<void>
  recallQueued(id: number, itemId: number, stash?: OpsComposerStash): Promise<{ item: OpsQueueItem; stashed?: OpsDraft }>
  fetchDrafts(id: number): Promise<void>
  saveDraft(id: number, stash: OpsComposerStash): Promise<OpsDraft>
  deleteDraft(id: number, draftId: number): Promise<void>
  restoreDraft(id: number, draftId: number, stash?: OpsComposerStash): Promise<{ draft: OpsDraft; stashed?: OpsDraft }>
  setSessionMode(id: number, mode: OpsMode): Promise<void>
  setSessionEffort(id: number, effort: string): Promise<string>
  lastRuns: Record<number, OpsRun>
  approvals: Record<number, OpsApproval | null>
  confirm(card: OpsApproval, approve: boolean, feedback?: string): Promise<void>
  answerAsk(id: number, callId: string, action: 'accept' | 'decline', answers: Record<string, string>): Promise<void>
  stop(id: number): Promise<void>
  rewind(id: number, messageId: number): Promise<OpsRewindResult>
  fork(id: number, messageId: number, title?: string): Promise<OpsSession>
  removeSession(id: number): Promise<void>
  loadSettings(): Promise<void>
  saveSettings(s: Record<string, any>): Promise<void>
  useLLMProvider(id: string): Promise<void>
  testLLMProvider(payload: { id?: string; baseURL?: string; apiKey?: string; model?: string }): Promise<{ ok: boolean; error?: string }>
  loadMemories(query?: string): Promise<void>
  deleteMemory(id: number): Promise<void>
  loadKnowledge(query?: string): Promise<void>
  saveKnowledge(k: Partial<OpsKnowledge>): Promise<void>
  deleteKnowledge(id: number): Promise<void>
  loadInspects(): Promise<void>
  saveInspect(t: InspectTask): Promise<void>
  deleteInspect(id: string): Promise<void>
  runInspect(id: string): Promise<void>
  loadExtMCP(): Promise<void>
  saveExtMCP(servers: ExtMCPServerDraft[], allowStdio?: boolean): Promise<void>
  importExtMCP(json: string, overwrite?: boolean, allowPrivate?: boolean): Promise<ExtMCPImportResult>
  testExtMCP(draft: ExtMCPServerDraft): Promise<ExtMCPTestResult>
  syncExtMCP(id: string): Promise<{ ok: boolean; error?: string }>
  deleteExtMCP(id: string): Promise<void>
  onWsFrame(frame: any): void
}

// 暂存请求体统一补全字段：message 可为空（只有附件/引用也能暂存），数组缺省补空。
const stashBody = (s?: OpsComposerStash) => ({
  message: s?.message || '',
  attachmentIds: s?.attachmentIds || [],
  references: s?.references || [],
})

// 这些列表的 WS 帧都是整表替换。请求在途期间若列表已换，或同一路径有更新的请求，丢弃旧快照。
const pendingLists = new Map<string, Promise<unknown>>()
async function fetchSessionItems<T>(id: number, resource: 'queue' | 'drafts' | 'todos' | 'jobs', lists: Record<number, T[]>) {
  const url = `/api/opsagent/sessions/${id}/${resource}`
  const previous = lists[id]
  const request = getQuiet<{ items: T[] }>(url)
  pendingLists.set(url, request)
  try {
    const { items } = await request
    if (pendingLists.get(url) === request && lists[id] === previous) lists[id] = items || []
  } catch { /* 保留当前列表，后续推送或回补会再同步 */ }
  finally {
    if (pendingLists.get(url) === request) pendingLists.delete(url)
  }
}

// 状态同步类 fetch*（供轮询 / WS 重连回补 / 可见性恢复 / 页内切换自动拉取）一律走 getQuiet：
// 它们失败会被本地 catch 吞掉并由下一轮自动自愈，不能经拦截器弹全局「网络请求失败」。
// 用户主动提交的动作（post/put/del）与设置页首屏加载仍走普通请求，失败保留全局提示。

export const api: OpsAgentAPI = reactive({
  open: false,
  sessions: [] as OpsSession[],
  sessionsTotal: 0,
  sessionQuery: '',
  currentId: null as number | null,
  messages: {} as Record<number, OpsMessage[]>,
  msgHasOlder: {} as Record<number, boolean>,
  msgTail: {} as Record<number, OpsMessage[]>,
  queues: {} as Record<number, OpsQueueItem[]>,
  drafts: {} as Record<number, OpsDraft[]>,
  todos: {} as Record<number, OpsTodo[]>,
  context: {} as Record<number, OpsContextUsage>,
  running: 0,
  jobs: {} as Record<number, OpsJob[]>,
  settings: null as OpsAgentSettings | null,
  memories: [] as OpsMemory[],
  knowledge: [] as OpsKnowledge[],
  inspects: [] as InspectTaskView[],
  inspectCatalog: [] as InspectItem[],
  extmcp: null as ExtMCPView | null,

  async fetchRunning() {
    try { api.running = (await getQuiet<any>('/api/opsagent/running-count')).count ?? 0 } catch { /* ignore */ }
  },
  /**
   * 会话列表：默认取最近 20 条；后端三组排序（进行中 → 完成未查看 → 已查看）。
   * append=true 时为「加载更多」；limit 可覆盖（WS 防抖刷新时保持已加载条数不塌缩）。
   */
  async fetchSessions(opts: { limit?: number; offset?: number; append?: boolean } = {}) {
    try {
      const limit = opts.limit ?? 20
      const offset = opts.offset ?? 0
      const q = api.sessionQuery ? `&q=${encodeURIComponent(api.sessionQuery)}` : ''
      const r = await getQuiet<{ items: OpsSession[]; total: number }>(`/api/opsagent/sessions?limit=${limit}&offset=${offset}${q}`)
      api.sessionsTotal = r.total ?? 0
      api.sessions = opts.append ? [...api.sessions, ...r.items] : r.items
      void api.fetchRunning() // 角标走独立接口：分页后 items 只是切片，不能当 running 依据
    } catch { /* ignore */ }
  },
  /** 关键词搜索会话（标题或用户发送内容，后端过滤），重置到第一页。 */
  async searchSessions(q: string) {
    api.sessionQuery = q.trim()
    await api.fetchSessions()
  },
  /** 触底加载下一页（loadingMore 守卫并发：触底滚动会连发多次调用）。 */
  async loadMoreSessions() {
    if (loadingMore || api.sessions.length >= api.sessionsTotal) return
    loadingMore = true
    try {
      await api.fetchSessions({ offset: api.sessions.length, append: true })
    } finally {
      loadingMore = false
    }
  },
  /**
   * 标记会话已查看（打开会话时调用）。已读/活跃会话直接跳过，避免每次点击都发请求。
   * 回写服务端返回的 viewedAt（服务端时钟与格式，与 updatedAt 同源可比）；
   * 未读 → 已读会让会话沉入「已查看」组，防抖刷新让排序立即跟上。
   */
  async markViewed(id: number) {
    const s = api.sessions.find(x => x.id === id)
    if (!s || isSessionRead(s)) return
    try {
      const r = await post<any>(`/api/opsagent/sessions/${id}/view`, {})
      s.viewedAt = r.viewedAt || new Date().toISOString()
      scheduleSessionsRefresh()
    } catch { /* ignore */ }
  },
  /**
   * 一键全部已读：服务端只更新未读会话的 viewed_at，返回服务端时钟；
   * 本地把所有已加载会话的 viewedAt 回写成该时间（与 updatedAt 同格式可比），并刷新分组排序。
   */
  async markAllViewed() {
    const r = await post<any>('/api/opsagent/read-all', {})
    const viewedAt = r.viewedAt || new Date().toISOString()
    for (const s of api.sessions) s.viewedAt = viewedAt
    scheduleSessionsRefresh()
  },
  fetchMessages: (id: number, afterId = 0) => pager.sync(id, afterId),
  fetchOlderMessages: (id: number) => pager.page(id, 'older'),
  fetchNewerMessages: (id: number) => pager.page(id, 'newer'),
  showLatest: (id: number) => pager.latest(id),
  previousMessageId: (id: number, messageId: number) => pager.previous(id, messageId),
  fetchQueue: (id: number) => fetchSessionItems(id, 'queue', api.queues),
  fetchDrafts: (id: number) => fetchSessionItems(id, 'drafts', api.drafts),
  fetchTodos: (id: number) => fetchSessionItems(id, 'todos', api.todos),
  fetchJobs: (id: number) => fetchSessionItems(id, 'jobs', api.jobs),
  async cancelJob(id: number, jobId: number) {
    await post(`/api/opsagent/sessions/${id}/jobs/${jobId}/cancel`, {}, { silent: true })
    await api.fetchJobs(id)
  },
  async selectSession(id: number | null, refreshMessages = false) {
    if (api.currentId !== id && api.currentId != null) pager.latest(api.currentId)
    api.currentId = id
    if (id == null) return
    // 选择、创建和分叉共用这次消息加载，调用方可等待首屏，无需再请求一次。
    const messages = refreshMessages || api.msgHasOlder[id] == null ? api.fetchMessages(id) : undefined
    void api.fetchQueue(id)       // 刷新/重开后回填服务端排队消息
    void api.fetchDrafts(id)      // 暂存区（服务端持久化）
    void api.fetchJobs(id)        // 后台命令（输入框上方状态条）
    void api.fetchSessionDetail(id, 'select') // 上下文用量、审批和任务清单
    void api.markViewed(id)         // 打开即已查看（完成后未查看的分组排序依据）
    await messages
  },
  async fetchSessionDetail(id: number, mode: DetailMode = 'check') {
    const seq = nextApprovalSeq(id)
    const todos = api.todos[id]
    try {
      const d = await getQuiet<any>(`/api/opsagent/sessions/${id}`)
      // 请求发出后若有审批帧或更新的详情请求，迟到的快照不能复活旧卡。
      if (approvalSeq[id] === seq) setApproval(id, d?.activeApproval)
      if (d?.latestRun) acceptRun(d.latestRun)
      // 上下文用量单独存 map：列表刷新整表替换 sessions 时不会被抹掉
      if (d && d.contextLimit > 0) {
        api.context[id] = { tokens: d.contextTokens || 0, limit: d.contextLimit }
      }
      if (api.todos[id] === todos && Array.isArray(d?.todos)) api.todos[id] = d.todos
      const s = api.sessions.find(x => x.id === id)
      if (s && d?.status) {
        const terminal = ['idle', 'interrupted', 'error'].includes(d.status)
        const changed = s.status !== d.status
        s.status = d.status
        s.error = d.error || ''
        if (d.reasoningEffort) s.reasoningEffort = d.reasoningEffort
        if (d.updatedAt) s.updatedAt = d.updatedAt
        // 单独检查详情时用终态补齐漏帧；重连已经并行同步列表和消息，不再触发第二轮。
        if (mode !== 'resync' && changed && terminal) {
          scheduleSessionsRefresh()
          await api.fetchMessages(id)
        }
      }
    } catch { /* 保留现有详情 */ }
    // 详情已带清单。仅在选中会话时，详情失败或未提供清单且期间没有 WS 更新才单独补拉。
    if (mode === 'select' && api.currentId === id && api.todos[id] === todos) await api.fetchTodos(id)
  },
  async uploadAttachment(file: File): Promise<OpsAttachment> {
    const r = await upload('/api/opsagent/attachments', file, 'file', { timeout: 0, silent: true })
    if (!r?.attachment) throw new Error(t('opsagent.attach.badResponse'))
    return r.attachment
  },
  async newSession(message: string, hostId?: number, defenseMode?: OpsMode, attachmentIds?: number[], reasoningEffort?: string, references?: OpsRef[]) {
    const r = await post<any>('/api/opsagent/sessions', {
      message, hostId: hostId || 0, defenseMode, reasoningEffort: reasoningEffort || '', attachmentIds: attachmentIds || [], references: references || [],
    })
    await api.fetchSessions()
    api.todos[r.session.id] = []
    await api.selectSession(r.session.id, true)
    return r
  },
  async sendMessage(id: number, message: string, attachmentIds?: number[], references?: OpsRef[]) {
    // silent：由调用方统一提示（会话刚好开始运行时自动改走排队，不必先弹一条报错）
    await post(`/api/opsagent/sessions/${id}/messages`, { message, attachmentIds: attachmentIds || [], references: references || [] }, { silent: true })
    // 只补新增行：整页回补（afterId=0）要重下最近 200 条（含工具结果/引用快照，可能数 MB），
    // 慢链路下会把发送按钮的转圈拖到十几秒，而新消息早已由 WS message 帧落地。
    await api.fetchMessages(id, latestMessageId(id))
  },
  /** 排队发送：会话运行中也不打断当前任务，消息持久化在服务端，当前任务结束后由后端逐条发送。 */
  async enqueueMessage(id: number, message: string, attachmentIds?: number[], references?: OpsRef[]) {
    await post(`/api/opsagent/sessions/${id}/messages`, { message, mode: 'queue', attachmentIds: attachmentIds || [], references: references || [] }, { silent: true })
    // 入队不产生消息行（出队时才转成 user 消息），无需回补消息；排队表的变更由 WS queue 帧
    // 在 HTTP 响应之前就推送到了，这里只做一次轻量兜底（WS 断连时补齐），且不阻塞发送完成。
    void api.fetchQueue(id)
  },
  /** 立即发送：运行中打断当前一轮，消息优先下发（当前工具调用完成后生效）。 */
  async interruptSend(id: number, message: string, attachmentIds?: number[], references?: OpsRef[]) {
    const r = await post<{ interrupted?: boolean }>(`/api/opsagent/sessions/${id}/messages`, { message, mode: 'interrupt', attachmentIds: attachmentIds || [], references: references || [] }, { silent: true })
    await Promise.all([api.fetchMessages(id, latestMessageId(id)), api.fetchQueue(id)])
    return r
  },
  /** 某条排队消息改为立即发送（运行中会打断当前任务）。 */
  async promoteQueued(id: number, itemId: number) {
    const r = await post<{ interrupted?: boolean }>(`/api/opsagent/sessions/${id}/queue/${itemId}/promote`, {}, { silent: true })
    await Promise.all([api.fetchQueue(id), api.fetchMessages(id, latestMessageId(id))])
    return r
  },
  async removeQueued(id: number, itemId: number) {
    await del(`/api/opsagent/sessions/${id}/queue/${itemId}`, { silent: true })
    await api.fetchQueue(id)
  },
  /**
   * 把排队消息收回输入框（编辑）：后端同一事务里删掉排队项、把当前输入框内容存进暂存，
   * 所以不会覆盖丢掉已经在写的内容。
   */
  async recallQueued(id: number, itemId: number, stash?: OpsComposerStash) {
    const r = await post<{ item: OpsQueueItem; stashed?: OpsDraft }>(`/api/opsagent/sessions/${id}/queue/${itemId}/recall`, stashBody(stash), { silent: true })
    await Promise.all([api.fetchQueue(id), api.fetchDrafts(id)])
    return r
  },
  /** 把输入框内容存进服务端暂存区（换电脑也能看到、点回输入框继续编辑）。 */
  async saveDraft(id: number, stash: OpsComposerStash) {
    const r = await post<{ draft: OpsDraft }>(`/api/opsagent/sessions/${id}/drafts`, stashBody(stash), { silent: true })
    await api.fetchDrafts(id)
    return r.draft
  },
  async deleteDraft(id: number, draftId: number) {
    await del(`/api/opsagent/sessions/${id}/drafts/${draftId}`, { silent: true })
    await api.fetchDrafts(id)
  },
  /** 点回暂存：删除这条暂存并带回内容；输入框里已有的内容由后端先存进暂存区。 */
  async restoreDraft(id: number, draftId: number, stash?: OpsComposerStash) {
    const r = await post<{ draft: OpsDraft; stashed?: OpsDraft }>(`/api/opsagent/sessions/${id}/drafts/${draftId}/restore`, stashBody(stash), { silent: true })
    await api.fetchDrafts(id)
    return r
  },
  async setSessionMode(id: number, mode: OpsMode) {
    await put(`/api/opsagent/sessions/${id}/mode`, { defenseMode: mode })
    const s = api.sessions.find(x => x.id === id)
    if (s) s.defenseMode = mode
  },
  /** 切换会话思考强度；后端会解析回落并返回实际生效值。 */
  async setSessionEffort(id: number, effort: string) {
    const r = await put<{ reasoningEffort: string }>(`/api/opsagent/sessions/${id}/effort`, { reasoningEffort: effort })
    const applied = r.reasoningEffort || effort
    const s = api.sessions.find(x => x.id === id)
    if (s) s.reasoningEffort = applied
    return applied
  },
  lastRuns: {} as Record<number, OpsRun>,
  approvals: {} as Record<number, OpsApproval | null>,
  async confirm({ sessionId, callId, messageId }: OpsApproval, approve: boolean, feedback?: string) {
    // 身份在点击时已固定。即使 WS 已送来下一张卡，整个操作也只 POST 这一次。
    try {
      await post(`/api/opsagent/sessions/${sessionId}/confirm`, { callId, messageId, approve, feedback }, { silent: true })
    } finally {
      // 网络错误时不能猜测是否已执行；撤下本卡，只用 GET 校准，不清除已经到达的新卡。
      const current = api.approvals[sessionId]
      if (current?.messageId === messageId && current.callId === callId) api.approvals[sessionId] = null
      void api.fetchSessionDetail(sessionId)
    }
  },
  /** ask_user 回答：submit=accept（answers 按问题文本键控）；skip=decline。 */
  async answerAsk(id: number, callId: string, action: 'accept' | 'decline', answers: Record<string, string>) {
    await post(`/api/opsagent/sessions/${id}/ask`, { callId, action, answers: answers || {} })
    await api.fetchMessages(id)
    // WS 断连时状态帧可能丢：主动校准一次，避免待处理状态把输入框一直锁成排队
    void api.fetchSessionDetail(id)
  },
  async stop(id: number) {
    await post(`/api/opsagent/sessions/${id}/stop`, {})
  },
  /**
   * 回退到指定消息：后端截断其后的消息，并生成一份「之后写了/编辑了哪些文件」的 md 清单。
   * 本地直接按 messageId 截断，避免等 WS 帧期间界面还显示已删除的消息；
   * 清单行可能已由 WS message 帧先到，这里按 id 合并而不是盲目追加（否则会重复）。
   */
  async rewind(id: number, messageId: number) {
    const r = await post<{ ok: boolean; result: OpsRewindResult }>(`/api/opsagent/sessions/${id}/rewind`, { messageId })
    const result = r.result
    pager.rewind(id, messageId)
    pager.upsert(id, result.note)
    api.queues[id] = []
    api.todos[id] = []
    const s = api.sessions.find(x => x.id === id)
    if (s) {
      s.status = 'idle'
      s.error = ''
      if (result.session?.viewedAt) s.viewedAt = result.session.viewedAt
    }
    return result
  },
  /** 分叉：以该消息为切点复制历史到新会话，返回新会话并切换过去。 */
  async fork(id: number, messageId: number, title?: string) {
    const r = await post<{ ok: boolean; session: OpsSession }>(`/api/opsagent/sessions/${id}/fork`, { messageId, title })
    await api.fetchSessions()
    api.todos[r.session.id] = []
    await api.selectSession(r.session.id, true)
    return r.session
  },
  async removeSession(id: number) {
    await del(`/api/opsagent/sessions/${id}`)
    pager.remove(id)
    delete api.todos[id]
    delete api.queues[id]
    delete api.drafts[id]
    delete api.jobs[id]
    delete api.context[id]
    delete api.lastRuns[id]
    delete api.approvals[id]
    delete approvalSeq[id]
    if (api.currentId === id) api.currentId = null
    await api.fetchSessions()
  },
  async loadSettings() {
    api.settings = await get<OpsAgentSettings>('/api/opsagent/config')
  },
  async saveSettings(s: Record<string, any>) {
    await put('/api/opsagent/config', s)
    await api.loadSettings()
  },
  async useLLMProvider(id: string) {
    await post('/api/opsagent/config/llm/use', { id })
    await api.loadSettings()
  },
  async testLLMProvider(payload: { id?: string; baseURL?: string; apiKey?: string; model?: string }): Promise<{ ok: boolean; error?: string }> {
    return post('/api/opsagent/config/llm/test', payload)
  },
  async loadMemories(query = '') {
    api.memories = await get<OpsMemory[]>(`/api/opsagent/memories?query=${encodeURIComponent(query)}`)
  },
  async deleteMemory(id: number) {
    await del(`/api/opsagent/memories/${id}`)
    api.memories = api.memories.filter(m => m.id !== id)
  },
  async loadKnowledge(query = '') {
    api.knowledge = await get<OpsKnowledge[]>(`/api/opsagent/kb?query=${encodeURIComponent(query)}`)
  },
  async saveKnowledge(k: Partial<OpsKnowledge>) {
    await post('/api/opsagent/kb', k)
    await api.loadKnowledge()
  },
  async deleteKnowledge(id: number) {
    await del(`/api/opsagent/kb/${id}`)
    api.knowledge = api.knowledge.filter(k => k.id !== id)
  },
  async loadInspects() {
    const r = await get<any>('/api/opsagent/inspects')
    api.inspects = r.list || []
    api.inspectCatalog = r.catalog || []
  },
  async saveInspect(t: InspectTask) {
    await post('/api/opsagent/inspects', t)
    await api.loadInspects()
  },
  async deleteInspect(id: string) {
    await del(`/api/opsagent/inspects/${id}`)
    api.inspects = api.inspects.filter(t => t.id !== id)
  },
  async runInspect(id: string) {
    await post(`/api/opsagent/inspects/${id}/run`, {})
    await Promise.all([api.loadInspects(), api.fetchSessions()])
  },
  async loadExtMCP() {
    api.extmcp = await getQuiet<ExtMCPView>('/api/opsagent/extmcp')
  },
  async saveExtMCP(servers: ExtMCPServerDraft[], allowStdio?: boolean) {
    const r = await put<any>('/api/opsagent/extmcp', { version: 1, servers, allowStdio: allowStdio ?? api.extmcp?.allowStdio ?? false })
    api.extmcp = { servers: r.servers || [], allowStdio: !!r.allowStdio }
  },
  async importExtMCP(json: string, overwrite = false, allowPrivate = false) {
    const r = await post<any>('/api/opsagent/extmcp/import', { json, overwrite, allowPrivate }, { timeout: 60000 })
    api.extmcp = { servers: r.servers || [], allowStdio: !!r.allowStdio }
    return r.result as ExtMCPImportResult
  },
  async testExtMCP(draft: ExtMCPServerDraft) {
    return await post<ExtMCPTestResult>('/api/opsagent/extmcp/test', draft, { timeout: 30000 })
  },
  async syncExtMCP(id: string) {
    const r = await post<any>(`/api/opsagent/extmcp/${encodeURIComponent(id)}/sync`, {}, { timeout: 30000, silent: true })
    await api.loadExtMCP()
    return r
  },
  async deleteExtMCP(id: string) {
    await del(`/api/opsagent/extmcp/${encodeURIComponent(id)}`)
    await api.loadExtMCP()
  },

  /**
   * WS 帧（后端主题 opsagent）：message / delta / status / session / context / mode。
   * message = 整行 upsert（流式定稿也走这里，整行替换）；delta = 流式增量追加。
   */
  onWsFrame(frame: any) {
    if (!frame || !frame.type) return
    if (frame.type === 'run' && frame.run) { acceptRun(frame.run); return }
    if (frame.type === 'approval' && frame.sessionId != null) {
      nextApprovalSeq(frame.sessionId)
      setApproval(frame.sessionId, frame.activeApproval)
    } else if (frame.type === 'message' && frame.sessionId != null && frame.message) {
      pager.upsert(frame.sessionId, frame.message)
    } else if (frame.type === 'delta' && frame.sessionId != null && frame.messageId != null) {
      // 流式增量（path: content | reasoning）：按 messageId 追加；行缺失（如重连丢帧）时
      // 先补占位行再拉一次全量修复，之后的增量继续在本地追加
      const sid: number = frame.sessionId
      let row = pager.live(sid).find(m => m.id === frame.messageId)
      if (row) {
        pager.touch(sid, frame.messageId)
      } else {
        row = {
          id: frame.messageId, sessionId: sid, role: 'assistant', content: '',
          meta: '{"streaming":true}', createdAt: new Date().toISOString(),
        }
        pager.upsert(sid, row)
        if (!missingFetch.has(sid)) {
          missingFetch.add(sid)
          void api.fetchMessages(sid).catch(() => { /* 后续定稿帧或重连会补齐 */ }).finally(() => missingFetch.delete(sid))
        }
      }
      if (frame.path === 'reasoning') row.reasoning = (row.reasoning || '') + (frame.append || '')
      else row.content += frame.append || ''
    } else if (frame.type === 'read-all' && frame.viewedAt) {
      // 其他标签页执行了「全部标记已读」：同步回写本地，避免未读角标/分组不一致。
      for (const s of api.sessions) s.viewedAt = frame.viewedAt
      scheduleSessionsRefresh()
    } else if (frame.type === 'rewind' && frame.sessionId != null) {
      // 回退帧：其他标签页/其他客户端也要本地截断（消息已从库里删掉，只补帧会残留旧消息）。
      // 清单行随后由 type=message 帧补齐，这里只做截断。
      const sid: number = frame.sessionId
      const cut: number = Number(frame.messageId) || 0
      pager.rewind(sid, cut)
      api.queues[sid] = []
      api.todos[sid] = []
    } else if (frame.type === 'queue' && frame.sessionId != null) {
      // 排队变更（入队/出队/删除/提升）：服务端为准整表替换，刷新/后台期间也不会错位
      api.queues[frame.sessionId] = Array.isArray(frame.items) ? frame.items : []
    } else if (frame.type === 'drafts' && frame.sessionId != null) {
      // 暂存区变更（暂存/恢复/删除）：另一台电脑上的操作也会实时同步过来
      api.drafts[frame.sessionId] = Array.isArray(frame.items) ? frame.items : []
    } else if (frame.type === 'todo' && frame.sessionId != null) {
      api.todos[frame.sessionId] = Array.isArray(frame.todos) ? frame.todos : []
    } else if (frame.type === 'jobs' && frame.sessionId != null) {
      // 后台任务变化（转后台/完成/终止）：服务端为准整表替换，运行中优先排序。
      api.jobs[frame.sessionId] = Array.isArray(frame.items) ? frame.items : []
    } else if (frame.type === 'status' && frame.sessionId != null) {
      const s = api.sessions.find(x => x.id === frame.sessionId)
      if (s) { s.status = frame.status; s.error = frame.error || '' }
      // 正在查看的会话跑完 → 顺手标记已查看，避免落进「完成未查看」组
      if (api.currentId === frame.sessionId && ['idle', 'interrupted', 'error'].includes(frame.status)) {
        void api.markViewed(frame.sessionId)
        void api.fetchJobs(frame.sessionId)
      }
      // 状态转移影响三组排序（进行中→完成等），防抖刷新列表保持分组正确
      scheduleSessionsRefresh()
      void api.fetchRunning()
    } else if (frame.type === 'mode' && frame.sessionId != null) {
      // 会话级防御模式切换（工作台操作后回帧；其他标签页同步）
      const s = api.sessions.find(x => x.id === frame.sessionId)
      if (s && frame.defenseMode) s.defenseMode = frame.defenseMode
    } else if (frame.type === 'effort' && frame.sessionId != null) {
      // 会话级思考强度切换（工作台操作后回帧；其他标签页同步）
      const s = api.sessions.find(x => x.id === frame.sessionId)
      if (s && frame.reasoningEffort) s.reasoningEffort = frame.reasoningEffort
    } else if (frame.type === 'context' && frame.sessionId != null) {
      // 每轮 LLM 调用后的上下文用量（估算 tokens / 配置窗口）。
      // 不能要求会话已在列表里：新会话首个 context 帧可能先于列表刷新到达，按 sessionId 存入 map 即可。
      const limit = Number(frame.limit) || 0
      if (limit > 0) api.context[frame.sessionId] = { tokens: Number(frame.tokens) || 0, limit }
    } else if (frame.type === 'session' && frame.session) {
      if (!api.sessionQuery && !api.sessions.some(x => x.id === frame.session.id)) {
        api.sessions = [frame.session, ...api.sessions] // 先头部插入保证即时可见，防抖刷新再校正分组
        api.sessionsTotal++
      }
      scheduleSessionsRefresh()
      void api.fetchRunning()
    }
  },
})

export function useOpsAgent(): OpsAgentAPI {
  return api
}

const pager = createMessagePager(api, (id, query) =>
  getQuiet<OpsMessage[]>(`/api/opsagent/sessions/${id}/messages?${query}`))

// 「加载更多」进行中标记（模块级并发守卫：触底滚动会连发多次调用）
let loadingMore = false

// delta 帧发现行缺失时防重复全量修复的会话集合（fetch 进行中标记）
const missingFetch = new Set<number>()

// 详情快照和 WS 共享每会话序号，避免跨请求覆盖；旧服务端及无身份帧一律不提供审批。
function acceptRun(run: OpsRun) {
  const prev = api.lastRuns[run.sessionId]
  if (!prev || run.id > prev.id || (run.id === prev.id && (prev.status === 'running' || Date.parse(run.updatedAt) > Date.parse(prev.updatedAt)))) api.lastRuns[run.sessionId] = run
}
const approvalSeq: Record<number, number> = {}
const nextApprovalSeq = (id: number) => (approvalSeq[id] = (approvalSeq[id] || 0) + 1)
function setApproval(id: number, card?: OpsApproval | null) {
  api.approvals[id] = card?.sessionId === id && Number.isSafeInteger(card.messageId) && card.messageId > 0 &&
    typeof card.callId === 'string' && !!card.callId.trim() && typeof card.toolName === 'string' && !!card.toolName &&
    typeof card.toolArgs === 'string' ? card : null
}

// 最近一条已加载消息 id（增量回补游标）：发送/确认/回答之后只会新增行，按它做增量即可；
// 取 0（会话没加载过）时仍走整页回补，行为与旧逻辑一致。
function latestMessageId(sessionID: number): number {
  const rows = pager.live(sessionID)
  return rows && rows.length ? rows[rows.length - 1].id : 0
}

// 会话状态/新增帧的防抖列表刷新：状态转移会改变三组排序，本地改 status 只是不重排，
// 统一重拉列表保持分组正确；limit 保持已加载条数，避免已点过「加载更多」的列表塌回第一页。
let sessionsRefreshTimer: ReturnType<typeof setTimeout> | null = null
function scheduleSessionsRefresh() {
  if (sessionsRefreshTimer) clearTimeout(sessionsRefreshTimer)
  sessionsRefreshTimer = setTimeout(() => {
    sessionsRefreshTimer = null
    void api.fetchSessions({ limit: Math.max(20, api.sessions.length) })
  }, 500)
}
