// 站点探测状态/提示的统一展示口径，供列表、仪表盘与探测弹窗共用。
export interface CheckInfo {
  status?: string
  code?: number
  latencyMs?: number | null
  certDaysLeft?: number
  error?: string
  errorType?: string
}

type TFn = (key: string, params?: Record<string, unknown>) => string

export const checkStatusLabel = (t: TFn, status?: string): string => {
  if (!status) return t('apps.check.pending')
  if (status === 'online') return t('apps.status.online')
  if (status === 'offline') return t('apps.status.offline')
  return t('apps.status.abnormal')
}

export const checkStatusColor = (status?: string): string =>
  status === 'online' ? 'green' : status === 'offline' ? 'red' : 'orange'

// 后端 errorType 是机器 token（tls/dns/timeout...），未知值原样展示。
export const checkErrorLabel = (t: TFn, type?: string): string => {
  if (!type) return ''
  const key = `apps.check.errorTypes.${type}`
  const label = t(key)
  return label === key ? type : label
}

export const checkTip = (t: TFn, c?: CheckInfo | null): string => {
  const parts = [
    c?.code ? `HTTP ${c.code}` : '',
    c?.latencyMs != null ? `${c.latencyMs}ms` : '',
    checkErrorLabel(t, c?.errorType),
    c?.error || '',
  ].filter(Boolean)
  // 后端状态码失败时 error 也是「HTTP 502」，与前面的 code 重复，去重后再拼。
  return [...new Set(parts)].join(' · ')
}

export const certClass = (days?: number | null): string =>
  days == null || days < 0 ? '' : days <= 7 ? 'crit' : days <= 30 ? 'warn' : ''