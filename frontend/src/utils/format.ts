import { intlLocale } from '../i18n'

/** 日期时间：页面不要直接写 toLocaleString('zh-CN')，统一从这里取当前语言。 */
export function fmtDate(t: string | number | Date, opts: Intl.DateTimeFormatOptions = {}): string {
  if (!t) return '-'
  return new Date(t).toLocaleDateString(intlLocale(), opts)
}

export function fmtDateTime(t: string | number | Date, opts: Intl.DateTimeFormatOptions = { hour12: false }): string {
  if (!t) return '-'
  return new Date(t).toLocaleString(intlLocale(), opts)
}

export function fmtTime(t: string | number | Date): string {
  return fmtDateTime(t)
}

export function fmtNumber(n: number, opts: Intl.NumberFormatOptions = {}): string {
  return new Intl.NumberFormat(intlLocale(), opts).format(n)
}

/** 相对时间（例如“3 分钟前” / “3 minutes ago”）。deltaMs 为事件时间与现在的差值。 */
export function fmtRelative(deltaMs: number, unit: Intl.RelativeTimeFormatUnit = 'second'): string {
  return new Intl.RelativeTimeFormat(intlLocale(), { numeric: 'auto' }).format(deltaMs, unit)
}

const DURATION_UNITS: [Intl.NumberFormatOptions['unit'], number][] = [
  ['day', 86400], ['hour', 3600], ['minute', 60], ['second', 1],
]

/** 秒数转本地化短时长，例如 “1天 2小时 3分钟” / “1 day 2 hr. 3 min.”。 */
export function fmtDuration(totalSeconds: number): string {
  let n = Math.max(0, Math.floor(totalSeconds))
  if (n === 0) return new Intl.NumberFormat(intlLocale(), { style: 'unit', unit: 'second', unitDisplay: 'narrow' }).format(0)
  const parts: string[] = []
  for (const [unit, size] of DURATION_UNITS) {
    if (n < size) continue
    const v = Math.floor(n / size)
    n -= v * size
    parts.push(new Intl.NumberFormat(intlLocale(), { style: 'unit', unit, unitDisplay: 'narrow' }).format(v))
  }
  return parts.join(' ')
}

export function fmtBytes(n: number): string {
  if (n == null) return '-'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++ }
  return n.toFixed(i === 0 ? 0 : 1) + units[i]
}

/** 版本号统一带 v 前缀展示（一眼可辨是版本号）；已有前缀不重复，空值原样返回交由调用方兜底。 */
export function fmtVer(v?: string | null): string {
  if (!v) return ''
  return /^v/i.test(v) ? v : `v${v}`
}