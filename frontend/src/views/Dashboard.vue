<template>
  <div class="dash">
    <a-row :gutter="24">
      <a-col :span="6" :xs="12" :sm="12" :md="6">
        <a-card size="small" class="stat-card">
          <!-- 骨架按真实排版占位：竖条 + 标签条 + 大数值条 + 副行条（通用骨架与实际内容形状差太远） -->
          <div v-if="!metricsLoaded" class="stat-sk">
            <div class="stat-top"><div class="vbar"></div><div><div class="sk sk-label"></div><div class="sk sk-val"></div></div></div>
            <div class="sk sk-sub"></div>
          </div>
          <template v-else>
            <div class="stat-top" :title="t('dashboard.cpu.title', { pct: (snap.cpu ?? 0).toFixed(1) })">
              <div class="vbar" role="meter" :aria-valuenow="Math.round(snap.cpu ?? 0)" aria-valuemin="0" aria-valuemax="100" :aria-label="t('dashboard.cpu.aria', { pct: Math.round(snap.cpu ?? 0) })"><div class="vfill" :class="level(snap.cpu)" :style="{ height: (snap.cpu ?? 0) + '%' }"></div></div>
              <div>
                <div class="stat-label">{{ t('dashboard.cpu.label') }}</div>
                <div class="stat-value" :class="level(snap.cpu)">{{ Math.round(snap.cpu ?? 0) }}<span class="unit">%</span></div>
              </div>
            </div>
            <div class="stat-sub">{{ t('dashboard.load') }} {{ snap.load1?.toFixed(2) || '0.00' }}</div>
          </template>
        </a-card>
      </a-col>
      <a-col :span="6" :xs="12" :sm="12" :md="6">
        <a-card size="small" class="stat-card">
          <div v-if="!metricsLoaded" class="stat-sk">
            <div class="stat-top"><div class="vbar"></div><div><div class="sk sk-label"></div><div class="sk sk-val"></div></div></div>
            <div class="sk sk-sub"></div>
          </div>
          <template v-else>
            <div class="stat-top" :title="t('dashboard.memory.title', { pct: (snap.memPct ?? 0).toFixed(1), text: memDetail })">
              <div class="vbar" role="meter" :aria-valuenow="Math.round(snap.memPct ?? 0)" aria-valuemin="0" aria-valuemax="100" :aria-label="t('dashboard.memory.aria', { pct: Math.round(snap.memPct ?? 0) })"><div class="vfill" :class="level(snap.memPct)" :style="{ height: (snap.memPct ?? 0) + '%' }"></div></div>
              <div>
                <div class="stat-label">{{ t('dashboard.memory.label') }}</div>
                <div class="stat-value" :class="level(snap.memPct)">{{ Math.round(snap.memPct ?? 0) }}<span class="unit">%</span></div>
              </div>
            </div>
            <div class="stat-sub">{{ memDetail }}</div>
          </template>
        </a-card>
      </a-col>
      <a-col :span="6" :xs="12" :sm="12" :md="6">
        <a-card size="small" class="stat-card">
          <div v-if="!metricsLoaded" class="stat-sk">
            <div class="stat-top"><div class="vbar"></div><div><div class="sk sk-label"></div><div class="sk sk-val"></div></div></div>
            <div class="sk sk-sub"></div>
          </div>
          <template v-else>
            <div class="stat-top">
              <div class="vbar"><div class="vfill net"></div></div>
              <div>
                <div class="stat-label">{{ t('dashboard.network.label') }}</div>
                <div class="stat-value">{{ netRate.v }}<span class="unit">{{ netRate.u }}</span></div>
              </div>
            </div>
            <div class="stat-sub">↑ {{ fmtBytes(snap.netRateOut ?? 0) }} ↓ {{ fmtBytes(snap.netRateIn ?? 0) }}</div>
          </template>
        </a-card>
      </a-col>
      <a-col :span="6" :xs="12" :sm="12" :md="6">
        <a-card size="small" class="stat-card">
          <div v-if="!metricsLoaded" class="stat-sk">
            <div class="stat-top"><div class="vbar"></div><div><div class="sk sk-label"></div><div class="sk sk-val"></div></div></div>
            <div class="sk sk-sub"></div>
          </div>
          <template v-else>
            <div class="stat-top" :title="disksSummary">
              <div class="vbar" role="meter" :aria-valuenow="Math.round(mainDiskPct)" aria-valuemin="0" aria-valuemax="100" :aria-label="t('dashboard.disk.aria', { pct: Math.round(mainDiskPct) })"><div class="vfill" :class="level(mainDiskPct)" :style="{ height: mainDiskPct + '%' }"></div></div>
              <div>
                <div class="stat-label">{{ t('dashboard.disk.label') }}</div>
                <div class="stat-value" :class="level(mainDiskPct)">{{ Math.round(mainDiskPct) }}<span class="unit">%</span></div>
              </div>
            </div>
            <div class="stat-sub">{{ mainDiskLabel }}</div>
          </template>
        </a-card>
      </a-col>
    </a-row>

    <a-alert
      v-if="metricsError" type="error" show-icon class="metrics-error"
      :message="t('uiState.metricsError')"
    >
      <template #action>
        <a-button size="small" @click="retryMetrics">{{ t('common.retry') }}</a-button>
      </template>
    </a-alert>

    <a-row :gutter="24" class="map-row">
      <a-col :span="24">
        <a-card :title="t('dashboard.requestMap.title')" size="small" class="map-card">
          <template #extra><router-link to="/map" class="map-link">{{ t('dashboard.requestMap.more') }}</router-link></template>
          <RequestMap compact fill :height="360" />
        </a-card>
      </a-col>
    </a-row>

    <a-row :gutter="24" class="bottom-row">
      <a-col :span="14" :xs="24" :lg="14">
        <a-card :title="t('dashboard.sites.title')" size="small">
          <template #extra>
            <!-- 骨架期 extra 同步占位：本体是骨架时 header 不闪「检测中」橙标；几何对齐真实 tag（88×22 圆角4） -->
            <div v-if="sitesLoading" class="sk" style="width: 88px; height: 22px;"></div>
            <a-tag v-else :color="nginxRunning ? 'green' : nginxKnown ? 'red' : 'orange'">Nginx {{ nginxRunning ? t('dashboard.sites.running') : nginxKnown ? t('dashboard.sites.notRunning') : t('dashboard.sites.checking') }}</a-tag>
          </template>
          <!-- 骨架按真实表格排版占位：表头行 + 数据行，列宽对齐实际列 -->
          <div v-if="sitesLoading" class="tbl-sk">
            <div class="tbl-sk-row head">
              <div class="sk" style="width: 44px"></div>
              <div class="sk" style="width: 36px"></div>
              <div class="sk" style="width: 36px"></div>
              <div class="sk" style="width: 36px"></div>
              <div class="sk" style="width: 56px"></div>
            </div>
            <div v-for="(w, i) in ['46%', '34%', '40%', '30%']" :key="i" class="tbl-sk-row">
              <div class="sk grow" :style="{ width: w }"></div>
              <div class="sk" style="width: 46px"></div>
              <div class="sk" style="width: 46px"></div>
              <div class="sk" style="width: 52px"></div>
              <div class="sk" style="width: 52px"></div>
            </div>
          </div>
          <template v-else>
            <a-alert v-if="sitesErr" type="error" :message="sitesErr" show-icon banner style="margin-bottom: 8px" />
            <a-table :data-source="sortedSites" :columns="siteCols" size="small" :pagination="false" row-key="domain" :scroll="{ x: 560 }">
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'domain'">
                  <router-link to="/apps?tab=sites">{{ record.domain }}</router-link>
                </template>
                <template v-else-if="column.key === 'status'">
                  <a-tag v-if="record.disabled" color="default" :title="t('dashboard.sites.disabledTitle')">{{ t('dashboard.sites.disabled') }}</a-tag>
                  <a-tag v-else-if="record.enabled === false" color="default">{{ t('dashboard.sites.stopped') }}</a-tag>
                  <a-tag v-else-if="record.maintenance" color="orange">{{ t('dashboard.sites.maintenance') }}</a-tag>
                  <a-tooltip v-else :title="checkTip(record.check)">
                    <a-tag :color="statusColor(record.check?.status)">
                      {{ record.check?.status ? statusLabel(record.check.status) : t('dashboard.sites.checking') }}
                    </a-tag>
                  </a-tooltip>
                </template>
                <template v-else-if="column.key === 'latency'">
                  {{ !record.disabled && !record.maintenance && record.enabled !== false && record.check?.latencyMs != null ? record.check.latencyMs + ' ms' : '-' }}
                </template>
                <template v-else-if="column.key === 'cert'">
                  {{ record.check?.certDaysLeft >= 0 && record.enabled !== false && !record.maintenance ? t('dashboard.sites.certDaysLeft', { days: record.check.certDaysLeft }) : '-' }}
                </template>
                <template v-else-if="column.key === 'maint'">
                  <a-tag v-if="record.maintenance" color="orange">{{ t('dashboard.sites.maintenance') }}</a-tag>
                  <a-tag v-else :color="record.enabled === false ? 'default' : 'blue'">{{ record.enabled === false ? t('dashboard.sites.stopped') : t('dashboard.sites.running') }}</a-tag>
                </template>
              </template>
            </a-table>
          </template>
        </a-card>
      </a-col>
      <a-col :span="10" :xs="24" :lg="10">
        <a-card :title="t('dashboard.system.title')" size="small" class="sys-card">
          <!-- 骨架按真实描述列表占位：标签条 + 值条 -->
          <div v-if="!metricsLoaded" class="desc-sk">
            <div v-for="(w, i) in ['52%', '38%', '64%', '58%', '46%', '34%']" :key="i" class="desc-sk-row">
              <div class="sk" style="width: 58px"></div>
              <div class="sk" :style="{ width: w }"></div>
            </div>
          </div>
          <a-descriptions v-else :column="1" size="small">
            <a-descriptions-item :label="t('dashboard.system.hostname')">{{ snap.hostname || '-' }}</a-descriptions-item>
            <a-descriptions-item :label="t('dashboard.system.os')">{{ snap.os || '-' }}</a-descriptions-item>
            <a-descriptions-item :label="t('dashboard.system.load')">{{ loadText }}</a-descriptions-item>
            <a-descriptions-item :label="t('dashboard.system.disk')">{{ disksSummary || '-' }}</a-descriptions-item>
            <a-descriptions-item :label="t('dashboard.system.uptime')">{{ uptimeText }}</a-descriptions-item>
            <a-descriptions-item :label="t('dashboard.system.panelVersion')">{{ fmtVer(version) || '-' }}</a-descriptions-item>
          </a-descriptions>
        </a-card>
        <a-card :title="t('dashboard.quick.title')" size="small" class="quick-card">
          <a-space direction="vertical">
            <router-link to="/compose"><ClusterOutlined /> {{ t('dashboard.quick.importSite') }}</router-link>
            <router-link to="/certs"><SafetyCertificateOutlined /> {{ t('dashboard.quick.certs') }}</router-link>
            <router-link to="/map"><GlobalOutlined /> {{ t('dashboard.quick.map') }}</router-link>
          </a-space>
        </a-card>
      </a-col>
    </a-row>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getQuiet, fmtBytes, fmtVer } from '../api'
