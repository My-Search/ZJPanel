import { computed, ref, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import type { HostMetrics } from '../../api/generated'
import { hostApi, type Host } from '../../api/resources'
import { isNumber, samplePhase, usage, type DataPhase, type Metric } from '../../shared/ui/metrics'
import { fmtBytes, fmtDuration, fmtNumber } from '../../utils/format'

const fmtLoad = (value?: number) => isNumber(value)
  ? fmtNumber(value, { minimumFractionDigits: 2, maximumFractionDigits: 2 }) : '—'

// 列表轮询、事件和手动刷新都从主机页发起；概览和端口表只消费同一帧。
export function useHostMetrics(current: () => Host | null) {
  const { t } = useI18n()
  const sample = shallowRef<HostMetrics>()
  const phase = ref<DataPhase>('loading')
  let revision = 0
  async function loadMetrics(reset = false) {
    const host = current()
    if (!host || host.local) return
    const request = ++revision
    if (reset) {
      sample.value = undefined
      phase.value = 'loading'
    }
    // 切换 A → B → A 时，仅比主机 ID 无法排除第一次请求晚到的情况。
    const outdated = () => request !== revision || current()?.id !== host.id
    try {
      const { metrics, online } = await hostApi.metrics(host.id)
      if (outdated()) return
      sample.value = metrics ?? undefined
      phase.value = !online && current()?.agentStatus === 'offline'
        ? 'offline' : samplePhase(metrics?.t, Date.now(), 60000, false)
    } catch {
      if (!outdated()) phase.value = sample.value ? 'stale' : 'error'
    }
  }

  const ports = computed(() => (sample.value?.ports ?? []).map(p => ({ ...p, key: `${p.proto}-${p.addr}-${p.port}` })))
  const metrics = computed<Metric[]>(() => {
    const m = sample.value
    const cpu = isNumber(m?.cpu) ? m.cpu : null
    const used = isNumber(m?.memTotal) && isNumber(m.memAvailable) ? m.memTotal - m.memAvailable : undefined
    const memory = usage(used, m?.memTotal)
    const disk = usage(m?.diskUsed, m?.diskTotal)
    const connections = isNumber(m?.conns) ? fmtNumber(m.conns) : '—'
    const ssh = isNumber(m?.sshSessions) ? fmtNumber(m.sshSessions) : '—'
    return [
      { label: 'CPU', value: cpu === null ? null : fmtNumber(cpu, { minimumFractionDigits: 1, maximumFractionDigits: 1 }), unit: '%', percent: cpu,
        detail: m && t('hosts.overview.load', { l1: fmtLoad(m.load1), l5: fmtLoad(m.load5), l15: fmtLoad(m.load15) }) },
      { label: t('hosts.overview.memory'), value: memory, unit: '%', percent: memory,
        detail: m && memory !== null && used !== undefined ? `${fmtBytes(used)} / ${fmtBytes(m.memTotal)}` : '' },
      { label: t('hosts.overview.disk'), value: disk, unit: '%', percent: disk,
        detail: m && disk !== null ? t('hosts.overview.diskUsed', { used: fmtBytes(m.diskUsed), total: fmtBytes(m.diskTotal) }) : '' },
      { label: t('hosts.overview.connections'), value: m ? `${connections} / ${ssh}` : null,
        detail: isNumber(m?.uptime) ? t('hosts.overview.uptime', { uptime: fmtDuration(m.uptime) }) : '' },
    ]
  })
  return { sample, phase, ports, metrics, loadMetrics }
}
