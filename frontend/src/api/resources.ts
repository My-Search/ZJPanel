import { get, getQuiet, post } from './index'
import type { ContainerStat, HostFields, HostMetrics, PanelMetrics, ProbeInfo, ProjectInfo, SecurityOverview, SiteFields } from './generated'

// Go 结构由生成器维护。列表路由另外拼装的状态、重命名字段和可空结果在边界收口。
export interface Host extends Omit<HostFields, 'agentLastSeen' | 'agentCaps'> {
  lastSeen: HostFields['agentLastSeen']
  caps: HostFields['agentCaps']
  online: boolean
  defenseStatus: string
  browserReachable: boolean
  outdated: boolean
  panelVersion: string
}
export interface Site extends SiteFields {
  disabled: boolean
  enabled?: boolean
  maintenanceFile?: boolean
  maintenanceHtml?: string
  checkEnabled: boolean
  checkIntervalSec: number
  // 进程重启时，数据库回放的探测摘要不一定有证书天数、时间与开关。
  check?: Partial<ProbeInfo>
}
export interface DockerPort { ip: string; publicPort: number; privatePort: number; type: string }
export interface Container {
  id: string
  name: string
  names: string[] | null
  image: string
  state: string
  status: string
  created: number
  ports: DockerPort[]
  labels: Record<string, string> | null
}
export type ContainerAction = 'start' | 'stop' | 'restart' | 'remove'
export interface DockerImage { id: string; shortId: string; tags: string[] | null; size: number; created: number }
export interface DockerNetwork { id: string; name: string; driver: string; scope: string }
export interface DockerVolume { name: string; driver: string; mountpoint: string }

const list = async <T>(path: string, quiet: boolean) => {
  const rows = await (quiet ? getQuiet<T[] | null>(path) : get<T[] | null>(path))
  // Go 的 nil 切片为 null；非数组（例如网关返回的登录页）不是空清单。
  if (rows === null) return []
  if (!Array.isArray(rows)) throw new TypeError(path)
  return rows
}
export const siteApi = { list: (quiet = false) => list<Site>('/api/sites', quiet) }
export const hostApi = {
  list: (quiet = false) => list<Host>('/api/hosts', quiet),
  metrics: (id: number) => getQuiet<{ metrics: HostMetrics | null; online: boolean }>(`/api/hosts/${id}/metrics`),
}
export const panelApi = {
  metrics: () => getQuiet<PanelMetrics>('/api/metrics/current'),
  nginx: () => getQuiet<{ running: boolean }>('/api/nginx/status'),
  security: () => getQuiet<SecurityOverview>('/api/security/overview'),
}
export const appApi = {
  projects: (quiet = false) => list<ProjectInfo>('/api/compose/scan', quiet),
  containers: (quiet = false) => list<Container>('/api/docker/containers', quiet),
  info: () => getQuiet<{ name: string }>('/api/docker/info'),
  images: () => list<DockerImage>('/api/docker/images', true),
  networks: () => list<DockerNetwork>('/api/docker/networks', true),
  volumes: () => list<DockerVolume>('/api/docker/volumes', true),
  stats: () => list<ContainerStat>('/api/docker/containers/stats', true),
  stream(mode: 'logs' | 'exec', id: string) {
    const proto = location.protocol === 'https:' ? 'wss' : 'ws'
    const ws = new WebSocket(`${proto}://${location.host}/api/ws/docker/${mode}/${encodeURIComponent(id)}`)
    ws.binaryType = 'arraybuffer'
    return ws
  },
  action: (id: string, action: ContainerAction) =>
    post<{ ok: boolean; error?: string }>(`/api/docker/containers/${id}/action`, { action }),
}