import { sortSites } from '../utils/siteOrder'
import { checkStatusColor, checkStatusLabel, checkTip as checkTooltip } from '../utils/siteCheck'
import { usePolling } from '../composables/usePolling'
import { usePanelMetrics } from '../features/dashboard/usePanelMetrics'
import RequestMap from '../components/RequestMap.vue'
import { ClusterOutlined, SafetyCertificateOutlined, GlobalOutlined } from '@ant-design/icons-vue'

const { t } = useI18n()

const { snapshot, phase, disksSummary, retry: retryMetrics } = usePanelMetrics()
const snap = computed<any>(() => snapshot.value ?? {})
const metricsLoaded = computed(() => !!snapshot.value)
const metricsError = computed(() => !snapshot.value && phase.value === 'error')

const sites = ref<any[]>([])
const sitesLoading = ref(true) // 站点列表首次加载前显示局部 loading，后续轮询静默刷新不再闪
const sitesErr = ref('')
const nginxRunning = ref(false)
const nginxKnown = ref(false) // nginx 状态未确认前 extra 显示「检测中」，避免闪「未运行」
// 版本号由 MainLayout 加载后 provide（此前与布局各拉一次 /api/update/current，纯重复请求）
const version = inject('panelVersion', ref(''))

const loadText = computed(() => {
  const num = (v: unknown) => (Number.isFinite(Number(v)) ? Number(v).toFixed(2) : '-')
  return `${num(snap.value.load1)} / ${num(snap.value.load5)} / ${num(snap.value.load15)}`
})

