<template>
  <a-modal open :title="t('fw.historyTitle', { n: version.revision })" :width="660" @cancel="emit('close')">
    <div class="compare">
      {{ t('fw.compareWith') }}
      <a-select v-model:value="base" :options="choices" :loading="busy" style="min-width: 150px" />
      → #{{ version.revision }}
    </div>
    <PolicyChanges v-if="compare" :before="compare" :after="version" />
    <a-spin v-else-if="busy" />
    <a-alert v-if="version.status !== 'confirmed'" style="margin-top: 12px" type="info" :message="t('fw.restoreOnly')" />
    <template #footer>
      <a-button @click="emit('close')">{{ t('common.cancel') }}</a-button>
      <a-button type="primary" :disabled="!canRestore || version.status !== 'confirmed'" @click="emit('restore')">{{ t('fw.restore') }}</a-button>
    </template>
  </a-modal>
</template>
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { get } from '../../api'
import type { Bundle, Version } from './policy'
import PolicyChanges from './PolicyChanges.vue'
const props = defineProps<{ version: Version; current: Bundle; revisions: number[]; hostId: number; canRestore: boolean }>()
const emit = defineEmits<{ close: []; restore: [] }>()
const { t } = useI18n()
const base = ref(0)
const busy = ref(false)
const selected = ref<Version>()
const compare = computed(() => base.value === 0 ? props.current : selected.value)
const choices = computed(() => [{ value: 0, label: t('hosts.firewall.expected') },
  ...props.revisions.filter(n => n !== props.version.revision).map(n => ({ value: n, label: `#${n}` }))])
watch(base, async (rev, _, cleanup) => {
  selected.value = undefined
  busy.value = !!rev
  if (!rev) return
  let cancelled = false
  cleanup(() => { cancelled = true })
  try {
    const item = await get<Version>(`/api/hosts/${props.hostId}/firewall/revisions/${rev}`)
    if (!cancelled) selected.value = item
  } catch { if (!cancelled) base.value = 0 }
  finally { if (!cancelled) busy.value = false }
})
</script>
<style scoped>
.compare { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; margin-bottom: 16px; }
</style>
