<template>
  <a-modal
    v-model:open="open" :footer="null" :width="900" :closable="false"
    wrap-class-name="ops-subagent-detail" :mask-closable="true" centered
  >
    <div class="osad">
      <div class="osad-head">
        <span class="osad-face" :class="type === 'Explore' ? 'explore' : 'general'"><RobotOutlined /></span>
        <div class="osad-head-main">
          <div class="osad-title">
            <span class="osad-type">{{ typeLabel }}</span>
            <span class="osad-desc">{{ description || '子代理任务' }}</span>
          </div>
          <div class="osad-meta">
            <span class="osad-status" :class="'st-' + displayStatus">
              <LoadingOutlined v-if="displayStatus === 'running'" spin />
              <CheckCircleFilled v-else-if="displayStatus === 'idle' || displayStatus === 'completed'" />
              <CloseCircleFilled v-else-if="displayStatus === 'error' || displayStatus === 'failed'" />
              <MinusCircleFilled v-else />
              {{ statusLabel }}
            </span>
            <span class="osad-chip">子会话 #{{ sessionId }}</span>
            <span v-if="tokens" class="osad-chip">{{ fmtTokens(tokens) }}</span>
            <span v-if="toolUses" class="osad-chip">工具 {{ toolUses }}</span>
            <span v-if="isRunning" class="osad-chip">{{ elapsedText }}</span>
            <span v-else-if="durationMs" class="osad-chip">{{ fmtDuration(durationMs) }}</span>
          </div>
        </div>
        <button type="button" class="osad-icon-btn" title="刷新" :disabled="loading" @click="load">
          <ReloadOutlined :spin="loading" />
        </button>
        <button type="button" class="osad-icon-btn close" title="关闭" @click="open = false">
          <CloseOutlined />
        </button>
      </div>

      <div class="osad-body">
        <!-- 父 Agent 下发的任务说明：不画成用户气泡（它不是用户说的话） -->
        <div v-if="task" class="osad-task">
          <div class="osad-task-head"><ThunderboltOutlined /> 父 Agent 下发的任务</div>
          <div class="osad-task-text">{{ task }}</div>
        </div>

        <div v-if="loadError" class="osad-error">{{ loadError }}</div>
        <a-empty
          v-else-if="!loading && !timeline.units.length" description="子代理还没有产出内容"
          style="margin: 36px 0" />
        <div class="osad-transcript">
          <template v-for="(unit, i) in timeline.units" :key="i">
            <div v-if="unit.type === 'summary'" class="osad-note">早期上下文摘要：{{ unit.msg.content }}</div>
            <div v-else-if="unit.type === 'note'" class="osad-note">{{ unit.msg.content }}</div>
            <OpsTurnGroup v-else :turn="unit.turn" :busy="true" :default-open="true" />
          </template>
        </div>
        <div v-if="isRunning" class="osad-working"><LoadingOutlined spin /> 子代理工作中，详情自动刷新…</div>
        <div v-else-if="timeline.units.length" class="osad-foot">
          这是子代理的独立会话轨迹；父 Agent 会在最终回答中核对并转述关键结论。
        </div>
      </div>
    </div>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import {
  RobotOutlined, ReloadOutlined, CloseOutlined, ThunderboltOutlined, LoadingOutlined,
  CheckCircleFilled, CloseCircleFilled, MinusCircleFilled,
} from '@ant-design/icons-vue'
import { getQuiet } from '../../api'
import type { OpsMessage } from '../../store/opsagent'
import { buildTimeline } from '../../composables/useConversationTurns'
import OpsTurnGroup from './OpsTurnGroup.vue'

const props = defineProps<{
  open: boolean
  sessionId: number
  description?: string
  type?: string
  status?: string
  tokens?: number
  toolUses?: number
  durationMs?: number
}>()
const emit = defineEmits<{ 'update:open': [open: boolean] }>()
const open = computed({
  get: () => props.open,
  set: v => emit('update:open', v),
})