const uptimeText = computed(() => {
  const s = snap.value?.uptime || 0
  const d = Math.floor(s / 86400), h = Math.floor((s % 86400) / 3600), m = Math.floor((s % 3600) / 60)
  return t('dashboard.uptime', { d, h, m })
})

// 竖条与数值同色分级：≥85% 红、≥70% 黄，其余绿
const level = (v?: number) => {
  const p = v ?? 0
  return p >= 85 ? 'high' : p >= 70 ? 'warn' : 'ok'
}
// 网络速率拆成 数字 + 单位，大号展示（上下行合计）
const netRate = computed(() => {
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = (snap.value.netRateOut ?? 0) + (snap.value.netRateIn ?? 0), i = 0
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++ }
  return { v: v.toFixed(i === 0 ? 0 : 1), u: units[i] + '/s' }
})

// 内存副行：物理内存用量，交换区（虚拟内存）配置了才追加在同一条里（不另起一行）。
// Swap 总量为 0（未启用交换区/页面文件）时整段省略，避免出现「0B / 0B」的噪声。
const memDetail = computed(() => {
  const base = `${fmtBytes(snap.value.memUsed)} / ${fmtBytes(snap.value.memTotal)}`
  const swapTotal = snap.value.swapTotal ?? 0
  if (!swapTotal) return base
  return `${base} · ${t('dashboard.memory.swap')} ${fmtBytes(snap.value.swapUsed ?? 0)} / ${fmtBytes(swapTotal)}`
})

