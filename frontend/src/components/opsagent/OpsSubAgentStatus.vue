<template>
  <div v-if="running.length || completed.length" class="oss" role="status" aria-live="polite">
    <!-- 运行中：每个子代理一条胶囊，点击查看实时轨迹 -->
    <button
      v-for="a in running" :key="'run-' + a.info.sessionId" type="button"
      class="oss-pill" :title="t('opsagentui.subAgent.status.viewDetail', { description: a.info.description })" @click="openDetail(a)"
    >
      <span class="oss-face">
        <OpsSubAgentGlyph :size="20" running />
      </span>
      <span class="oss-label">{{ t('opsagentui.subAgent.status.running') }}</span>
      <span class="oss-desc">{{ a.info.description }}</span>
      <span class="oss-time">{{ elapsed(a) }}</span>
    </button>

    <!-- 已完成：单个直接可点；多个用浮层列出（参考 ZCode 已完成 N 胶囊） -->
    <button
      v-if="completed.length === 1" type="button" class="oss-pill done"
      :title="t('opsagentui.subAgent.status.viewDetail', { description: completed[0].info.description })" @click="openDetail(completed[0])"
    >
      <span class="oss-face"><OpsSubAgentGlyph :size="20" /></span>
      <span class="oss-label done">{{ t('opsagentui.status.completed') }}</span>
      <span class="oss-desc">{{ completed[0].info.description }}</span>
    </button>
    <a-popover
      v-else-if="completed.length > 1" v-model:open="doneOpen" trigger="click" placement="top"
      :arrow="false" overlay-class-name="oss-done-pop"
    >
      <template #content>
        <div class="oss-done-list">
          <div class="oss-done-title">{{ t('opsagentui.subAgent.status.doneListTitle', { count: completed.length }) }}</div>
          <button
            v-for="a in completed" :key="'done-' + a.info.sessionId" type="button" class="oss-done-row"
            @click="openDetail(a); doneOpen = false"
          >
            <span class="oss-done-ico" :class="a.info.status"><CheckOutlined v-if="a.info.status === 'completed'" /><CloseOutlined v-else /></span>
            <span class="oss-done-main">
              <span class="oss-done-desc">{{ a.info.description }}</span>
              <span class="oss-done-meta">{{ typeLabel(a) }} · {{ statusLabel(a) }}<template v-if="a.info.tokens"> · {{ fmtTokens(a.info.tokens) }}</template></span>
            </span>
            <RightOutlined class="oss-done-arrow" />
          </button>
        </div>
      </template>
      <button type="button" class="oss-pill done" :title="t('opsagentui.subAgent.status.viewDone')">
        <span class="oss-faces">
          <span
            v-for="(a, i) in completed.slice(0, 3)" :key="a.info.sessionId" class="oss-face"
            :style="{ marginLeft: i ? '-6px' : '0' }"
          >
            <OpsSubAgentGlyph :size="20" />
          </span>
        </span>
        <span class="oss-label done">{{ t('opsagentui.subAgent.status.doneCount', { count: completed.length }) }}</span>
      </button>
    </a-popover>

    <OpsSubAgentModal
      v-if="active" v-model:open="detailOpen" :session-id="active.info.sessionId"
      :description="active.info.description" :type="active.info.type" :status="active.info.status"
      :tokens="active.info.tokens" :tool-uses="active.info.toolUses" :duration-ms="active.info.durationMs"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { CheckOutlined, CloseOutlined, RightOutlined } from '@ant-design/icons-vue'
import type { OpsMessage, OpsSubAgentInfo } from '../../store/opsagent'
import { fmtDuration } from '../../utils/format'
import OpsSubAgentGlyph from './OpsSubAgentGlyph.vue'
import OpsSubAgentModal from './OpsSubAgentModal.vue'

interface RecentAgent { msg: OpsMessage; info: OpsSubAgentInfo }
const { t } = useI18n()
const props = defineProps<{ running: RecentAgent[]; completed: RecentAgent[] }>()

const now = ref(Date.now())
const active = ref<RecentAgent | null>(null)
const detailOpen = ref(false)
const doneOpen = ref(false)
let timer: number | undefined

