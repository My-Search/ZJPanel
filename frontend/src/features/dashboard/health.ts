import type { Host, Site } from '../../api/resources'

export function monitored(site: Site) {
  return !site.disabled && !site.maintenance && site.enabled !== false && site.checkEnabled !== false
}

export function failedSite(site: Site) {
  const status = site.check?.status
  return monitored(site) && !!status && !['online', 'pending', 'checking', 'unknown'].includes(status)
}

// 未探测和 -1 均无证书读数。0 天是今天到期，不可用真假值过滤。
export function certificateDays(site: Site) {
  const days = site.check?.certDaysLeft
  return monitored(site) && site.ssl && days != null && days >= 0 ? days : null
}
export const expiring = (site: Site) => (certificateDays(site) ?? Infinity) <= 30

// 未安装、待认领和本机均不属于离线 Agent。
export const offline = (host: Host) => !host.local && host.claimed && !host.online && host.agentStatus === 'offline'

export function priority(site: Site) {
  if (failedSite(site)) return 0
  if (expiring(site)) return 1
  if (site.maintenance) return 2
  if (!monitored(site)) return 5
  return site.check?.status === 'online' ? 4 : 3
}
