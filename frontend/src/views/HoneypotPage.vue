<template>
  <div class="honeypot-page host-defense">
    <a-alert v-if="failed" show-icon type="warning" :message="t('defense.fetchFailed')" />
    <template v-if="localId > 0">
      <HoneypotPanel :base="base" :host-id="localId" :honeypot="summary.data?.honeypot" :revision="revision" :loading="summary.pending" standalone @refresh="reload" />
      <PolicyEditor :base="base" :group="''" :online="true" :verified="verified" :health="health" :honeypot-supported="true" local-only @changed="reload" />
    </template>
    <a-spin v-else-if="!failed" />
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getQuiet } from '../api'
import { useResource } from '../composables/useResource'
import { policyState, type Summary } from '../features/defense/types'
import HoneypotPanel from '../features/defense/HoneypotPanel.vue'
import PolicyEditor from '../features/defense/PolicyEditor.vue'
import '../features/defense/defense.css'

const { t, locale } = useI18n()
const localId = ref(0)
const base = computed(() => `/api/hosts/${localId.value}/defense`)
const revision = ref(0)
const summary = useResource(async () => {
  if (!localId.value) return undefined as unknown as Summary
  return getQuiet<Summary>(base.value)
}, 5000, () => localId.value > 0)
const failed = computed(() => summary.phase === 'error' || summary.phase === 'stale')
const health = computed(() => summary.data?.health)
const verified = computed(() => policyState(summary.data))

async function reload() {
  revision.value++
  await summary.reload()
}

async function findLocal() {
  try {
    const hosts = await getQuiet<{ id: number; local?: boolean }[]>('/api/hosts')
    localId.value = hosts.find(h => h.local)?.id || 0
  } catch { /* 接口拦截器已提示 */ }
  if (localId.value) await summary.reload()
}

watch(locale, findLocal, { immediate: true })
</script>

<style scoped>
.honeypot-page { max-width: 1200px; }
</style>
