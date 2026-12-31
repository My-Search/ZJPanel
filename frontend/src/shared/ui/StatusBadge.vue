<script setup lang="ts">
import { CheckCircleOutlined, ClockCircleOutlined, CloseCircleOutlined, ExclamationCircleOutlined, InfoCircleOutlined } from '@ant-design/icons-vue'

const icons = {
  ok: CheckCircleOutlined, warn: ExclamationCircleOutlined, critical: CloseCircleOutlined,
  info: InfoCircleOutlined, muted: ClockCircleOutlined,
}
defineProps<{ tone: keyof typeof icons }>()
</script>

<template>
  <span class="status-badge" :data-tone="tone"><component :is="icons[tone]" aria-hidden="true" /><slot /></span>
</template>

<style scoped>
.status-badge {
  display: inline-flex; align-items: center; gap: 5px; width: fit-content;
  font-size: 12px; font-weight: 500; line-height: 20px; white-space: nowrap;
  color: var(--tone); border-radius: 6px; padding-inline: 7px;
  background: color-mix(in srgb, currentColor 9%, transparent);
}
</style>
