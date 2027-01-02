<script setup lang="ts">
import { nextTick, onMounted, onUnmounted, ref, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import { RobotOutlined } from '@ant-design/icons-vue'
import { message } from 'ant-design-vue'
import { wsTopic } from '../api'
import { usePolling } from '../composables/usePolling'
import { useOpsAgent } from '../store/opsagent'

type Workbench = typeof import('./OpsAgentWorkbench.vue')['default']
const { t } = useI18n()
const ops = useOpsAgent()
const component = shallowRef<Workbench>()
const panel = shallowRef<InstanceType<Workbench>>()
const loading = ref(false)

// 工作台分包按需下载；首屏空闲时静默预下载，点击时直接复用同一 Promise。
// 预下载失败不提示，点击时 loadWorkbench 会重新发起并走原有错误提示。
let loadPromise: Promise<Workbench> | null = null
function loadWorkbench(): Promise<Workbench> {
  if (!loadPromise) {
    loadPromise = import('./OpsAgentWorkbench.vue').then(m => m.default).catch(err => {
      loadPromise = null
      throw err
    })
  }
  return loadPromise
}
let idleHandle: number | undefined
let idleTimer: ReturnType<typeof setTimeout> | undefined
onMounted(() => {
  const ric = (window as any).requestIdleCallback
  if (typeof ric === 'function') idleHandle = ric(() => { void loadWorkbench().catch(() => {}) }, { timeout: 3000 })
  else idleTimer = setTimeout(() => { void loadWorkbench().catch(() => {}) }, 1500)
})
onUnmounted(() => {
  const cic = (window as any).cancelIdleCallback
  if (idleHandle != null && typeof cic === 'function') cic(idleHandle)
  if (idleTimer) clearTimeout(idleTimer)
})

// 角标和增量帧常驻。首次打开后保留实例，关闭弹窗不丢草稿或滚动状态。
let reconnectedWhileHidden = false
const stop = wsTopic('opsagent', frame => ops.onWsFrame(frame), false, {
  onOpen: reconnected => {
    if (!reconnected || !ops.open) return
    reconnectedWhileHidden = document.hidden
    if (!document.hidden) void panel.value?.resyncToLatest()
  },
  onResume: reconnecting => {
    const active = ops.open ? panel.value : undefined
    // 短暂切窗时连接也可能已断开并重连；长时间离开则等新连接打开，避免回补两次。
    const catchUp = reconnectedWhileHidden && !reconnecting
    reconnectedWhileHidden = false
    if (active && catchUp) { void active.resyncToLatest(); return }
    active?.resume(reconnecting)
    // 重连会补齐会话列表，其中已包含角标同步。
    if (!active || !reconnecting) void ops.fetchRunning()
  },
})
onUnmounted(stop)
usePolling(() => ops.fetchRunning(), 60000, { resume: false })

let opening = false
async function open() {
  if (opening) return
  opening = true
  try {
    if (!component.value) {
      // 分包已预热时毫秒级就绪：超过 120ms 才显示按钮转圈，避免闪一下。
      const spinner = setTimeout(() => { loading.value = true }, 120)
      try {
        component.value = await loadWorkbench()
        await nextTick()
      } catch {
        message.error(t('common.loadFailed'))
        return
      } finally {
        clearTimeout(spinner)
        loading.value = false
      }
    }
    await panel.value?.openWorkbench()
  } finally { opening = false }
}
</script>

<template>
  <a-badge :count="ops.running" :offset="[-2, 4]" size="small">
    <a-button type="text" class="ops-btn" :title="t('opsagent.title')" :loading="loading" @click="open">
      <RobotOutlined />
    </a-button>
  </a-badge>
  <component :is="component" v-if="component" ref="panel" />
</template>

<style scoped>
.ops-btn { padding: 0 8px; font-size: 15px; }
</style>
