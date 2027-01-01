export const detectors: Record<number,string> = {
  910100: 'bad_method', 910110: 'traversal', 910120: 'sensitive_path', 910200: 'sqli',
  910210: 'xss', 910220: 'rce', 910230: 'lfi', 910240: 'webshell', 910250: 'rfi',
  910260: 'ssrf', 910270: 'xxe', 910280: 'ssti', 910290: 'nosql', 910300: 'protocol', 910310: 'upload',
  910320: 'ldap', 910330: 'xpath',
}
export const locations = ['query', 'form', 'json', 'xml', 'multipart', 'header', 'cookie', 'text']
export type DispositionMode = 'off' | 'observe' | 'block'
export interface Profile {
  parseMode: 'off' | 'observe' | 'block'
  bodyLimitMode?: DispositionMode
  timeoutMode?: DispositionMode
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
  inspection: 'off' | 'observe' | 'block'
  failOpen?: boolean
  budgetMS?: number
  scopeRate?: number
  maxConcurrent?: number
  maxPerIP?: number
  mimeTypes?: string[]
  ruleModes?: Record<number, DispositionMode>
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
export interface Exception { site: string; path: string; method: string; rule: number; arg: string; location: string; expires?: number }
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

export function defaultRuleMode(id: number): DispositionMode {
  return id === 910110 || id === 910120 || id === 910200 || id === 910210 || id === 910220 || id === 910230 || id === 910240 ? 'block' : 'observe'
}

export function profileRuleMode(p: Profile, id: number): DispositionMode {
  const mode = p.ruleModes?.[id]
  return mode === 'off' || mode === 'observe' || mode === 'block' ? mode : defaultRuleMode(id)
}

export function setRuleMode(p: Profile, id: number, mode: DispositionMode) {
  p.ruleModes = { ...(p.ruleModes || {}), [id]: mode }
}

function profileReferenced(config: Policy, profile: string, exceptSite = '') {
  return profile === config.default || Object.entries(config.sites).some(([site, name]) => site !== exceptSite && name === profile) || config.routes.some(route => route.profile === profile)
}

export function siteHasCustomPolicy(config: Policy, site: string) {
  const name = config.sites[site]
  return !!name && name !== config.default
}

export function effectiveSiteProfile(config: Policy, site: string): Profile {
  return config.profiles[config.sites[site] || config.default] || config.profiles[config.default]!
}

export function ensureSiteProfile(config: Policy, site: string): string {
  const current = config.sites[site]
  if (current && current !== config.default && !profileReferenced(config, current, site)) return current
  const source = config.profiles[current || config.default]
  if (!source) return config.default
  const stem = site.toLowerCase().replace(/[^a-z0-9]+/g, '_').replace(/^_+|_+$/g, '').slice(0, 32) || 'site'
  let name = `site_${stem}`.slice(0, 44)
  for (let n = 2; config.profiles[name]; n++) name = `site_${stem.slice(0, 38)}_${n}`.slice(0, 48)
  config.profiles[name] = JSON.parse(JSON.stringify(source))
  config.sites[site] = name
  return name
}

export function inheritSitePolicy(config: Policy, site: string) {
  const current = config.sites[site]
  delete config.sites[site]
  if (current?.startsWith('site_') && !profileReferenced(config, current)) delete config.profiles[current]
}

export function policyDraftIncomplete(config?: Policy): boolean {
  if (!config) return false
  const badRule = (r: AccessRule) => !r.name.trim() || (r.conditions || []).some(c => !c.pattern.trim() || (c.location !== 'text' && !c.name.trim()))
  const packs = config.packs || []
  if (Object.values(config.groups).some(g => !g.length)) return true
  if (config.rules.some(badRule)) return true
  if (packs.some(p => !p.name.trim() || !p.rules.length || p.rules.some(badRule))) return true
  if (new Set(packs.map(p => p.name)).size !== packs.length) return true
  for (const p of Object.values(config.profiles)) {
    if (p.riskThreshold && !p.riskAction) return true
    if (p.botMinSignals && !p.botAction) return true
    if (p.userRate && (!p.identityPeers || !p.userHeader)) return true
    if (p.botWindow !== undefined && p.botWindow > 0 && p.botWindow < 5) return true
  }
  return false
}

export function download(value: unknown, name: string) {
  const a = document.createElement('a')
  const csv = typeof value === 'string'
  const url = URL.createObjectURL(new Blob([csv ? value : JSON.stringify(value, null, 2)], { type: csv ? 'text/csv;charset=utf-8' : 'application/json' }))
  a.href = url
  a.download = name + (csv ? '.csv' : '.json')
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