// 磁盘：统计卡取第一个真实分区（通常即系统盘），明细进系统信息卡
const disks = computed<any[]>(() => snap.value?.disks || [])
const mainDiskPct = computed(() => disks.value[0]?.usedPct ?? 0)
const mainDiskLabel = computed(() => {
  const d = disks.value[0]
  if (!d) return t('dashboard.disk.collecting')
  const mount = d.mount === '/' ? t('dashboard.disk.system') : d.mount
  return `${mount} ${fmtBytes(d.used)} / ${fmtBytes(d.total)}`
})

const siteCols = computed(() => [
  { title: t('dashboard.sites.col.domain'), dataIndex: 'domain', key: 'domain' },
  { title: t('common.status'), key: 'status', width: 90 },
  { title: t('dashboard.sites.col.latency'), key: 'latency', width: 90 },
  { title: t('dashboard.sites.col.cert'), key: 'cert', width: 90 },
  { title: t('dashboard.sites.col.maint'), key: 'maint', width: 100 },
])

// 站点状态排序：与「全部网站」共用 utils/siteOrder（维护中 > 异常 > online > 已停用）
const sortedSites = computed(() => sortSites(sites.value))

const statusLabel = (s?: string) => checkStatusLabel(t, s)
const statusColor = (s?: string) => checkStatusColor(s)
const checkTip = (c: any) => checkTooltip(t, c)

const loadAll = async () => {
  // 站点列表失败（例如历史库脏值）时仍要拿到 Nginx 状态，否则用户排查部署是否生效会被连带卡住。
  // 面板版本由 MainLayout 加载并 provide，这里不再重复请求。
  const [sitesRes, nginxRes] = await Promise.allSettled([
    getQuiet('/api/sites'),
    getQuiet<any>('/api/nginx/status'),
  ])
  if (sitesRes.status === 'fulfilled') {
    sites.value = sitesRes.value as any[]
    sitesErr.value = ''
  } else {
    const e: any = sitesRes.reason
    sitesErr.value = t('dashboard.sites.loadFailed', { error: e?.response?.data?.error || e?.message || t('common.unknown') })
  }
  if (nginxRes.status === 'fulfilled') {
    nginxRunning.value = nginxRes.value.running
    nginxKnown.value = true
  }
  // 首次加载完成（成功/失败都算）：撤掉局部 loading
  sitesLoading.value = false
}

// 轮询统一管理：keep-alive 切走暂停，切回/标签恢复时立即补一次加载。
usePolling(loadAll, 15000)

// 实时指标流由 usePanelMetrics 管理：WS 断流/失败时延迟标脏并 HTTP 兜底，首帧失败不伪造 0。
</script>

<style scoped>
.map-link { font-size: 12px; }
/* 单屏布局：地图卡吃掉剩余空间，统计/底部行按内容取自然高。
   卡片一律不出内部滚动条（子滚动条多余）：空间不足时交给内容区整体滚动兜底。 */
