<template>
  <!-- 输入框上方的后台命令状态条：host_exec 前台等待超时后转后台，命令仍在主机运行。 -->
  <div v-if="running.length" class="obj" role="status" aria-live="polite">
    <a-popover v-model:open="panelOpen" trigger="click" placement="top" :arrow="false" overlay-class-name="obj-pop">
      <template #content>
        <div class="obj-panel">
          <div class="obj-head">
            <CodeOutlined class="obj-head-ico" />
            <span class="obj-head-title">{{ t('opsagentui.backgroundJobs.title', { count: running.length }) }}</span>
            <span class="obj-head-tip">{{ t('opsagentui.backgroundJobs.tip') }}</span>
          </div>
          <div class="obj-list">
            <button
              v-for="j in running" :key="j.id" type="button" class="obj-row"
              :class="{ open: expandedId === j.id }" @click="expandedId = expandedId === j.id ? null : j.id"
            >
              <span class="obj-line">
                <LoadingOutlined spin class="obj-spin" />
                <span class="obj-id">#{{ j.id }}</span>
                <span class="obj-host">{{ j.hostName }}</span>
                <span class="obj-cmd" :title="j.command">{{ oneLine(j.command) }}</span>
                <span class="obj-time">{{ elapsed(j) }}</span>
                <span class="obj-cancel" :title="t('opsagentui.backgroundJobs.terminate')" @click.stop="doCancel(j)">
                  <PoweroffOutlined />
                </span>
              </span>
              <pre v-if="expandedId === j.id" class="obj-out">{{ j.outputTail || t('opsagentui.backgroundJobs.noOutput') }}</pre>
            </button>
          </div>
          <div class="obj-foot">
            {{ t('opsagentui.backgroundJobs.foot') }}
          </div>
        </div>
      </template>
      <button type="button" class="obj-pill" :title="t('opsagentui.backgroundJobs.viewRunning')">
        <CodeOutlined class="obj-pill-ico" />
        <span class="obj-pill-label">{{ t('opsagentui.backgroundJobs.label', { count: running.length }) }}</span>
        <span class="obj-pill-time">{{ totalElapsed }}</span>
      </button>
    </a-popover>
  </div>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { CodeOutlined, LoadingOutlined, PoweroffOutlined } from '@ant-design/icons-vue'
import type { OpsJob } from '../../store/opsagent'
import { fmtDuration } from '../../utils/format'

const { t } = useI18n()
const props = defineProps<{ jobs: OpsJob[] }>()
const emit = defineEmits<{ (e: 'cancel', job: OpsJob): void }>()

const running = computed(() => props.jobs.filter(j => j.status === 'running'))
const now = ref(Date.now())
const panelOpen = ref(false)
const expandedId = ref<number | null>(null)
let timer: number | undefined

function syncTimer() {
  if (running.value.length && timer === undefined) {
    now.value = Date.now()
    timer = window.setInterval(() => { now.value = Date.now() }, 1000)
    return
  }
  if (!running.value.length && timer !== undefined) {
    clearInterval(timer)
    timer = undefined
  }
}
watch(() => running.value.length, syncTimer, { immediate: true })
watch(running, () => {
  if (!running.value.length) { panelOpen.value = false; expandedId.value = null }
}, { deep: true })
onUnmounted(() => { if (timer !== undefined) clearInterval(timer) })

const totalElapsed = computed(() => {
  if (!running.value.length) return ''
  const oldest = running.value.reduce((a, j) => {
    const started = new Date(j.startedAt).getTime()
    return !a || started < a ? started : a
  }, 0)
  return oldest ? fmtDuration(Math.round((now.value - oldest) / 1000)) : ''
})

function oneLine(s: string) {
  return (s || '').replace(/\s+/g, ' ').trim()
}
function elapsed(j: OpsJob) {
  const start = new Date(j.startedAt).getTime()
  return isNaN(start) ? t('opsagentui.status.running') : fmtDuration(Math.round((now.value - start) / 1000))
}
function doCancel(j: OpsJob) {
  panelOpen.value = false
  emit('cancel', j)
}
</script>

