<template>
  <div class="osa-wrap">
    <button type="button" class="osa" :class="'st-' + info.status" @click="detailOpen = true">
      <span class="osa-face">
        <OpsSubAgentGlyph :size="30" :running="info.status === 'running'" />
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
          <span v-if="info.toolUses" class="osa-meta">{{ t('opsagentui.subAgent.toolUses', { count: info.toolUses }) }}</span>
          <span v-if="info.tokens" class="osa-meta">{{ fmtTokens(info.tokens) }}</span>
          <span v-if="info.durationMs" class="osa-meta">{{ fmtDurationText(info.durationMs) }}</span>
          <span v-if="info.error" class="osa-err" :title="info.error">{{ info.error }}</span>
        </span>
      </span>
      <span class="osa-view">{{ t('opsagentui.subAgent.viewDetail') }} <RightOutlined /></span>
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
import { useI18n } from 'vue-i18n'
import {
  RightOutlined, LoadingOutlined, CheckCircleFilled, CloseCircleFilled, MinusCircleFilled,
} from '@ant-design/icons-vue'
import type { OpsMessage, OpsSubAgentInfo } from '../../store/opsagent'
import { subAgentOf } from './meta'
import { fmtDuration } from '../../utils/format'
import OpsSubAgentGlyph from './OpsSubAgentGlyph.vue'
import OpsSubAgentModal from './OpsSubAgentModal.vue'

const { t } = useI18n()
const props = defineProps<{ msg: OpsMessage }>()
const info = computed<OpsSubAgentInfo>(() => subAgentOf(props.msg) as OpsSubAgentInfo)
const detailOpen = ref(false)

const typeLabel = computed(() => (info.value.type === 'Explore'
  ? t('opsagentui.subAgent.typeExplore')
  : t('opsagentui.subAgent.typeOps')))
const statusMap = computed<Record<string, string>>(() => ({
  running: t('opsagentui.status.running'),
  completed: t('opsagentui.status.completed'),
  failed: t('opsagentui.status.failed'),
  interrupted: t('opsagentui.status.interrupted'),
}))
const statusLabel = computed(() => statusMap.value[info.value.status] || info.value.status)

function fmtTokens(n: number) {
  return n >= 10000 ? `${(n / 1000).toFixed(1)}k tokens` : `${n} tokens`
}
function fmtDurationText(ms: number) {
  return fmtDuration(Math.round(ms / 1000))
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
.osa-face { flex-shrink: 0; width: 30px; height: 30px; display: grid; place-items: center; }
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