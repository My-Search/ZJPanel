export const sections = ['overview', 'sites', 'profiles', 'rules', 'cc', 'access', 'hits', 'reviews', 'settings'] as const
export type WafSection = typeof sections[number]

export interface Profile {
  mode: 'off' | 'observe' | 'block'
  level: number
  threshold: number
  bodyKB: number
  files: number
  fileKB: number
  extensions: string[]
  rate: number
  burst: number
  adaptive: boolean
  onLimit: string
  banSeconds: number
  bundle: string
}
export interface AccessRule {
  name: string; group: string; priority: number; site: string; prefix: string; method: string
  ipGroup: string; country: string; asn: number; hours: number[]; agent: string; client: string; action: string; disabled: boolean
}
export interface Exception { site: string; path: string; method: string; rule: number; arg: string }
export interface Policy {
  default: string
  profiles: Record<string, Profile>
  sites: Record<string, string>
  routes: { site: string; prefix: string; method: string; profile: string }[]
  exceptions: Exception[]
  rules: AccessRule[]
  groups: Record<string, string[]>
  days: number
}
export interface EdgeHealth {
  revision: number; running: number; configured: boolean; ready: boolean; active: boolean
  worker: { online: boolean; queue: number; errors: number; writeFailed: boolean; lastMicros: number }
}
export interface EdgeView extends EdgeHealth {
  config: Policy
  bundled: string; bundles: string[]; history: { id: number; createdAt: string }[]
  sites: { domain: string; enabled: boolean; maintenance: boolean }[]
}
export interface EdgeEvent {
  id: string; site: string; ip: string; time: string; path: string; method: string; param: string
  ruleIds: string; rule: number; profile: string; revision: number; review: string; score: number
  custom: string; outcome: string; reason: string; status: number; banUntil: string
}
export const edgeURL = '/api/waf/edge'

export function download(value: unknown, name: string) {
  const a = document.createElement('a')
  const url = URL.createObjectURL(new Blob([JSON.stringify(value, null, 2)], { type: 'application/json' }))
  a.href = url
  a.download = name + '.json'
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
