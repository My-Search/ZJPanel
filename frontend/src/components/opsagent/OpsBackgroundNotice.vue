<template>
  <!-- 后台命令完成通知 / 后台任务系统提醒：默认收起，点开看完整系统消息。 -->
  <div v-if="job" class="obn obn-cmd" :class="'st-' + job.status">
    <button type="button" class="obn-head" :aria-expanded="open" @click="toggle">
      <span class="obn-ico" :class="'st-' + job.status">
        <CheckCircleFilled v-if="job.status === 'completed'" />
        <CloseCircleFilled v-else />
      </span>
      <span class="obn-title">后台命令 #{{ job.id }} {{ statusLabel }}</span>
      <span class="obn-host">{{ job.hostName }}</span>
      <span class="obn-meta">{{ fmtDuration(job.durationMs) }}<template v-if="job.exitCode"> · exit {{ job.exitCode }}</template></span>
      <CaretRightFilled class="obn-caret" :class="{ open }" />
    </button>
    <pre v-if="open" class="obn-pre">{{ msg.content }}</pre>
  </div>
  <div v-else class="obn obn-sys">
    <button type="button" class="obn-head" :aria-expanded="open" @click="toggle">
      <span class="obn-ico sys"><InfoCircleOutlined /></span>
      <span class="obn-title">{{ sysTitle }}</span>
      <span class="obn-meta">系统自动提醒</span>
      <CaretRightFilled class="obn-caret" :class="{ open }" />
    </button>
    <pre v-if="open" class="obn-pre">{{ msg.content }}</pre>
  </div>
</template>

<script lang="ts">
// 模块级展开状态（按消息 id 记忆）：切换会话/重渲染不丢失
const noticeOpenMap = new Map<number, boolean>()
export default { name: 'OpsBackgroundNotice' }
</script>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { CaretRightFilled, CheckCircleFilled, CloseCircleFilled, InfoCircleOutlined } from '@ant-design/icons-vue'
import type { OpsMessage } from '../../store/opsagent'
import { isCommandNotice, jobOf } from './meta'

const props = defineProps<{ msg: OpsMessage }>()
const job = computed(() => (isCommandNotice(props.msg) ? jobOf(props.msg) : null))
const open = ref(noticeOpenMap.get(props.msg.id) ?? false)
const statusLabel = computed(() => ({
  completed: '已完成', failed: '失败', cancelled: '已终止', interrupted: '已中断', running: '运行中',
} as Record<string, string>)[job.value?.status || ''] || job.value?.status || '')
const sysTitle = computed(() => {
  const text = props.msg.content || ''
  if (text.includes('自动终止') || text.includes('已终止剩余任务')) return '后台任务已自动终止'
  if (text.includes('自动等待')) return '后台任务自动等待'
  return '后台任务尚未结束'
})
const toggle = () => {
  open.value = !open.value
  noticeOpenMap.set(props.msg.id, open.value)
}
watch(() => props.msg.id, () => { open.value = noticeOpenMap.get(props.msg.id) ?? false })
function fmtDuration(ms: number) {
  const s = Math.max(0, Math.round((ms || 0) / 1000))
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m${String(s % 60).padStart(2, '0')}s`
  return `${Math.floor(s / 3600)}h${String(Math.floor((s % 3600) / 60)).padStart(2, '0')}m`
}
</script>

<style scoped>
.obn {
  margin: 6px 0 6px 10px; max-width: 720px; border-radius: 8px;
  border: 1px solid rgba(128, 128, 128, 0.2);
  background: rgba(128, 128, 128, 0.04);
  font-size: 12px;
}
.obn-head {
  width: 100%; display: flex; align-items: center; gap: 7px; padding: 7px 10px;
  border: none; background: transparent; cursor: pointer; text-align: left;
  font-family: inherit; font-size: 11.5px; color: var(--color-ink); min-width: 0;
}
.obn-head:hover { background: rgba(128, 128, 128, 0.07); border-radius: 8px; }
.obn-ico { flex-shrink: 0; display: inline-grid; place-items: center; font-size: 13px; color: #22c55e; }
.obn-ico.st-failed, .obn-ico.st-cancelled, .obn-ico.st-interrupted, .obn-ico.st-running { color: #ef4444; }
.obn-ico.sys { color: #f59e0b; }
.obn-title { flex-shrink: 0; font-weight: 650; color: #1677ff; }
.obn-cmd.st-failed .obn-title, .obn-cmd.st-cancelled .obn-title, .obn-cmd.st-interrupted .obn-title { color: #b91c1c; }
.obn-cmd.st-completed .obn-title { color: #15803d; }
.obn-host {
  min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  color: var(--color-slate);
}
.obn-meta { flex-shrink: 0; margin-left: auto; color: var(--color-slate); font-size: 10.5px; }
.obn-caret { flex-shrink: 0; font-size: 10px; color: var(--color-slate); transition: transform .15s; }
.obn-caret.open { transform: rotate(90deg); }
.obn-pre {
  margin: 0; padding: 2px 12px 10px; white-space: pre-wrap; word-break: break-word;
  font-size: 11.5px; line-height: 1.55; color: var(--color-slate);
  max-height: 240px; overflow: auto;
}
.obn-sys { border-color: rgba(245, 158, 11, 0.32); background: rgba(245, 158, 11, 0.06); }
.obn-sys .obn-title { color: #b45309; }
html[data-theme='dark'] .obn-sys .obn-title { color: #fbbf24; }
</style>