.dash { height: 100%; display: flex; flex-direction: column; gap: 24px; }
.metrics-error { margin: 0; }
.map-row { flex: 1 1 auto; min-height: min(420px, 55vh); }
.map-row > :deep(.ant-col) { display: flex; flex-direction: column; min-height: 0; }
.map-card { flex: 1 1 auto; min-height: 0; display: flex; flex-direction: column; }
.map-card :deep(.ant-card-body) { flex: 1 1 auto; min-height: 0; }
/* 底部行不参与压缩（0 0 auto）：否则会被地图卡的保底高度挤瘪 */
.bottom-row { flex: 0 0 auto; }
.sys-card { margin-bottom: 16px; }
/* 统计卡：等高；左侧细竖条表示占用进度，右侧标签 + 大号加粗数值 */
.stat-card { height: 100%; }
.stat-card :deep(.ant-card-body) { height: 100%; box-sizing: border-box; }
.stat-top { display: flex; align-items: stretch; gap: 12px; }
.vbar {
  flex: 0 0 4px; width: 4px; border-radius: 2px;
  background: rgba(148, 163, 184, .25); position: relative; overflow: hidden;
}
.vfill { position: absolute; left: 0; bottom: 0; width: 100%; border-radius: 2px; transition: height .5s ease; }
.vfill.ok { background: #22c55e; }
.vfill.warn { background: #f59e0b; }
.vfill.high { background: #ef4444; }
.vfill.net { background: #0ea5e9; height: 100%; }
.stat-label { font-size: 13px; color: #475569; line-height: 1.5; white-space: nowrap; }
.stat-value {
  margin-top: 2px; font-size: 28px; font-weight: 700; line-height: 1.15;
  letter-spacing: -.5px; color: #0f172a; user-select: none;
}
.stat-value.warn { color: #f59e0b; }
.stat-value.high { color: #ef4444; }
.stat-value .unit { font-size: 13px; font-weight: 600; letter-spacing: 0; opacity: .55; margin-left: 3px; }
.stat-sub { margin-top: 6px; padding-left: 16px; color: #64748b; font-size: 12px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
html[data-theme='dark'] .stat-label { color: #9ca3af; }
html[data-theme='dark'] .stat-value { color: #f3f4f6; }
html[data-theme='dark'] .stat-sub { color: #9ca3af; }

/* 骨架条：半透明 Slate 底 + 微光扫过，明暗主题通用 */
.sk {
  height: 14px; border-radius: 4px;
  background: linear-gradient(90deg, rgba(148,163,184,.16) 25%, rgba(148,163,184,.32) 37%, rgba(148,163,184,.16) 63%);
  background-size: 400% 100%;
  animation: sk-shimmer 1.4s ease infinite;
}
@keyframes sk-shimmer { 0% { background-position: 100% 50%; } 100% { background-position: 0 50%; } }
/* 统计卡骨架：几何对齐真实内容（标签 19px / 大数值 31px / 副行缩进 16px） */
.stat-sk .sk-label { width: 78px; height: 19px; }
.stat-sk .sk-val { width: 64px; height: 31px; margin-top: 2px; border-radius: 6px; }
.stat-sk .sk-sub { width: 132px; margin-top: 8px; margin-left: 16px; }
/* 站点状态骨架：表头行（下边框）+ 数据行，列间距对齐实际表格 */
.tbl-sk-row { display: flex; align-items: center; gap: 16px; padding: 9px 8px; }
.tbl-sk-row.head { border-bottom: 1px solid var(--border-card); }
.tbl-sk-row .grow { flex: 0 1 auto; min-width: 72px; }
/* 系统信息骨架：标签条 + 值条，行距对齐描述列表 */
.desc-sk-row { display: flex; align-items: center; gap: 12px; padding: 6px 0; }

@media (max-width: 767px) {
  /* 单屏布局在窄屏改为自然高度：内容区整体滚动，地图不再强占 55vh */
  .dash { height: auto; gap: 12px; }
  .map-row { min-height: 0; }
  .stat-card :deep(.ant-card-body) { padding: 10px 12px; }
  .stat-label { font-size: 12.5px; }
  .stat-value { font-size: 24px; }
  .stat-sub { font-size: 11.5px; }
  .sys-card { margin-bottom: 12px; }
  /* 快捷入口在窄屏堆叠，长文案允许换行 */
  .quick-card :deep(.ant-space) { display: flex; flex-direction: column; align-items: flex-start; gap: 8px; }
  .quick-card a { font-size: 13px; overflow-wrap: anywhere; }
}
</style>
