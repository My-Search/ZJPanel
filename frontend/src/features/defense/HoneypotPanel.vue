<template>
  <div class="hp-wrap">
    <div class="def-box">
      <div class="def-bar">
        <div class="def-row">
          <strong>{{ t('defense.honeypot.title') }}</strong>
          <StateTag :state="tagState" />
        </div>
        <div class="def-row">
          <a-button size="small" :loading="loading" @click="emit('refresh')"><ReloadOutlined />{{ t('common.refresh') }}</a-button>
          <a-button size="small" type="primary" ghost @click="emit('open-settings')">{{ t('defense.honeypot.openSettings') }}</a-button>
        </div>
      </div>
      <div class="def-summary hp-summary">
        <div class="def-tile static"><span>{{ t('defense.honeypot.logins') }}</span><b>{{ status?.logins ?? 0 }}</b></div>
        <div class="def-tile static"><span>{{ t('defense.honeypot.commands') }}</span><b>{{ status?.commands ?? 0 }}</b></div>
        <div class="def-tile static"><span>{{ t('defense.honeypot.httpHits') }}</span><b>{{ status?.httpHits ?? 0 }}</b></div>
        <div class="def-tile static"><span>{{ t('defense.honeypot.bans') }}</span><b>{{ status?.bans ?? 0 }}</b></div>
      </div>
      <div class="def-line">
        <span>{{ t('defense.honeypot.sshListen') }}</span><StateTag :state="sshTag" />
        <span class="def-hint">{{ status?.sshAddr || '—' }} {{ status?.sshErr || '' }}</span>
      </div>
      <div class="def-line">
        <span>{{ t('defense.honeypot.httpListen') }}</span><StateTag :state="httpTag" />
        <span class="def-hint">{{ status?.httpAddr || '—' }} {{ status?.httpErr || '' }}</span>
      </div>
      <div class="def-line">
        <span>{{ t('defense.honeypot.active') }}</span>
        <span>{{ status?.activeConns ?? 0 }} / {{ status?.activeSessions ?? 0 }}</span>
      </div>
      <div class="def-line">
        <span>{{ t('defense.honeypot.autoBan') }}</span><StateTag :state="policy?.autoBan ? 'ready' : 'disabled'" />
        <span class="def-hint">{{ policy?.autoBan ? t('defense.honeypot.autoBanHint') : t('defense.honeypot.observeOnly') }}</span>
      </div>
      <div class="def-hint">{{ local ? t('defense.honeypot.localHint') : t('defense.honeypot.remoteHint') }}</div>
    </div>
    <div class="def-box">
      <div class="def-bar">
        <strong>{{ t('defense.honeypot.events') }}</strong>
        <HelpTip :text="t('defense.honeypot.evidenceHint')" />
      </div>
      <DefenseEvents :base="base" category="honeypot" :pending-only="false" :revision="revision" @review="emit('refresh')" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { ReloadOutlined } from '@ant-design/icons-vue'
import StateTag from './StateTag.vue'
import DefenseEvents from './DefenseEvents.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import type { HoneypotOverview } from './types'

const props = defineProps<{ base: string; hostId: number; honeypot?: HoneypotOverview; revision: number; local?: boolean; online?: boolean; loading?: boolean }>()
const emit = defineEmits<{ 'open-settings': []; refresh: [] }>()
const { t } = useI18n()
const status = computed(() => props.honeypot?.status)
const policy = computed(() => props.honeypot?.policy)
const tagState = computed(() => {
  const s = status.value?.state || 'unknown'
  return s === 'partial' ? 'warn' : s
})
const sshTag = computed(() => {
  if (status.value?.sshErr) return 'error'
  return status.value?.state === 'running' ? 'running' : status.value?.state === 'disabled' ? 'disabled' : 'unknown'
})
const httpTag = computed(() => {
  if (!policy.value?.httpDecoy) return 'disabled'
  if (status.value?.httpErr) return 'error'
  return status.value?.httpDecoyOn && status.value?.state === 'running' ? 'running' : 'disabled'
})
</script>

<style scoped>
.hp-wrap { display: grid; grid-template-columns: minmax(0, 1fr); gap: 14px; }
.hp-summary { grid-template-columns: repeat(auto-fit, minmax(min(130px, 100%), 1fr)); }
.hp-summary .def-tile.static { cursor: default; }
.hp-summary .def-tile.static:hover { border-color: var(--border-card); }
</style>