function syncTimer() {
  if (props.running.length && timer === undefined) {
    now.value = Date.now()
    timer = window.setInterval(() => { now.value = Date.now() }, 1000)
  } else if (!props.running.length && timer !== undefined) {
    clearInterval(timer)
    timer = undefined
  }
}
watch(() => props.running.length, syncTimer, { immediate: true })
// 正在查看的子代理从运行列表消失（完成）时，弹窗保持打开，由弹窗自身轮询到终态
onUnmounted(() => { if (timer !== undefined) clearInterval(timer) })

function elapsed(a: RecentAgent) {
  const start = new Date(a.msg.createdAt).getTime()
  if (isNaN(start)) return t('opsagentui.status.running')
  const s = Math.max(0, Math.round((now.value - start) / 1000))
  return fmtDuration(s)
}
function typeLabel(a: RecentAgent) {
  return a.info.type === 'Explore' ? t('opsagentui.subAgent.typeExplore') : t('opsagentui.subAgent.typeOps')
}
const statusLabelMap = computed<Record<string, string>>(() => ({
  running: t('opsagentui.status.running'),
  completed: t('opsagentui.status.completed'),
  failed: t('opsagentui.status.failed'),
  interrupted: t('opsagentui.status.interrupted'),
}))
function statusLabel(a: RecentAgent) {
  return statusLabelMap.value[a.info.status] || a.info.status
}
function fmtTokens(n: number) {
  return n >= 10000 ? `${(n / 1000).toFixed(1)}k tokens` : `${n} tokens`
}
function openDetail(a: RecentAgent) {
  active.value = a
  detailOpen.value = true
}
</script>

<style scoped>
.oss {
  display: flex; justify-content: center; align-items: center; gap: 8px; flex-wrap: wrap;
  max-width: 860px; width: calc(100% - 32px); margin: 10px auto 0;
}
.oss-pill {
  display: inline-flex; align-items: center; gap: 7px; min-width: 0;
  padding: 4px 12px 4px 6px; border-radius: 999px; cursor: pointer;
  border: 1px solid var(--border-card, rgba(128,128,128,.24));
  background: var(--surface-card, #fff); color: var(--color-ink);
  box-shadow: 0 4px 14px rgba(0,0,0,.1);
  font-family: inherit; font-size: 11.5px; line-height: 1.5;
  transition: border-color .15s, box-shadow .15s, transform .15s;
}
.oss-pill:hover { border-color: rgba(22,119,255,.5); box-shadow: 0 5px 18px rgba(22,119,255,.16); transform: translateY(-1px); }
.oss-pill.done { padding-left: 8px; }
.oss-pill.done:hover { border-color: rgba(34,197,94,.5); box-shadow: 0 5px 18px rgba(34,197,94,.14); }
.oss-face {
  position: relative; flex-shrink: 0; width: 20px; height: 20px; display: grid; place-items: center;
}
.oss-faces { display: inline-flex; align-items: center; flex-shrink: 0; }
.oss-label { flex-shrink: 0; font-weight: 650; color: #1677ff; }
.oss-label.done { color: #22c55e; }
.oss-desc {
  min-width: 0; max-width: 260px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  color: var(--color-slate);
}
.oss-time { flex-shrink: 0; font-variant-numeric: tabular-nums; color: var(--color-slate); font-size: 10.5px; }

/* 已完成多代理浮层 */
.oss-done-list { width: 300px; max-height: 280px; overflow-y: auto; padding: 2px; }
.oss-done-title { font-size: 11px; color: var(--color-slate); padding: 4px 8px 7px; }
.oss-done-row {
  width: 100%; display: flex; align-items: center; gap: 8px; text-align: left;
  border: none; background: transparent; border-radius: 7px; padding: 6px 7px;
  cursor: pointer; font-family: inherit; color: var(--color-ink);
}
.oss-done-row:hover { background: rgba(34,197,94,.09); }
.oss-done-ico {
  flex-shrink: 0; width: 19px; height: 19px; border-radius: 50%;
  display: grid; place-items: center; color: #fff; background: #22c55e; font-size: 9px;
}
.oss-done-ico.failed, .oss-done-ico.interrupted { background: #ef4444; }
.oss-done-main { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 1px; }
.oss-done-desc { font-size: 12px; font-weight: 500; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.oss-done-meta { font-size: 10px; color: var(--color-slate); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.oss-done-arrow { flex-shrink: 0; font-size: 10px; color: var(--color-slate); }

@media (max-width: 720px) {
  .oss { width: calc(100% - 20px); gap: 6px; }
  .oss-desc { max-width: 150px; }
}
</style>