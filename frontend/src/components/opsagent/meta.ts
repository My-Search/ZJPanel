import type { OpsMessage, OpsAskQuestion, OpsSubAgentInfo, OpsJob } from '../../store/opsagent'
import { fmtShortClock } from '../../utils/format'

// 消息 meta/判定的共享工具（工作台与 opsagent 子组件共用）。
// meta 是 JSON 字符串：assistant→{toolCalls:[…],streaming?}；tool→{callId,pending?}；summary→{toId,count}

export function metaObj(m?: OpsMessage | null): Record<string, any> {
  if (!m?.meta) return {}
  try { return JSON.parse(m.meta) || {} } catch { return {} }
}

export interface ToolCallRef { id: string; name: string; arguments?: string }

export function toolCallsOf(m: OpsMessage): ToolCallRef[] {
  const v = metaObj(m).toolCalls
  return Array.isArray(v) ? v : []
}

/** 确认模式挂起中的工具行（等待人工放行）。 */
export function isPending(m: OpsMessage): boolean {
  return metaObj(m).pending === true
}

/** ask_user 提问数据（挂起时 questions；完成后带 answers/declined）。 */
export interface OpsAskMeta {
  questions: OpsAskQuestion[]
  answers?: Record<string, string>
  declined?: boolean
}
export function askOf(m?: OpsMessage | null): OpsAskMeta | null {
  const ask = metaObj(m).ask
  if (!ask || !Array.isArray(ask.questions) || !ask.questions.length) return null
  return ask as OpsAskMeta
}

/** subagent 工具进度信息。 */
export function subAgentOf(m?: OpsMessage | null): OpsSubAgentInfo | null {
  const sub = metaObj(m).subagent
  if (!sub || !sub.sessionId) return null
  return sub as OpsSubAgentInfo
}

/** host_exec 后台命令信息（转后台/完成时后端回写）。 */
export function jobOf(m?: OpsMessage | null): OpsJob | null {
  const job = metaObj(m).job
  if (!job || !job.id) return null
  return job as OpsJob
}

/** 后台任务系统提醒（本轮结束时仍有命令/子代理在运行，或系统自动等待/终止）。 */
export function isBackgroundNotice(m?: OpsMessage | null): boolean {
  return metaObj(m).backgroundNotice === true
}

/** 后台命令完成通知（命令结束时由 runner 在轮次边界插入）。 */
export function isCommandNotice(m?: OpsMessage | null): boolean {
  return metaObj(m).commandNotice === true
}

/** 流式进行中的助手行（后端 delta 帧持续追加，定稿后该标记消失）。 */
export function isStreaming(m: OpsMessage): boolean {
  return metaObj(m).streaming === true
}

/** 错误文本：meta error 标记或历史「⚠」前缀约定。 */
export function isErrText(m: OpsMessage): boolean {
  return metaObj(m).error === true || m.content.startsWith('⚠')
}

export function summaryCount(m: OpsMessage): number | string {
  const n = metaObj(m).count
  return typeof n === 'number' ? n : '?'
}

/** 摘要生成失败、只写了缺口占位的压缩行（原文仍在，可在下载会话里看到）。 */
export function isDegradedSummary(m: OpsMessage): boolean {
  return metaObj(m).degraded === true
}

/** 参数单行摘要（空白折叠 + 截断），用于卡片头部。 */
export function fmtArgs(a: string | undefined, max = 72): string {
  if (!a) return ''
  const s = a.replace(/\s+/g, ' ').trim()
  return s.length > max ? s.slice(0, max) + '…' : s
}

/** 参数美化（JSON 则缩进两格，否则原样）。 */
export function prettyArgs(a?: string): string {
  if (!a) return ''
  try { return JSON.stringify(JSON.parse(a), null, 2) } catch { return a }
}

/** 消息时间线紧凑时间（月-日 时:分，按面板时区）。 */
export const fmtTime = (t: string) => fmtShortClock(t)