const messages = ref<OpsMessage[]>([])
const childStatus = ref('')
const loading = ref(false)
const loadError = ref('')
let pollTimer: number | undefined

const displayStatus = computed(() => {
  const terminal = ['completed', 'failed', 'interrupted']
  if (props.status && terminal.includes(props.status)) return props.status
  return childStatus.value || props.status || ''
})
const isRunning = computed(() => displayStatus.value === 'running')
const typeLabel = computed(() => (props.type === 'Explore' ? '探索子代理' : '运维分析子代理'))
const statusLabel = computed(() => ({
  running: '运行中', idle: '已完成', completed: '已完成', error: '失败', failed: '失败', interrupted: '已中断',
}[displayStatus.value] || displayStatus.value))

// 第一条 user 消息是父 Agent 下发的任务 prompt，用任务卡展示，不参与时间线气泡。
const task = computed(() => messages.value.find(m => m.role === 'user')?.content || '')
const transcript = computed(() => {
  const firstUser = messages.value.findIndex(m => m.role === 'user')
  return firstUser >= 0 ? messages.value.slice(firstUser + 1) : messages.value
})
const timeline = computed(() => buildTimeline(transcript.value, isRunning.value ? 'running' : (childStatus.value || 'idle')))

// 运行中每秒更新耗时（头部 chip）
const now = ref(Date.now())
let ticker: number | undefined
function syncTicker() {
  if (isRunning.value && open.value && ticker === undefined) {
    ticker = window.setInterval(() => { now.value = Date.now() }, 1000)
  } else if ((!isRunning.value || !open.value) && ticker !== undefined) {
    clearInterval(ticker)
    ticker = undefined
  }
}
const elapsedText = computed(() => {
  const start = new Date(messages.value[0]?.createdAt || '').getTime()
  if (isNaN(start)) return '运行中'
  const s = Math.max(0, Math.round((now.value - start) / 1000))
  return s >= 60 ? `已运行 ${Math.floor(s / 60)} 分 ${s % 60} 秒` : `已运行 ${s} 秒`
})

async function load() {
  if (!props.sessionId) return
  loading.value = true
  loadError.value = ''
  try {
    const [rows, detail] = await Promise.all([
      getQuiet<OpsMessage[]>(`/api/opsagent/sessions/${props.sessionId}/messages?limit=200`),
      getQuiet<any>(`/api/opsagent/sessions/${props.sessionId}`).catch(() => null),
    ])
    messages.value = Array.isArray(rows) ? rows : []
    if (detail?.status) childStatus.value = detail.status
  } catch (e: any) {
    loadError.value = e?.response?.data?.error || '读取子代理详情失败'
  } finally {
    loading.value = false
    syncTicker()
  }
}
function stopPoll() {
  if (pollTimer !== undefined) {
    clearInterval(pollTimer)
    pollTimer = undefined
  }
}
function syncPoll() {
  stopPoll()
  if (props.open && isRunning.value) pollTimer = window.setInterval(load, 1500)
  syncTicker()
}
watch(() => props.open, v => {
  if (v) { messages.value = []; childStatus.value = ''; void load(); syncPoll() }
  else { stopPoll(); syncTicker() }
}, { immediate: true })
watch(() => props.sessionId, () => { if (props.open) { void load(); syncPoll() } })
watch(displayStatus, () => {
  syncPoll()
  if (props.open && !isRunning.value) void load()
})
onUnmounted(() => { stopPoll(); if (ticker !== undefined) clearInterval(ticker) })

function fmtTokens(n: number) {
  return n >= 10000 ? `${(n / 1000).toFixed(1)}k tokens` : `${n} tokens`
}
function fmtDuration(ms: number) {
  const s = Math.max(0, Math.round(ms / 1000))
  return s >= 60 ? `${Math.floor(s / 60)} 分 ${s % 60} 秒` : `${s} 秒`
}
</script>