<style scoped>
.obj { display: flex; justify-content: center; max-width: 860px; width: calc(100% - 32px); margin: 10px auto 0; }
.obj-pill {
  display: inline-flex; align-items: center; gap: 7px; padding: 4px 12px;
  border-radius: 999px; cursor: pointer; font-family: inherit; font-size: 11.5px; line-height: 1.5;
  border: 1px solid rgba(245, 158, 11, 0.38);
  background: linear-gradient(135deg, rgba(245, 158, 11, 0.1), rgba(139, 92, 246, 0.05));
  color: var(--color-ink);
  box-shadow: 0 4px 14px rgba(0, 0, 0, 0.1);
  transition: border-color .15s, box-shadow .15s, transform .15s;
}
.obj-pill:hover { border-color: rgba(245, 158, 11, 0.7); box-shadow: 0 5px 18px rgba(245, 158, 11, 0.18); transform: translateY(-1px); }
.obj-pill-ico { color: #f59e0b; font-size: 13px; }
.obj-pill-label { font-weight: 650; color: #b45309; }
.obj-pill-time { color: var(--color-slate); font-variant-numeric: tabular-nums; font-size: 10.5px; }
html[data-theme='dark'] .obj-pill-label { color: #fbbf24; }

.obj-panel { width: 380px; max-width: min(92vw, 380px); }
.obj-head { display: flex; align-items: center; gap: 7px; padding: 4px 6px 8px; border-bottom: 1px solid rgba(128,128,128,.16); }
.obj-head-ico { color: #f59e0b; }
.obj-head-title { font-size: 12.5px; font-weight: 650; }
.obj-head-tip { margin-left: auto; font-size: 10.5px; color: var(--color-slate); }
.obj-list { max-height: 300px; overflow-y: auto; padding: 4px 0; }
.obj-row {
  width: 100%; display: block; text-align: left; border: none; background: transparent;
  border-radius: 7px; padding: 6px 7px; cursor: pointer; font-family: inherit; color: var(--color-ink);
}
.obj-row:hover { background: rgba(245, 158, 11, 0.08); }
.obj-line { display: flex; align-items: center; gap: 7px; min-width: 0; font-size: 11.5px; }
.obj-spin { color: #f59e0b; flex-shrink: 0; }
.obj-id { flex-shrink: 0; font-family: ui-monospace, Consolas, monospace; color: #b45309; font-weight: 600; }
.obj-host { flex-shrink: 0; max-width: 94px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--color-slate); }
.obj-cmd {
  flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  font-family: ui-monospace, Consolas, monospace; color: var(--color-ink);
}
.obj-time { flex-shrink: 0; color: var(--color-slate); font-variant-numeric: tabular-nums; font-size: 10.5px; }
.obj-cancel { flex-shrink: 0; display: inline-grid; place-items: center; width: 20px; height: 20px; border-radius: 5px; color: #ef4444; }
.obj-cancel:hover { background: rgba(239, 68, 68, 0.14); }
.obj-out {
  margin: 5px 0 2px; padding: 6px 8px; border-radius: 6px; background: rgba(128, 128, 128, 0.08);
  white-space: pre-wrap; word-break: break-word; max-height: 120px; overflow: auto;
  font-size: 10.5px; line-height: 1.5; color: var(--color-slate);
  font-family: ui-monospace, Consolas, monospace;
}
.obj-foot { padding: 6px 6px 2px; border-top: 1px solid rgba(128,128,128,.16); font-size: 10.5px; color: var(--color-slate); line-height: 1.5; }

@media (max-width: 720px) {
  .obj { width: calc(100% - 20px); }
  .obj-cmd { max-width: 130px; }
}
</style>