<script setup lang="ts">
import { nextTick, onUnmounted, ref, shallowRef } from 'vue'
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

async function open() {
  if (loading.value) return
  if (!component.value) {
    loading.value = true
    try {
      component.value = (await import('./OpsAgentWorkbench.vue')).default
      await nextTick()
    } catch {
      message.error(t('common.loadFailed'))
      return
    } finally { loading.value = false }
  }
  await panel.value?.openWorkbench()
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