<style>
/* a-modal 内容容器由 ant-design 生成，需全局作用域；只影响本详情弹窗 */
.ops-subagent-detail .ant-modal-content {
  padding: 0; overflow: hidden; border-radius: 16px;
  border: 1px solid var(--border-card, rgba(128, 128, 128, .22));
  box-shadow: 0 24px 64px rgba(0, 0, 0, .32);
}
.ops-subagent-detail .ant-modal-body { padding: 0; }
</style>

<style scoped>
.osad { display: flex; flex-direction: column; max-height: min(72vh, 680px); }
.osad-head {
  display: flex; align-items: center; gap: 11px; padding: 14px 18px 12px;
  border-bottom: 1px solid var(--border-card, rgba(128,128,128,.16));
  background: linear-gradient(180deg, rgba(22,119,255,.07), transparent);
  flex-shrink: 0;
}
.osad-face {
  width: 36px; height: 36px; border-radius: 50%; flex-shrink: 0;
  display: grid; place-items: center; color: #fff; font-size: 17px;
  box-shadow: 0 4px 12px rgba(0,0,0,.18), inset 0 0 0 1px rgba(255,255,255,.2);
}
.osad-face.general { background: linear-gradient(135deg, #1677ff, #6a5cff); }
.osad-face.explore { background: linear-gradient(135deg, #8b5cf6, #22c55e); }
.osad-head-main { flex: 1; min-width: 0; }
.osad-title { display: flex; align-items: baseline; gap: 8px; min-width: 0; }
.osad-type { flex-shrink: 0; font-size: 11px; font-weight: 600; color: #1677ff; }
.osad-desc { font-size: 14px; font-weight: 650; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--color-ink); }
.osad-meta { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; margin-top: 4px; font-size: 10.5px; color: var(--color-slate); }
.osad-status { display: inline-flex; align-items: center; gap: 4px; font-weight: 600; }
.osad-status.st-running { color: #1677ff; }
.osad-status.st-idle, .osad-status.st-completed { color: #22c55e; }
.osad-status.st-error, .osad-status.st-failed { color: #ef4444; }
.osad-status.st-interrupted { color: #f59e0b; }
.osad-chip { background: rgba(128,128,128,.1); border-radius: 5px; padding: 0 6px; line-height: 18px; }
.osad-icon-btn {
  flex-shrink: 0; width: 28px; height: 28px; border-radius: 7px; padding: 0;
  display: grid; place-items: center; cursor: pointer;
  border: 1px solid transparent; background: transparent; color: var(--color-slate); font-size: 13px;
}
.osad-icon-btn:hover { color: #1677ff; border-color: rgba(22,119,255,.35); background: rgba(22,119,255,.06); }
.osad-icon-btn.close:hover { color: #ef4444; border-color: rgba(239,68,68,.35); background: rgba(239,68,68,.06); }
.osad-icon-btn:disabled { opacity: .5; cursor: not-allowed; }
.osad-body { overflow-y: auto; padding: 14px 18px 12px; min-height: 180px; }
.osad-task {
  border: 1px solid rgba(139,92,246,.3); border-radius: 10px; padding: 9px 12px;
  background: rgba(139,92,246,.06); margin-bottom: 12px;
}
.osad-task-head { display: flex; align-items: center; gap: 6px; font-size: 10.5px; color: #8b5cf6; font-weight: 600; margin-bottom: 4px; }
.osad-task-text { font-size: 12px; line-height: 1.6; color: var(--color-ink); white-space: pre-wrap; word-break: break-word; }
.osad-transcript { display: flex; flex-direction: column; gap: 12px; }
.osad-note {
  font-size: 11px; color: var(--color-slate); background: rgba(128,128,128,.08);
  padding: 7px 9px; border-radius: 7px;
}
.osad-error { color: #ef4444; font-size: 12px; padding: 8px 4px; }
.osad-working {
  display: flex; align-items: center; justify-content: center; gap: 7px;
  font-size: 12px; color: #1677ff; padding: 14px 0 6px;
}
.osad-foot { font-size: 10.5px; color: var(--color-slate); text-align: center; padding: 10px 0 2px; border-top: 1px dashed var(--border-card, rgba(128,128,128,.16)); margin-top: 12px; }
</style>