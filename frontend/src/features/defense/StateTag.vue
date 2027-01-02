<template>
  <a-tag :color="tone" class="state-tag">
    <CheckCircleOutlined v-if="tone === 'success'" />
    <ExclamationCircleOutlined v-else-if="tone === 'warning' || tone === 'error'" />
    <MinusCircleOutlined v-else />
    {{ te(`defense.state.${state}`) ? t(`defense.state.${state}`) : state || t('defense.state.unknown') }}
  </a-tag>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { CheckCircleOutlined, ExclamationCircleOutlined, MinusCircleOutlined } from '@ant-design/icons-vue'
const { t, te } = useI18n()
const props = defineProps<{ state?: string }>()
const tone = computed(() => {
  const s = props.state || ''
  if (['critical', 'error', 'failed', 'notPersisted'].includes(s)) return 'error'
  if (['warn', 'partial', 'degraded', 'mismatch', 'stale', 'open', 'verify', 'polling'].includes(s)) return 'warning'
  if (['ok', 'ready', 'verified', 'resolved', 'running'].includes(s)) return 'success'
  if (['investigating', 'starting', 'auto', 'complete'].includes(s)) return 'processing'
  return 'default'
})
</script>

<style scoped>
.state-tag { margin: 0; display: inline-flex; align-items: center; gap: 5px; }
</style>
