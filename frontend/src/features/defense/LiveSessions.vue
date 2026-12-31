<template>
  <section class="def-box">
    <div class="def-bar"><strong>{{ t('defense.sessions') }}</strong><a-button size="small" :loading="sessions.pending" @click="sessions.refresh">{{ t('common.refresh') }}</a-button></div>
    <a-alert v-if="['error','stale'].includes(sessions.phase)" type="warning" show-icon :message="t('defense.fetchFailed')" />
    <template v-else-if="sessions.data">
      <div v-for="s in sessions.data.sessions" :key="s.tty" class="def-line">
        <strong>{{ s.user }} · {{ s.tty }}</strong><span>{{ s.source || '—' }}</span><span class="def-hint">{{ t('defense.hostTime', { time: s.since }) }}</span>
      </div>
      <div v-for="(s,i) in sessions.data.panel" :key="i" class="def-line">
        <strong>{{ t('defense.panelSession') }}</strong><span>{{ s.kind }} · {{ t('defense.clients', { n: s.clients }) }}</span><span class="def-hint">{{ fmtDateTime(s.createdAt) }}</span>
      </div>
      <span v-if="!sessions.data.sessions?.length && !sessions.data.panel?.length" class="def-hint">{{ t('defense.noSessions') }}</span>
    </template>
    <a-spin v-else />
  </section>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { useResource } from '../../composables/useResource'
import { getQuiet } from '../../api'
import { fmtDateTime } from '../../utils/format'
const props = defineProps<{ base: string }>()
const { t } = useI18n()
interface Sessions {
  sessions: { tty: string; user: string; source: string; since: string }[]
  panel: { kind: string; createdAt: string; clients: number }[]
}
const sessions = useResource(() => getQuiet<Sessions>(`${props.base}/sessions`), 15000)
</script>
