<template>
  <a-table :data-source="tools" :columns="cols" size="small" row-key="name" :pagination="false" :scroll="{ x: 720 }">
    <template #bodyCell="{ column, record }">
      <template v-if="column.key === 'name'">
        <code>{{ record.name }}</code>
        <a-tag v-if="record.destructive" color="red" class="mini-tag">danger</a-tag>
        <a-tag v-else-if="record.mutating" color="orange" class="mini-tag">write</a-tag>
      </template>
      <template v-else-if="column.key === 'category'">
        <a-tag>{{ record.category || t('mcp.tools.categoryDefault') }}</a-tag>
      </template>
      <template v-else-if="column.key === 'actions'">
        <span v-if="record.actions && Object.keys(record.actions).length" class="row-actions">
          {{ t('mcp.tools.actionCount', { count: Object.keys(record.actions).length }) }}
          <a-popover :title="t('mcp.tools.risk.popover')">
            <template #content>
              <div v-for="(spec, name) in record.actions" :key="name" class="action-line">
                <b>{{ name }}</b>
                <a-tag v-if="spec.destructive" color="red" class="mini-tag">{{ t('mcp.tools.risk.danger') }}</a-tag>
                <a-tag v-else-if="spec.mutating" color="orange" class="mini-tag">{{ t('mcp.tools.risk.write') }}</a-tag>
                <a-tag v-else color="green" class="mini-tag">{{ t('mcp.tools.risk.read') }}</a-tag>
                <span v-if="spec.desc" class="dim"> {{ spec.desc }}</span>
              </div>
            </template>
            {{ t('common.details') }}
          </a-popover>
        </span>
        <span v-else>—</span>
      </template>
    </template>
  </a-table>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

defineProps<{ tools: any[] }>()
const { t } = useI18n()
const cols = computed(() => [
  { title: t('mcp.tools.col.name'), dataIndex: 'name', key: 'name', width: 210 },
  { title: t('mcp.tools.col.actions'), key: 'actions', width: 110 },
  { title: t('mcp.tools.col.category'), key: 'category', width: 110 },
  { title: t('mcp.tools.col.description'), dataIndex: 'description', key: 'description' },
])
</script>

<style scoped>
.mini-tag { margin-left: 6px; }
.action-line { max-width: 360px; margin-bottom: 4px; }
.dim { color: #888; }
.row-actions { display: inline-flex; align-items: center; gap: 6px; white-space: nowrap; }
</style>
