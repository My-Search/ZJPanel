import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { wsTopic } from '../../api'
import type { PanelMetrics } from '../../api/generated'
import { panelApi } from '../../api/resources'
import { usePageVisible } from '../../composables/usePolling'
import { isNumber, samplePhase, type DataPhase, type Metric } from '../../shared/ui/metrics'
import { fmtBytes, fmtNumber } from '../../utils/format'

// 采样间隔 3 秒，连续五帧不到则保留旧数据并标明过期，HTTP 兜底直至 WS 恢复。
const maxAge = 15_000
export function usePanelMetrics() {
  const { t } = useI18n()
  const snapshot = shallowRef<PanelMetrics>()
  const phase = ref<DataPhase>('loading')
  const visible = usePageVisible()
  let refresh = () => {}

  watch(visible, (active, _, cleanup) => {
    if (!active) return
    let disposed = false
    let revision = 0
    let busy = false
    let timeout: number
    function schedule() {
      window.clearTimeout(timeout)
      timeout = window.setTimeout(() => {
        if (snapshot.value) phase.value = 'stale'
        else phase.value = 'error'
        refresh()
      }, maxAge)
    }
    function receive(frame: PanelMetrics) {
      if (disposed || !frame || !Number.isFinite(Date.parse(frame.time))) return false
      if (snapshot.value && Date.parse(frame.time) < Date.parse(snapshot.value.time)) return false
      snapshot.value = frame
      revision++
      phase.value = samplePhase(frame.time, Date.now(), maxAge, false)
      schedule()
      return true
    }
    refresh = async () => {
      if (disposed || busy) return
      busy = true
      const before = revision
      try {
        const data = await panelApi.metrics()
        if (disposed || before !== revision || receive(data)) return
        phase.value = snapshot.value ? 'stale' : 'empty'
      } catch {
        // 在途 HTTP 请求不能把刚刚收到的 WS 快照标为失败。
        if (!disposed && before === revision) phase.value = snapshot.value ? 'stale' : 'error'
      } finally {
        busy = false
        if (!disposed && before === revision) schedule()
      }
    }
    const stop = wsTopic<PanelMetrics>('metrics', receive)
    if (snapshot.value) phase.value = samplePhase(snapshot.value.time, Date.now(), maxAge, false)
    schedule()
    refresh()
    cleanup(() => { disposed = true; stop(); window.clearTimeout(timeout) })
  }, { immediate: true, flush: 'sync' })

  const disks = computed(() => snapshot.value?.disks ?? [])
  const disksSummary = computed(() => disks.value.map(d => `${d.mount} ${isNumber(d.usedPct) ? Math.round(d.usedPct) + '%' : '—'}`).join(t('dashboard.disk.separator')))
  const metrics = computed<Metric[]>(() => {
    const s = snapshot.value
    const disk = disks.value[0]
    const cpu = isNumber(s?.cpu) ? s.cpu : null
    const mem = isNumber(s?.memPct) && s.memTotal > 0 ? s.memPct : null
    const capacity = isNumber(disk?.usedPct) && disk.total > 0 ? disk.usedPct : null
    const rate = isNumber(s?.netRateIn) && isNumber(s?.netRateOut) ? fmtBytes(s.netRateIn + s.netRateOut) : ''
    const rounded = (value: number | null) => value === null ? null : Math.round(value)
    return [
      { label: t('dashboard.cpu.label'), value: rounded(cpu), percent: cpu, unit: '%',
        title: cpu === null ? '' : t('dashboard.cpu.title', { pct: cpu.toFixed(1) }),
        detail: isNumber(s?.load1) ? `${t('dashboard.load')} ${fmtNumber(s.load1, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}` : '' },
      { label: t('dashboard.memory.label'), value: rounded(mem), percent: mem, unit: '%',
        detail: s && mem !== null ? `${fmtBytes(s.memUsed)} / ${fmtBytes(s.memTotal)}` + (s.swapTotal > 0 ? ` · ${t('dashboard.memory.swap')} ${fmtBytes(s.swapUsed)} / ${fmtBytes(s.swapTotal)}` : '') : '' },
      { label: t('dashboard.network.label'), value: rate ? rate.replace(/[A-Z]+$/, '') : null,
        unit: rate.replace(/^[\d.]+/, '') + '/s', detail: s && rate ? `↑ ${fmtBytes(s.netRateOut)}/s · ↓ ${fmtBytes(s.netRateIn)}/s` : '' },
      { label: t('dashboard.disk.label'), value: rounded(capacity), percent: capacity, unit: '%', title: disksSummary.value,
        detail: disk && capacity !== null ? `${disk.mount === '/' ? t('dashboard.disk.system') : disk.mount} ${fmtBytes(disk.used)} / ${fmtBytes(disk.total)}` : '' },
    ]
  })
  return { snapshot, phase, metrics, disksSummary, retry: () => refresh() }
}
