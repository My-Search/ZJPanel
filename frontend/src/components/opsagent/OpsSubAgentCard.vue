<template>
  <div class="osa-wrap">
    <button type="button" class="osa" :class="'st-' + info.status" @click="detailOpen = true">
      <span class="osa-face" :class="info.type === 'Explore' ? 'explore' : 'general'">
        <RobotOutlined />
      </span>
      <span class="osa-main">
        <span class="osa-line1">
          <span class="osa-type">{{ typeLabel }}</span>
          <span class="osa-desc">{{ info.description }}</span>
        </span>
        <span class="osa-line2">
          <span class="osa-status" :class="'st-' + info.status">
            <LoadingOutlined v-if="info.status === 'running'" spin />
            <CheckCircleFilled v-else-if="info.status === 'completed'" />
            <CloseCircleFilled v-else-if="info.status === 'failed'" />
            <MinusCircleFilled v-else />
            {{ statusLabel }}
          </span>
          <span v-if="info.toolUses" class="osa-meta">工具 {{ info.toolUses }}</span>
          <span v-if="info.tokens" class="osa-meta">{{ fmtTokens(info.tokens) }}</span>
          <span v-if="info.durationMs" class="osa-meta">{{ fmtDuration(info.durationMs) }}</span>
          <span v-if="info.error" class="osa-err" :title="info.error">{{ info.error }}</span>
        </span>
      </span>
      <span class="osa-view">查看详情 <RightOutlined /></span>
    </button>

    <OpsSubAgentModal
      v-model:open="detailOpen" :session-id="info.sessionId" :description="info.description"
      :type="info.type" :status="info.status" :tokens="info.tokens" :tool-uses="info.toolUses"
      :duration-ms="info.durationMs"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  RobotOutlined, RightOutlined, LoadingOutlined, CheckCircleFilled, CloseCircleFilled, MinusCircleFilled,
} from '@ant-design/icons-vue'
import type { OpsMessage, OpsSubAgentInfo } from '../../store/opsagent'
import { subAgentOf } from './meta'
import OpsSubAgentModal from './OpsSubAgentModal.vue'

const props = defineProps<{ msg: OpsMessage }>()
const info = computed<OpsSubAgentInfo>(() => subAgentOf(props.msg) as OpsSubAgentInfo)
const detailOpen = ref(false)

const typeLabel = computed(() => (info.value.type === 'Explore' ? '探索子代理' : '运维分析子代理'))
const statusLabel = computed(() => ({
  running: '运行中', completed: '已完成', failed: '失败', interrupted: '已中断',
}[info.value.status] || info.value.status))

function fmtTokens(n: number) {
  return n >= 10000 ? `${(n / 1000).toFixed(1)}k tokens` : `${n} tokens`
}
function fmtDuration(ms: number) {
  const s = Math.max(0, Math.round(ms / 1000))
  return s >= 60 ? `${Math.floor(s / 60)} 分 ${s % 60} 秒` : `${s} 秒`
}
</script>

<style scoped>
.osa-wrap { margin: 6px 0 6px 10px; max-width: 720px; }
.osa {
  display: flex; align-items: center; gap: 10px; width: 100%;
  padding: 8px 10px; text-align: left;
  border: 1px solid rgba(22,119,255,.26); border-radius: 10px;
  background: linear-gradient(135deg, rgba(22,119,255,.07), rgba(139,92,246,.05));
  cursor: pointer; font-family: inherit; color: var(--color-ink);
  transition: border-color .15s, background .15s, box-shadow .15s;
}
.osa:hover { border-color: rgba(22,119,255,.5); box-shadow: 0 3px 12px rgba(22,119,255,.12); }
.osa.st-failed { border-color: rgba(239,68,68,.35); }
.osa.st-interrupted { border-color: rgba(245,158,11,.35); }
.osa-face {
  flex-shrink: 0; width: 30px; height: 30px; border-radius: 50%; display: grid; place-items: center;
  color: #fff; font-size: 15px; box-shadow: inset 0 0 0 1px rgba(255,255,255,.22);
}
.osa-face.general { background: linear-gradient(135deg, #1677ff, #6a5cff); }
.osa-face.explore { background: linear-gradient(135deg, #8b5cf6, #22c55e); }
.osa-main { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
.osa-line1 { display: flex; align-items: baseline; gap: 7px; min-width: 0; }
.osa-type {
  flex-shrink: 0; font-size: 10.5px; color: #1677ff; background: rgba(22,119,255,.1);
  border: 1px solid rgba(22,119,255,.24); border-radius: 5px; padding: 0 5px;
}
.osa-desc { font-size: 12.5px; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.osa-line2 { display: flex; align-items: center; gap: 8px; min-width: 0; font-size: 10.5px; color: var(--color-slate); }
.osa-status { display: inline-flex; align-items: center; gap: 4px; flex-shrink: 0; }
.osa-status.st-running { color: #1677ff; }
.osa-status.st-completed { color: #22c55e; }
.osa-status.st-failed { color: #ef4444; }
.osa-status.st-interrupted { color: #f59e0b; }
.osa-meta { flex-shrink: 0; }
.osa-err { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: #ef4444; }
.osa-view { flex-shrink: 0; display: inline-flex; align-items: center; gap: 3px; font-size: 10.5px; color: #1677ff; }
</style>