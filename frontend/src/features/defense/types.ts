// 主机防御分区的固定顺序：HostsPage 的「防御」下拉页签与 DefensePanel 共用这一份。
export const defenseSections = ['overview', 'honeypot', 'checks', 'events', 'ban', 'settings'] as const
export type DefenseSection = typeof defenseSections[number]

export const kinds = ['ssh', 'accounts', 'persistence', 'exposure', 'webshell', 'system', 'docker', 'software'] as const
export type Kind = typeof kinds[number]
export type Checks = Partial<Record<Kind, Check>>
export interface Coverage {
  roots: number; visited: number; checked: number; skipped: number; unreadable: number; cached: number
  truncated: boolean; running: boolean
}
export interface Finding {
  id?: string; name?: string; risk: string; value: string; advice?: string
  source?: string; expected?: string; access?: string; digest?: string; fix?: 'permissions' | 'quarantine'
}
export interface AuditResult {
  state: string; platform?: string; coverage?: Coverage; findings: Finding[]
}
export interface Check { checkedAt: string; ok: boolean; error?: string; result?: AuditResult }
export interface Run { id: number; checkedAt: string; state: string; error?: string }
export interface Recovery { id: string; kind: string; source: string; time: string; mode: string; target: string }
export interface Monitor { state: string; checked: number; failed: number; time: number }
export interface Health {
  status: string; receivedAt: string; enabled: boolean; revision: number; hash: string; persisted: boolean
  source: string; logStatus: string; lastRead: number; banStatus: string; files: Monitor; processes: Monitor
  backlog: number; lost: number; error?: string; scan?: Coverage; honeypot?: HoneypotStatus
}
export interface HoneypotPolicy {
  enabled: boolean; sshPort: number; httpDecoy: boolean; httpPort: number; autoBan: boolean
  banThreshold: number; banWindowSecs: number; banSeconds: number; maxPerIp: number
  takeoverSsh: boolean; unlockChain: string[]; chainTimeoutSecs: number; unlockSeconds: number
}
export interface HoneypotStatus {
  state: string; sshAddr?: string; httpAddr?: string; sshErr?: string; httpErr?: string
  activeConns: number; activeSessions: number; logins: number; commands: number; httpHits: number; bans: number; httpDecoyOn: boolean
  takeoverOn?: boolean; realSshRunning?: boolean; unlockActive?: boolean; unlockIp?: string; unlockUntil?: number
  chainProgress: number; chainTotal: number; chainIp?: string; chainExpiresAt?: number
}
export interface HoneypotOverview { status: HoneypotStatus; policy: HoneypotPolicy; version: number }
export interface Summary {
  health: Health; pending: { severity: string; total: number }[] | null
  task?: { kind: Kind; done: number; total: number }
  desired?: { hash: string; revision: number; source: string; loginAudit: boolean }
  honeypot?: HoneypotOverview
}
export interface Policy {
  enabled: boolean; files: boolean; processes: boolean; loginAudit: boolean; banPrivate: boolean
  ssh: { windowSecs: number; maxFails: number; banSeconds: number; autoBan: boolean; ladder: number[]; hours: number[]; trusted: string[] }
  exceptions: { ip: string; until: string }[]; whitelist: string[]; watch: string[]; webRoots: string[]; siteRoots?: string[]
  honeypot?: HoneypotPolicy
  revision?: number
}
export interface PolicyView {
  scope: string; source: string; version: number; inherit: boolean; template: Policy; effective: Policy; hash: string
  history?: { id: number; createdAt: string; inherit: boolean; value: Policy }[]
}
export interface DefenseEvent {
  id: number; hostId: number; time: string; receivedAt: string; kind: string; severity: string; state: string; count: number
  ip: string; country: string; user: string; method: string; path: string; process: string; action: string; evidence: string
}
export interface EventDetail {
  event: DefenseEvent; related: DefenseEvent[]; chain: boolean; first: string; last: string; hosts: number; occurrences: number
  history: { id: number; action: string; note: string; createdAt: string }[]
  web: { time: string; site: string; category: string; action: string; ruleId: string }[]
}

// 完整性和风险独立展示。即使只有部分证据，也不能藏起其中的高危项。
export function coverageState(check?: Check): string {
  if (!check) return 'unrun'
  if (!check.ok || check.error) return 'failed'
  const r = check.result
  if (!r?.findings?.length || r.coverage?.checked === 0) return 'unknown'
  if (r.coverage && (r.coverage.truncated || r.coverage.unreadable || r.coverage.skipped)) return 'partial'
  return r.state || 'unknown'
}
export function riskCount(check?: Check, risk?: string) {
  return check?.result?.findings?.filter(f => risk ? f.risk === risk : ['warn', 'critical'].includes(f.risk)).length ?? 0
}
export function policyState(summary?: Summary) {
  const h = summary?.health
  if (!h || !summary?.desired || !h.hash || ['stale', 'offline', 'unknown'].includes(h.status)) return 'unverified'
  if (!h.persisted || h.error) return 'notPersisted'
  return h.hash === summary.desired.hash && h.revision === summary.desired.revision ? 'verified' : 'mismatch'
}
export function validAddress(value: string) {
  // URL 的 IPv6 解析器支持压缩形式和内嵌 IPv4；拒绝主机名、端口、zone 和 IPv4 简写。
  if (value.includes(':') && /^[a-f\d:.]+$/i.test(value)) {
    try { return new URL(`http://[${value}]/`).hostname.startsWith('[') } catch { return false }
  }
  const parts = value.split('.')
  return parts.length === 4 && parts.every(p => /^(0|[1-9]\d{0,2})$/.test(p) && Number(p) <= 255)
}
