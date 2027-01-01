<script setup lang="ts">
import { QuestionCircleOutlined } from '@ant-design/icons-vue'

defineProps<{ text: string; width?: number }>()
</script>

<template>
  <a-tooltip v-if="text" :title="text" placement="top" :overlay-style="width ? { maxWidth: width + 'px' } : undefined">
    <QuestionCircleOutlined class="help-tip" :aria-label="text" />
  </a-tooltip>
</template>

<style scoped>
.help-tip {
  margin-inline-start: 4px;
  color: var(--color-slate);
  font-size: 12px;
  cursor: help;
  opacity: 0.75;
}
.help-tip:hover { opacity: 1; }
</style>
