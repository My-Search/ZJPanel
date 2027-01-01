export const detectors: Record<number,string> = {
  910100: 'bad_method', 910110: 'traversal', 910120: 'sensitive_path', 910200: 'sqli',
  910210: 'xss', 910220: 'rce', 910230: 'lfi', 910240: 'webshell', 910250: 'rfi',
  910260: 'ssrf', 910270: 'xxe', 910280: 'ssti', 910290: 'nosql', 910300: 'protocol', 910310: 'upload',
  910320: 'ldap', 910330: 'xpath',
}
export const locations = ['query', 'form', 'json', 'xml', 'multipart', 'header', 'cookie', 'text']
export interface Profile {
  parseMode?: '' | 'off' | 'observe' | 'block'
  riskThreshold?: number
  riskAction?: '' | 'log' | 'deny' | 'challenge' | 'captcha'
  botAction?: '' | 'log' | 'deny' | 'challenge' | 'captcha'
  trustedCrawlers?: string
  reputation?: string
  sessionCookie?: string
  botMinSignals?: number
  botWindow?: number
  botVelocity?: number
  botProbes?: number
  botSessions?: number
  userRate?: number
  userHeader?: string
  identityPeers?: string
  responseHeaders?: boolean
  responseKB?: number
  responseMIME?: string[]
  inspection?: 'off' | 'observe' | 'block'
  failOpen?: boolean
  budgetMS?: number
  scopeRate?: number
  maxConcurrent?: number
  maxPerIP?: number
  mimeTypes?: string[]
  ruleModes?: Record<number, 'off' | 'observe'>
  mode: 'off' | 'observe' | 'block'
  bodyKB: number
  files: number
  fileKB: number
  extensions: string[]
  rate: number
  burst: number
  adaptive: boolean
  onLimit: string
  banSeconds: number
}
export interface AccessRule {
  conditions?: { location: string; name: string; pattern: string }[]
  name: string; group: string; priority: number; site: string; prefix: string; method: string
  ipGroup: string; country: string; asn: number; hours: number[]; agent: string; client: string; action: string; expires?: number; disabled: boolean
}
export interface RulePack { name: string; version: number; disabled?: boolean; rules: AccessRule[] }
export interface PackInfo { name: string; versions: number[]; latest: number }
export function accessRule(overrides: Partial<AccessRule> = {}): AccessRule {
  return { name: '', group: '', priority: 100, site: '', prefix: '', method: '', ipGroup: '', country: '', asn: 0, hours: [], agent: '', client: '', action: 'log', disabled: false, conditions: [], ...overrides }
}
export interface Exception { site: string; path: string; method: string; rule: number; arg: string; location?: string; expires?: number }
export interface Policy {
  default: string
  profiles: Record<string, Profile>
  sites: Record<string, string>
  routes: { site: string; prefix: string; method: string; profile: string }[]
  exceptions: Exception[]
  rules: AccessRule[]
  packs?: RulePack[]
  groups: Record<string, string[]>
}
export interface RuleStat { revision: number; name: string; checks: number; matches: number; nanos: number }
export interface EdgeHealth {
  revision: number; running: number; configured: boolean; ready: boolean; active: boolean
  worker: {
    online: boolean; queue: number; errors: number; writeFailed: boolean; lastMicros: number; samples: number; p95: number; p99: number; bodyBytes: number; overloads: number
    qps: number; allowPercent: number; timeoutPercent: number; cpu: number; rss: number
    droppedEvents: number; droppedReceipts: number; missedResponses: number; responses: number; truncated: number
    loaded?: number[]; rules?: RuleStat[]
  }
}
export interface Coverage extends EdgeHealth {
  logSamples: number; proxySamples: number; unconfirmed: number; sampleError: boolean
  sites: {
    domain: string; enabled: boolean; maintenance: boolean; mode: string; inspection: string; routes: number; include: string
    http: number; https: number; http2: number; skipped: number; bodies: number; last: number
    inspected: number; http2Inspected: number; rewritten: number
  }[]
}
export interface EdgeView extends EdgeHealth {
  config: Policy
  history: { id: number; createdAt: string }[]
  sites: { domain: string; enabled: boolean; maintenance: boolean }[]
}
export interface EdgeEvent {
  phase?: string; pack?: string; packVersion?: number; signals?: string[]
  requestId?: string; action?: string; confidence?: string; severity?: string; latencyUS?: number; mode?: string; location?: string; partial?: boolean
  evidence?: { rule: number; location: string; param?: string; weak?: boolean; observe?: boolean }[]
  id: string; site: string; ip: string; time: string; path: string; method: string; param: string
  ruleIds: string; rule: number; profile: string; revision: number; review: string
  custom: string; outcome: string; reason: string; status: number; banUntil: string
}
export function customRule(event: EdgeEvent) {
  return event.pack ? `${event.pack}@${event.packVersion}/${event.custom}` : event.custom
}

export const edgeURL = '/api/waf/edge'

export function download(value: unknown, name: string) {
  const a = document.createElement('a')
  const csv = typeof value === 'string'
  const url = URL.createObjectURL(new Blob([csv ? value : JSON.stringify(value, null, 2)], { type: csv ? 'text/csv;charset=utf-8' : 'application/json' }))
  a.href = url
  a.download = name + (csv ? '.csv' : '.json')
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
