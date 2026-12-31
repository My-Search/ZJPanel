<template>
  <section class="def-box">
    <div class="def-bar">
      <strong>{{ t('hosts.defense.hostBan') }}</strong>
      <a-button size="small" :loading="fw.pending" :disabled="!online" @click="fw.refresh">{{ t('hosts.defense.refreshFirewall') }}</a-button>
    </div>
    <p class="def-hint">{{ t('hosts.defense.banHint') }}</p>
    <div class="def-row ban-form">
      <a-input v-model:value="ip" :placeholder="t('defense.address')" allow-clear />
      <a-select v-model:value="seconds" :options="ttl" :aria-label="t('hosts.defense.banDuration')" />
      <a-button danger :disabled="!online || !ip.trim() || saving" @click="askBan">{{ t('hosts.defense.ban') }}</a-button>
    </div>
    <a-alert v-if="!online || fw.phase === 'error' || fw.phase === 'stale' || fw.data?.statusError" type="warning" show-icon :message="fw.data?.statusError || t('hosts.defense.fwUnknown')" />
    <template v-else-if="fw.data">
      <div class="def-row">
        <strong>{{ fw.data.backend || '—' }}</strong>
        <span>{{ t('defense.firewallState', { status: fw.data.managed?.status || '—' }) }}</span>
        <StateTag v-if="fw.data.conflict || fw.data.drift" state="drift" />
        <span class="def-hint">{{ fmtDateTime(fw.data.checkedAt) }}</span>
      </div>
      <p v-if="!fw.data.bans?.length" class="def-hint">{{ t('defense.noBanEvidence') }}</p>
      <div v-for="b in fw.data.bans" :key="b.ip" class="def-line">
        <code>{{ b.ip }}</code>
        <span class="def-hint">{{ t('hosts.defense.colExpires') }} · {{ expiry(b.expires) }}</span>
        <a-button size="small" :disabled="saving" @click="target = { ip: b.ip, seconds: 0 }">{{ t('hosts.defense.unban') }}</a-button>
      </div>
    </template>
  </section>
  <a-modal :open="!!target" :title="t(target?.seconds ? 'hosts.defense.ban' : 'hosts.defense.unban')" :confirm-loading="saving" :ok-button-props="{ danger: true, disabled: !online }" @ok="apply" @cancel="target = undefined">
    <strong>{{ target?.ip }} {{ target?.seconds ? ` · ${fmtDuration(target.seconds)}` : '' }}</strong>
    <p v-if="target?.seconds">{{ t('hosts.defense.banHint') }}</p>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { del, getQuiet, post } from '../../api'
import { useResource } from '../../composables/useResource'
import { fmtDateTime, fmtDuration } from '../../utils/format'
import { validAddress } from './types'
import StateTag from './StateTag.vue'

interface Firewall {
  backend: string; drift: boolean; conflict: boolean; statusError?: string; checkedAt: string
  managed?: { status: string }; bans?: { ip: string; expires?: string }[]
}
const props = defineProps<{ hostId: number; online: boolean }>()
const emit = defineEmits<{ changed: [] }>()
const { t } = useI18n()
const ip = ref('')
const seconds = ref(3600)
const saving = ref(false)
const target = ref<{ ip: string; seconds: number }>()
const base = `/api/hosts/${props.hostId}`
const fw = useResource(() => getQuiet<Firewall>(`${base}/firewall`), 30000, () => props.online)
const ttl = computed(() => [600, 3600, 21600, 86400, 604800].map(value => ({ value, label: fmtDuration(value) })))
function expiry(value?: string) {
  return value && /^\d+s$/.test(value) ? fmtDuration(Number(value.slice(0, -1))) : value || t('hosts.defense.expiresUnknown')
}
function askBan() {
  if (!validAddress(ip.value.trim())) { message.warning(t('defense.invalidAddress')); return }
  target.value = { ip: ip.value.trim(), seconds: seconds.value }
}
async function apply() {
  if (!target.value || !props.online || saving.value) return
  const entry = target.value
  saving.value = true
  try {
    if (entry.seconds) await post(`${base}/bans`, entry, { timeout: 40000 })
    else await del(`${base}/bans/${encodeURIComponent(entry.ip)}`, { timeout: 40000 })
    message.success(t(entry.seconds ? 'hosts.defense.banned' : 'hosts.defense.unbanned', { ip: entry.ip }))
    target.value = undefined
    if (entry.seconds) ip.value = ''
    emit('changed')
    await fw.reload()
  } catch { /* 保留输入供修正 */ } finally { saving.value = false }
}
</script>

<style scoped>
.ban-form { margin: 12px 0; }
.ban-form > :first-child { flex: 1 1 230px; }
.ban-form > .ant-select { min-width: 115px; }
</style>
