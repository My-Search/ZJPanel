<template>
  <a-table
    :data-source="tools"
    :columns="cols"
    size="small"
    row-key="name"
    :pagination="false"
    :scroll="{ x: 700 }"
    class="mcp-tool-table"
  >
    <template #bodyCell="{ column, record }">
      <template v-if="column.key === 'name'">
        <div class="tool-name-cell">
          <code class="tool-name">{{ record.name }}</code>
          <span v-if="record.destructive" class="risk-badge risk-danger">{{ t('mcp.tools.risk.danger') }}</span>
          <span v-else-if="record.mutating" class="risk-badge risk-write">{{ t('mcp.tools.risk.write') }}</span>
        </div>
      </template>
      <template v-else-if="column.key === 'category'">
        <span class="category-text">{{ record.category || t('mcp.tools.categoryDefault') }}</span>
      </template>
      <template v-else-if="column.key === 'actions'">
        <a-popover
          v-if="actionCount(record)"
          trigger="click"
          placement="bottomLeft"
          :title="t('mcp.tools.risk.popover')"
          overlay-class-name="mcp-risk-popover"
        >
          <template #content>
            <div class="action-list">
              <div v-for="(spec, name) in record.actions" :key="name" class="action-line">
                <div class="action-top">
                  <code class="action-name">{{ name }}</code>
                  <span
                    class="risk-badge"
                    :class="spec.destructive ? 'risk-danger' : spec.mutating ? 'risk-write' : 'risk-read'"
                  >
                    {{ spec.destructive ? t('mcp.tools.risk.danger') : spec.mutating ? t('mcp.tools.risk.write') : t('mcp.tools.risk.read') }}
                  </span>
                </div>
                <p v-if="spec.desc" class="action-desc">{{ spec.desc }}</p>
              </div>
            </div>
          </template>
          <a-button
            type="link"
            size="small"
            class="actions-trigger"
            :aria-label="`${record.name} · ${t('mcp.tools.actionCount', { count: actionCount(record) })}`"
          >
            {{ t('mcp.tools.actionCount', { count: actionCount(record) }) }}
          </a-button>
        </a-popover>
        <span v-else class="muted-dash">—</span>
      </template>
      <template v-else-if="column.key === 'description'">
        <span class="tool-desc">{{ record.description || '—' }}</span>
      </template>
    </template>
  </a-table>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

defineProps<{ tools: any[] }>()
const { t } = useI18n()

const actionCount = (tool: any) => Object.keys(tool?.actions || {}).length

const cols = computed(() => [
  { title: t('mcp.tools.col.name'), dataIndex: 'name', key: 'name', width: 240 },
  { title: t('mcp.tools.col.actions'), key: 'actions', width: 116 },
  { title: t('mcp.tools.col.category'), key: 'category', width: 104 },
  { title: t('mcp.tools.col.description'), dataIndex: 'description', key: 'description' },
])
</script>

<style scoped>
.tool-name-cell {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}
.tool-name {
  font-family: var(--font-mono);
  font-size: 12.5px;
  font-weight: 600;
  color: var(--color-ink);
  background: transparent;
  padding: 0;
}
.category-text {
  font-size: 12.5px;
  color: var(--color-slate);
}
.tool-desc {
  font-size: 12.5px;
  line-height: 1.6;
  color: var(--color-ink);
  overflow-wrap: anywhere;
}
.muted-dash {
  color: var(--color-slate);
}
.actions-trigger {
  height: auto;
  padding: 0;
  font-size: 12px;
}
.risk-badge {
  display: inline-flex;
  align-items: center;
  padding: 0 7px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 500;
  line-height: 19px;
  white-space: nowrap;
  border: 1px solid transparent;
}
.risk-danger {
  color: var(--status-critical);
  background: rgba(220, 38, 38, 0.08);
  border-color: rgba(220, 38, 38, 0.2);
}
.risk-write {
  color: var(--status-warn);
  background: rgba(217, 119, 6, 0.09);
  border-color: rgba(217, 119, 6, 0.22);
}
.risk-read {
  color: var(--status-ok);
  background: rgba(16, 185, 129, 0.09);
  border-color: rgba(16, 185, 129, 0.22);
}
.action-list {
  max-width: 360px;
  max-height: 300px;
  overflow-y: auto;
}
.action-line + .action-line {
  margin-top: 10px;
  padding-top: 10px;
  border-top: 1px solid var(--border-card);
}
.action-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.action-name {
  font-family: var(--font-mono);
  font-size: 12px;
  font-weight: 600;
  color: var(--color-ink);
}
.action-desc {
  margin: 4px 0 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--color-slate);
}
.mcp-tool-table :deep(.ant-table-thead > tr > th) {
  font-weight: 500;
}
</style>
