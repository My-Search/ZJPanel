import type { Site } from '../api/resources'

/**
 * 「应用 → 全部网站」沿用运维排序；仪表盘另按故障和证书到期时间分级。
 * 维护中 > 异常(error/offline/检测中) > online，已停用/应用停用排最后；同层级保持原顺序（sort 稳定）。
 */
export const siteRank = (s: Site) => {
  if (s.maintenance) return 0
  if (s.enabled === false || s.disabled) return 3
  if (s.check?.status === 'online') return 2
  return 1
}
export const sortSites = (sites: Site[]) => [...sites].sort((a, b) => siteRank(a) - siteRank(b))
