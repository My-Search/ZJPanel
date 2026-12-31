export type Access = { mode: '' | 'sources' | 'internal'; sources: string }
export type Settings = { ssh: Access; panel: Access; manualConfirm: boolean; checkSiteId: number }
export type Rule = {
  id?: number; protocol: string; portSpec: string; sourceCidr: string
  comment: string; enabled: boolean; order?: number
}
export type Policy = { enabled: boolean; confirmTimeoutSec: number; settings: Settings }
export type Bundle = { policy: Policy; rules: Rule[] }
export type Version = Bundle & { revision: number; status: string }
export type Bound = Partial<Record<'tcp' | 'udp', number[] | null>>
export type Effective = {
  revision: number; enabled: boolean; settings: Settings; sshPorts: number[] | null; panelPort: number
  rules: Rule[] | null; hits: Record<number, { packets: number; bytes: number }>
}

export function defaults(): Settings {
  return { ssh: { mode: '', sources: '' }, panel: { mode: '', sources: '' }, manualConfirm: false, checkSiteId: 0 }
}

export function copyBundle(policy: Policy, rules: Rule[]): Bundle {
  const { enabled, confirmTimeoutSec, settings = defaults() } = policy
  return {
    policy: { enabled, confirmTimeoutSec, settings: { ...settings, ssh: { ...settings.ssh }, panel: { ...settings.panel } } },
    rules: rules.map(r => ({ ...r })),
  }
}

export const protocols = (p: string): ('tcp' | 'udp')[] => p === 'both' ? ['tcp', 'udp'] : p === 'udp' ? ['udp'] : ['tcp']
export const protoLabel = (p: string) => protocols(p).join('+').toUpperCase()
export function matchesPort(spec: string, p: number) {
  if (!spec) return true
  const [lo, hi = lo] = spec.split('-').map(Number)
  return lo != null && hi != null && p >= lo && p <= hi
}

// 只解析转发模块生成的匹配条件。nft 可能省略可由 saddr/daddr 推导的 nfproto；
// 不认识的表达式交给界面原样显示，不能把目的地址误当成来源限制。
export function forwardAllow(line: string) {
  const match = line.match(/^(?:meta nfproto (ipv[46]) )?(?:(ip6?) daddr (\S+) )?(?:(ip6?) saddr (\{ [^}]+ \}|[\da-fA-F:./-]+) )?(tcp|udp) dport (\d+) accept$/)
  if (!match) return null
  const [, family, dstType, destination, srcType, source, protocol, port] = match
  const inferred = dstType || srcType
  return {
    family: family ? family.replace('ipv', 'IPv') : inferred ? (inferred === 'ip' ? 'IPv4' : 'IPv6') : '',
    destination, source, protocol: protocol!, port: port!,
  }
}

// 管理入口的自定义判定在普通白名单之前结束。保留原规则序号以关联命中数，
// 只裁掉受限的 TCP 端口，不能把同端口的 UDP 也从有效清单里删除。
export function effectiveRules(e: Effective) {
  const restricted = new Set<number>()
  if (e.settings.ssh.mode) for (const port of e.sshPorts || []) restricted.add(port)
  if (e.panelPort && e.settings.panel.mode) restricted.add(e.panelPort)
  return (e.rules || []).flatMap((r, index) => {
    if (!e.enabled || !r.enabled) return []
    const excluded = r.protocol === 'udp' ? [] : [...restricted].filter(p => matchesPort(r.portSpec, p))
    const [lo, hi = lo] = r.portSpec.split('-').map(Number)
    const noTCP = !!r.portSpec && lo != null && hi != null && excluded.length === hi - lo + 1
    if (noTCP && r.protocol === 'tcp') return []
    return [{ ...r, protocol: noTCP ? 'udp' : r.protocol, excluded: noTCP ? [] : excluded, hits: e.hits[index] }]
  })
}

export function accessChanged(a: Settings, b: Settings) {
  return (['ssh', 'panel'] as const).some(k => a[k].mode !== b[k].mode || a[k].sources !== b[k].sources)
}

// 按内容做多重集差异。每次保存都会重建数据库行，不能使用 id 或排序号比较。
function key(r: Rule) {
  const sources = r.sourceCidr.split(/[,;\s]+/).filter(Boolean).sort()
  return JSON.stringify([r.protocol, r.portSpec, sources, r.enabled, r.comment])
}
export function subtractRules(a: Rule[], b: Rule[]) {
  const remaining = new Map<string, number>()
  for (const r of b) remaining.set(key(r), (remaining.get(key(r)) || 0) + 1)
  return a.filter(r => {
    const k = key(r)
    const n = remaining.get(k) || 0
    if (!n) return true
    remaining.set(k, n - 1)
    return false
  })
}

// 只列出策略改变的本机绑定端口。独立转发、DNAT、系统规则不在此处推测可达性。
export function affectedBindings(before: Bundle, after: Bundle, bound: Bound, ssh: number[], panel: number, applied?: Effective | null) {
  const changes: string[] = []
  const previous: { policy: Pick<Policy, 'enabled' | 'settings'>; rules: Rule[] } =
    applied ? { policy: applied, rules: applied.rules || [] } : before
  for (const proto of ['tcp', 'udp'] as const) {
    for (const port of bound[proto] || []) {
      const scope = ({ policy, rules }: typeof previous, sshPorts: number[], panelPort: number) => {
        if (!policy.enabled) return '*'
        const management = proto === 'tcp' && (port === panelPort ? policy.settings.panel : sshPorts.includes(port) && policy.settings.ssh)
        if (management) return !management.mode ? '*' : management.mode === 'internal' ? '' : management.sources
        const sources = rules.filter(r => r.enabled && protocols(r.protocol).includes(proto) && matchesPort(r.portSpec, port))
          .map(r => r.sourceCidr)
        return sources.includes('') ? '*' : [...new Set(sources)].sort().join(';')
      }
      if (scope(previous, applied?.sshPorts ?? ssh, applied?.panelPort ?? panel) !== scope(after, ssh, panel)) {
        changes.push(`${proto.toUpperCase()} ${port}`)
      }
    }
  }
  return changes
}
