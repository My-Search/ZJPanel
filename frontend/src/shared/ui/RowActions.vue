<script setup lang="ts">
import { DownOutlined } from '@ant-design/icons-vue'
import { useI18n } from 'vue-i18n'
const { t } = useI18n()
</script>

<template>
  <div class="row-actions">
    <slot />
    <a-dropdown :trigger="['click']" placement="bottomRight">
      <a-button size="small">{{ t('common.more') }} <DownOutlined /></a-button>
      <template #overlay><a-menu><slot name="more" /></a-menu></template>
    </a-dropdown>
  </div>
</template>

<style scoped>
.row-actions { display: flex; gap: 6px; align-items: center; flex-wrap: wrap; }
@media (pointer: coarse) { .row-actions :deep(.ant-btn) { min-height: 36px; } }
</style>
