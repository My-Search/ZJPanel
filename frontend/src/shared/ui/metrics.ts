export type DataPhase = 'loading' | 'ready' | 'empty' | 'stale' | 'error' | 'offline'
export type Metric = {
  label: string
  value: string | number | null
  unit?: string
  detail?: string
  percent?: number | null
  title?: string
}

export const isNumber = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v)
export const metricTone = (percent?: number | null) =>
  !isNumber(percent) ? 'muted' : percent >= 85 ? 'critical' : percent >= 70 ? 'warn' : 'ok'

export const usage = (used?: number, total?: number) =>
  isNumber(used) && used >= 0 && isNumber(total) && total > 0 ? Math.round(100 * used / total) : null

export function samplePhase(time: string | undefined, now: number, maxAge: number, failed: boolean): DataPhase {
  if (!time || !Number.isFinite(Date.parse(time))) return failed ? 'error' : 'empty'
  return failed || now - Date.parse(time) > maxAge ? 'stale' : 'ready'
}
