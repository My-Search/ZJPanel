// 由 go run ./cmd/uitypes 生成，禁止手改。

export interface CertRun {
  id: number
  taskId: number
  status: string
  log: string
  startedAt: string
  finishedAt: string | null
  certInfoId: number | null
}

export interface CheckPoint {
  at: string
  status: string
  code: number
  latencyMs: number
  certDays: number
  errorType?: string
  total: number
  online: number
}

export interface Disk {
  device: string
  mount: string
  total: number
  used: number
  usedPct: number
}

export interface PanelMetrics {
  time: string
  cpu: number
  memUsed: number
  memTotal: number
  memPct: number
  swapUsed: number
  swapTotal: number
  load1: number
  load5: number
  load15: number
  netIn: number
  netOut: number
  netRateIn: number
  netRateOut: number
  disks: Array<Disk> | null
  uptime: number
  os: string
  hostname: string
}

export interface HostPort {
  proto: string
  addr: string
  port: number
  process?: string
}

export interface HostMetrics {
  t: string
  load1: number
  load5: number
  load15: number
  memTotal: number
  memAvailable: number
  diskTotal: number
  diskUsed: number
  uptime: number
  conns: number
  sshSessions: number
  cpu: number
  netIn: number
  netOut: number
  ports: Array<HostPort> | null
}

export interface HostFields {
  id: number
  name: string
  host: string
  port: number
  username: string
  authType: string
  group: string
  tags: string
  local: boolean
  agentStatus: string
  agentVersion: string
  agentProto: string
  agentLastSeen: string | null
  remoteIp: string
  osArch: string
  os: string
  osName: string
  osVersion: string
  kernel: string
  deviceModel: string
  cpuModel: string
  cores: number
  hostname: string
  agentCaps: string
  claimed: boolean
  netAddrs: string
  onPanelHost: boolean
  panelHostOverride: number
  meshIp: string
  tunnelEnabled: boolean
  tunnelStatus: string
  tunnelName: string
  tunnelError: string
}

export interface SiteFields {
  id: number
  domain: string
  type: string
  upstream: string
  root: string
  ssl: boolean
  certTaskId: number | null
  sslCertPath: string
  sslKeyPath: string
  advanced: boolean
  maintenance: boolean
  composeProjectId: number | null
  composeFile: string
  remark: string
  createdAt: string
}

export interface CertInfo {
  id: number
  taskId: number | null
  domains: string
  notBefore: string
  notAfter: string
  status: string
  certPath: string
  keyPath: string
  issuedAt: string
}

export interface ProbeInfo {
  domain: string
  status: string
  code: number
  latencyMs: number
  certDaysLeft: number
  checkedAt: string
  error?: string
  errorType?: string
  enabled: boolean
}

export interface SecurityOverview {
  time: string
  rps: number
  health: number
  level: string
  active: number
}

export interface ContainerStat {
  id: string
  name: string
  project: string
  projectDir: string
  cpuPct: number
  memBytes: number
  memPct: number
  running: boolean
}

export interface ServiceInfo {
  name: string
  image: string
  containerName: string
  ports: Array<string> | null
}

export interface ComposeFileInfo {
  file: string
  primary: boolean
  services: Array<ServiceInfo> | null
}

export interface DeclSite {
  domain: string
  type: string
  file?: string
  service?: string
  upstream?: string
  root?: string
  ssl: boolean
  maintenance: boolean
  remark?: string
}

export interface DeclFile {
  version: number
  project: string
  dir: string
  file?: string
  updatedAt: string
  sites: Array<DeclSite> | null
}

export interface ProjectInfo {
  name: string
  dir: string
  services: Array<ServiceInfo> | null
  files: Array<ComposeFileInfo> | null
  primaryFile: string
  imported: boolean
  siteId: number | null
  id: number
  hasDecl: boolean
  decl?: DeclFile
  disabled: boolean
  disabledAt?: string
}

export interface AppStatusChange {
  id: number
  name: string
  from: string
  to: string
  containers: number
  running: number
}

export interface AllGoodResult {
  apps: number
  checkedContainers: number
  normalToDisabled: number
  disabledToNormal: number
  changes: Array<AppStatusChange> | null
}

export interface AdoptCandidate {
  siteId: number
  domain: string
  type: string
  upstream: string
  root: string
  ssl: boolean
  remark: string
  port: string
  suspected: boolean
  running: boolean
  service: string
  reasons: Array<string> | null
}

export interface PortSuggestion {
  service: string
  file: string
  hostPort: string
  containerPort: string
  container: string
  running: boolean
  siteCount: number
}

export interface JobView {
  id: string
  projectId: number
  project: string
  file: string
  action: string
  status: string
  error?: string
  startedAt: string
  endedAt?: string
  total: number
  start: number
  since: number
  lines: Array<string> | null
}
