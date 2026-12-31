<script setup lang="ts" generic="T extends { id: number | string }">
import { useI18n } from 'vue-i18n'

defineProps<{ rows: T[]; columns: { key: string; title: string }[]; title: string; empty?: string }>()
const { t } = useI18n()
</script>

<template>
  <a-empty v-if="!rows.length" :description="empty || t('common.empty')" />
  <div v-else class="resource-table">
    <table :aria-label="title">
      <thead><tr><th v-for="column in columns" :key="column.key" scope="col">{{ column.title }}</th><th scope="col">{{ t('common.actions') }}</th></tr></thead>
      <tbody v-for="row in rows" :key="row.id">
        <tr>
          <td v-for="column in columns" :key="column.key" :data-column="column.title"><slot :name="column.key" :row="row" /></td>
          <td class="action-cell"><slot name="actions" :row="row" /></td>
        </tr>
        <slot name="expanded" :row="row" :span="columns.length + 1" />
      </tbody>
    </table>
  </div>
</template>

<style scoped>
/* 按容器宽度切换形态，同一套行组件和弹窗，窗口缩放时不销毁编辑状态。 */
.resource-table { container-type: inline-size; min-width: 0; }
table { width: 100%; border-collapse: collapse; font-size: 13px; text-align: start; line-height: 1.55; }
th, td { padding: 10px 8px; overflow-wrap: anywhere; }
th { color: var(--color-slate); background: var(--surface-canvas); font-weight: 500; white-space: nowrap; }
td { border-bottom: 1px solid var(--border-card); }
td:first-child { font-weight: 500; }
tbody:hover { background: var(--surface-canvas); }
.action-cell { width: 1%; position: sticky; right: 0; background: var(--surface-card); }
.action-cell :deep(.row-actions) { flex-wrap: nowrap; }
@container (max-width: 670px) {
  table { display: grid; gap: 12px; }
  thead { display: none; }
  tbody { display: block; min-width: 0; padding: 12px; border-radius: var(--radius-inputs); background: var(--surface-canvas); }
  tr { display: flex; flex-wrap: wrap; gap: 6px 16px; }
  td { display: block; border: 0; padding: 0; font-size: 12px; max-width: 100%; }
  td:first-child { flex: 0 0 100%; font-size: 14px; }
  td:not(:first-child)[data-column]::before { content: attr(data-column); color: var(--color-slate); display: block; margin-bottom: 2px; }
  .action-cell { width: 100%; position: static; background: transparent; padding-top: 6px; }
  .action-cell :deep(.row-actions) { flex-wrap: wrap; }
  .action-cell :deep(.ant-btn) { min-height: 32px; }
}
</style>
