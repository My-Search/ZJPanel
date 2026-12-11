<template>
  <a-modal
    :open="open"
    :title="modalTitle"
    :footer="null"
    :width="narrow ? '100%' : 960"
    wrap-class-name="host-trend-modal"
    @cancel="close"
  >
    <a-spin :spinning="loading">
      <a-empty v-if="!points.length && !loading" :description="t('hosts.overview.trendEmpty')" />
      <div v-show="points.length" class="ht-grid">
        <div ref="cpuBox" class="ht-chart" />
        <div ref="memBox" class="ht-chart" />
        <div ref="netBox" class="ht-chart" />
        <div ref="loadBox" class="ht-chart" />
        <div ref="diskBox" class="ht-chart ht-wide" />
      </div>
    </a-spin>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { intlLocale } from '../i18n'
import { timezoneOption } from '../utils/timezone'
import { getQuiet } from '../api'

// 主机概览的「走势监控」：最近 15 分钟历史采样（后端每 15s 一行），
// 打开期间 5s 轮询追加最新点，与概览的刷新节奏一致。
const props = defineProps<{ open: boolean; hostId?: number; hostName?: string }>()
const emit = defineEmits<{ (e: 'update:open', v: boolean): void }>()

const { t } = useI18n()
const points = ref<any[]>([])
const loading = ref(false)
const narrow = ref(window.matchMedia('(max-width: 767px)').matches)

const modalTitle = computed(() =>
  props.hostName ? `${t('hosts.overview.trendTitle')} · ${props.hostName}` : t('hosts.overview.trendTitle'),
)

const cpuBox = ref<HTMLElement | null>(null)
const memBox = ref<HTMLElement | null>(null)
const netBox = ref<HTMLElement | null>(null)
const loadBox = ref<HTMLElement | null>(null)
const diskBox = ref<HTMLElement | null>(null)

let charts: any[] = []
let echartsMod: any = null
let pollTimer: any = null
let resizeObserver: ResizeObserver | null = null
let reqSeq = 0

const mkOption = (title: string, series: any[], max?: number, unit = '') => ({
  title: { text: title, textStyle: { fontSize: 13 } },
  legend: series.length > 1 ? { top: 4, right: 8, itemWidth: 12, itemHeight: 8, textStyle: { fontSize: 11 } } : undefined,
  grid: { left: 56, right: 18, top: series.length > 1 ? 52 : 36, bottom: 26 },
  xAxis: {
    type: 'time',
    axisLabel: {
      fontSize: 10,
      formatter: (v: number) => new Date(v).toLocaleTimeString(intlLocale(), { hour12: false, ...timezoneOption() }),
    },
  },
  yAxis: {
    type: 'value',
    max,
    axisLabel: { fontSize: 10, formatter: (v: number) => `${Math.round(v)}${unit}` },
  },
  tooltip: { trigger: 'axis' },
  series,
})

const lineSeries = (name: string, data: any[], color?: string) => ({
  name,
  type: 'line',
  data,
  showSymbol: false,
  smooth: true,
  areaStyle: { opacity: 0.15 },
  lineStyle: color ? { color } : undefined,
  itemStyle: color ? { color } : undefined,
})

const pct = (a: number, b: number) => (b > 0 ? +((a / b) * 100).toFixed(1) : 0)

const render = () => {
  if (!echartsMod || charts.length !== 5) return
  const ms = (s: any) => new Date(s.time).getTime()
  const cpu = points.value.map(s => [ms(s), +(s.cpu || 0).toFixed(1)])
  const mem = points.value.map(s => [ms(s), pct(s.memUsed, s.memTotal)])
  const up = points.value.map(s => [ms(s), +((s.netRateOut || 0) / 1024).toFixed(1)])
  const down = points.value.map(s => [ms(s), +((s.netRateIn || 0) / 1024).toFixed(1)])
  const load = points.value.map(s => [ms(s), +(s.load1 || 0).toFixed(2)])
  const disk = points.value.map(s => [ms(s), pct(s.diskUsed, s.diskTotal)])

  charts[0].setOption(mkOption(t('hosts.overview.trendCpu'), [lineSeries(t('hosts.overview.trendCpu'), cpu)], 100, '%'))
  charts[1].setOption(mkOption(t('hosts.overview.trendMem'), [lineSeries(t('hosts.overview.trendMem'), mem)], 100, '%'))
  charts[2].setOption(
    mkOption(t('hosts.overview.trendNet'), [
      lineSeries(t('hosts.overview.trendUp'), up, '#10b981'),
      lineSeries(t('hosts.overview.trendDown'), down, '#3b82f6'),
    ]),
  )
  charts[3].setOption(mkOption(t('hosts.overview.trendLoad'), [lineSeries(t('hosts.overview.trendLoad'), load)]))
  charts[4].setOption(mkOption(t('hosts.overview.trendDisk'), [lineSeries(t('hosts.overview.trendDisk'), disk)], 100, '%'))
}

const load = async () => {
  if (!props.hostId) return
  const seq = ++reqSeq
  loading.value = points.value.length === 0
  try {
    const r = await getQuiet<any>(`/api/hosts/${props.hostId}/metrics/history`, { minutes: 15 })
    if (seq !== reqSeq || !props.open) return
    points.value = r?.samples || []
  } catch {
    // 离线/瞬时失败：保留已有曲线，下一轮再试
  } finally {
    if (seq === reqSeq) loading.value = false
    render()
  }
}

const startPoll = () => {
  clearInterval(pollTimer)
  pollTimer = setInterval(() => {
    if (!props.open || document.hidden) return
    load()
  }, 5000)
}

const initCharts = async () => {
  if (charts.length) return
  echartsMod = await import('echarts')
  charts = [cpuBox.value, memBox.value, netBox.value, loadBox.value, diskBox.value]
    .filter(Boolean)
    .map(el => echartsMod.init(el!))
  resizeObserver = new ResizeObserver(() => {
    if (cpuBox.value && cpuBox.value.clientWidth > 0) charts.forEach(c => c.resize())
  })
  ;[cpuBox.value, memBox.value, netBox.value, loadBox.value, diskBox.value].forEach(el => el && resizeObserver!.observe(el))
}

const close = () => emit('update:open', false)

watch(
  () => props.open,
  async open => {
    if (!open) {
      clearInterval(pollTimer)
      pollTimer = null
      points.value = []
      return
    }
    await nextTick()
    // antd 模态框内容在 open=true 后的下一帧才真正挂载，等一帧再初始化图表（否则容器宽度为 0）。
    await new Promise<void>(resolve => requestAnimationFrame(() => resolve()))
    await initCharts()
    render()
    await load()
    startPoll()
  },
)

const onResize = () => { narrow.value = window.matchMedia('(max-width: 767px)').matches }

onMounted(() => window.addEventListener('resize', onResize))

onBeforeUnmount(() => {
  window.removeEventListener('resize', onResize)
  clearInterval(pollTimer)
  resizeObserver?.disconnect()
  resizeObserver = null
  charts.forEach(c => c?.dispose())
  charts = []
})
</script>

<style scoped>
.ht-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; }
.ht-wide { grid-column: 1 / -1; }
.ht-chart { height: 208px; }
@media (max-width: 767px) {
  .ht-grid { grid-template-columns: 1fr; }
  .ht-chart { height: 180px; }
}
</style>