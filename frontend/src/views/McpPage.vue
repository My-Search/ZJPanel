<template>
  <a-spin :spinning="loading">
  <a-card size="small">
    <a-alert type="info" show-icon style="margin-bottom: 12px"
      :message="t('mcp.endpoint.message', { origin })"
      :description="t('mcp.endpoint.description')" />

    <a-card :title="t('mcp.apiKeys.title')" size="small" style="margin-bottom: 12px">
      <template #extra>
        <a-select v-model:value="newScope" size="small" style="width: 110px; margin-right: 8px">
          <a-select-option value="read">{{ t('mcp.apiKeys.scope.read') }}</a-select-option>
          <a-select-option value="write">{{ t('mcp.apiKeys.scope.write') }}</a-select-option>
          <a-select-option value="admin">{{ t('mcp.apiKeys.scope.admin') }}</a-select-option>
        </a-select>
        <a-checkbox v-model:checked="newAuto" style="margin-right: 8px">{{ t('mcp.apiKeys.auto') }}</a-checkbox>
        <a-button type="primary" size="small" @click="createKey">{{ t('mcp.apiKeys.generate') }}</a-button>
      </template>
      <a-alert type="info" show-icon style="margin-bottom: 12px"
        :message="t('mcp.apiKeys.scopeHint')"
        :description="t('mcp.apiKeys.autoHint')" />
      <a-alert v-if="newKey" type="success" show-icon style="margin-bottom: 12px"
        :message="t('mcp.apiKeys.newKey', { key: newKey })" />
      <a-table :data-source="keys" :columns="keyCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 760 }">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'prefix'"><code>{{ record.prefix }}…</code></template>
          <template v-else-if="column.key === 'scope'">
            <a-tag :color="record.scope === 'admin' ? 'red' : record.scope === 'write' ? 'orange' : 'green'">{{ record.scope || 'admin' }}</a-tag>
          </template>
          <template v-else-if="column.key === 'action'">
            <a-popconfirm :title="t('mcp.keys.revokeConfirm')" @confirm="revoke(record)"><a-button size="small" danger>{{ t('mcp.keys.revoke') }}</a-button></a-popconfirm>
          </template>
          <template v-else-if="column.key === 'auto'">
            <a-switch size="small" :checked="!!record.auto" :checked-children="t('mcp.apiKeys.autoOn')" :un-checked-children="t('mcp.apiKeys.autoOff')"
              @change="(checked: boolean) => toggleAuto(record, checked)" />
          </template>
        </template>
      </a-table>
    </a-card>

    <a-card :title="t('mcp.tools.title')" size="small" style="margin-bottom: 12px">
      <a-alert type="info" show-icon style="margin-bottom: 12px"
        :message="t('mcp.tools.legacyNotice')" />
      <a-table :data-source="tools" :columns="toolCols" size="small" row-key="name" :pagination="false" :scroll="{ x: 1000 }">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'owner'">
            <a-tag :color="record.owner === 'core' ? 'blue' : 'purple'">{{ record.owner === 'core' ? t('mcp.tools.owner.core') : t('mcp.tools.owner.plugin', { owner: record.owner }) }}</a-tag>
          </template>
          <template v-else-if="column.key === 'group'">
            <a-tag v-if="record.group" color="orange">{{ record.group }}</a-tag>
            <a-tag v-else color="default">{{ t('mcp.tools.group.alwaysVisible') }}</a-tag>
          </template>
          <template v-else-if="column.key === 'category'">
            <a-tag>{{ record.category || t('mcp.tools.categoryDefault') }}</a-tag>
            <a-tag v-if="record.legacy" color="default">legacy</a-tag>
          </template>
          <template v-else-if="column.key === 'actions'">
            <span v-if="record.actions && Object.keys(record.actions).length">
              {{ t('mcp.tools.actionCount', { count: Object.keys(record.actions).length }) }}
              <a-popover :title="t('mcp.tools.risk.popover')">
                <template #content>
                  <div v-for="(spec, name) in record.actions" :key="name" style="max-width: 360px">
                    <b>{{ name }}</b>
                    <a-tag v-if="spec.destructive" color="red" style="margin-left: 4px">{{ t('mcp.tools.risk.danger') }}</a-tag>
                    <a-tag v-else-if="spec.mutating" color="orange" style="margin-left: 4px">{{ t('mcp.tools.risk.write') }}</a-tag>
                    <a-tag v-else color="green" style="margin-left: 4px">{{ t('mcp.tools.risk.read') }}</a-tag>
                    <span v-if="spec.desc" style="color: #888"> {{ spec.desc }}</span>
                  </div>
                </template>
                {{ t('common.details') }}
              </a-popover>
            </span>
            <span v-else>—</span>
          </template>
        </template>
      </a-table>
    </a-card>

    <a-card v-if="groups.length" :title="t('mcp.groups.title')" size="small" style="margin-bottom: 12px">
      <a-alert type="info" show-icon style="margin-bottom: 12px"
        :message="t('mcp.groups.notice')" />
      <a-table :data-source="groups" :columns="groupCols" size="small" row-key="key" :pagination="false">
        <template #bodyCell="{ column }">
          <template v-if="column.key === 'state'"><a-tag color="blue">expand_tools</a-tag></template>
        </template>
      </a-table>
    </a-card>

    <a-card :title="t('mcp.quick.title')" size="small">
      <pre class="code-block">{
  "mcpServers": {
    "zjpanel": {
      "url": "{{ origin }}/mcp",
      "headers": { "X-Api-Key": "&lt;{{ t('mcp.quick.apiKeyPlaceholder') }}&gt;" }
    }
  }
}</pre>
      <a-typography-paragraph style="margin-top: 12px; margin-bottom: 0">
        {{ t('mcp.quick.usagePrefix') }} <code>expand_tools({ "group": "all" })</code> {{ t('mcp.quick.usageThen') }}
        <code>call_tool({ "name": "&lt;{{ t('mcp.quick.toolName') }}&gt;", "arguments": { ... } })</code> {{ t('mcp.quick.usageSuffix') }}
      </a-typography-paragraph>
    </a-card>
  </a-card>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, onActivated, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, post, del } from '../api'
import { fmtDateTime } from '../utils/format'

const { t } = useI18n()

const keys = ref<any[]>([])
const tools = ref<any[]>([])
const newKey = ref('')
const newScope = ref('read')
const newAuto = ref(false)
const origin = location.origin

const keyCols = computed(() => [
  { title: t('common.name'), dataIndex: 'name', key: 'name', width: 160 },
  { title: t('mcp.keys.scope'), key: 'scope', width: 100 },
  { title: t('mcp.apiKeys.auto'), key: 'auto', width: 150 },
  { title: t('mcp.keys.prefix'), key: 'prefix', width: 150 },
  { title: t('mcp.keys.createdAt'), dataIndex: 'createdAt', key: 'createdAt', width: 170, customRender: (o: any) => fmtDateTime(o.value, { hour12: false }) },
  { title: t('mcp.keys.lastUsed'), dataIndex: 'lastUsedAt', key: 'lastUsedAt', width: 170, customRender: (o: any) => o.value ? fmtDateTime(o.value, { hour12: false }) : t('mcp.keys.neverUsed') },
  { title: t('common.actions'), key: 'action', width: 80 },
])
const toolCols = computed(() => [
  { title: t('mcp.tools.col.name'), dataIndex: 'name', key: 'name', width: 200 },
  { title: t('mcp.tools.col.group'), key: 'group', width: 190 },
  { title: t('mcp.tools.col.owner'), key: 'owner', width: 100 },
  { title: t('mcp.tools.col.category'), key: 'category', width: 130 },
  { title: t('mcp.tools.col.actions'), key: 'actions', width: 110 },
  { title: t('mcp.tools.col.description'), dataIndex: 'description', key: 'description' },
])
const groupCols = computed(() => [
  { title: t('mcp.groups.col.key'), dataIndex: 'key', key: 'key', width: 240 },
  { title: t('mcp.groups.col.plugin'), dataIndex: 'label', key: 'label', width: 180 },
  { title: t('mcp.groups.col.toolCount'), dataIndex: 'toolCount', key: 'toolCount', width: 90 },
  { title: t('mcp.groups.col.state'), key: 'state', width: 90 },
  { title: t('mcp.groups.col.summary'), dataIndex: 'summary', key: 'summary' },
])

// 前端从全量工具目录归并组清单（/api/mcp/tools 仍返回全量，包含收纳组工具）。
const groups = computed(() => {
  const byKey = new Map<string, any>()
  const coreCount = tools.value.filter((t: any) => !t.group).length
  if (coreCount) {
    byKey.set('core', { key: 'core', label: 'Core', summary: '', toolCount: coreCount })
  }
  for (const t of tools.value) {
    if (!t.group) continue
    const g = byKey.get(t.group) || {
      key: t.group,
      label: t.groupLabel || t.group,
      summary: t.groupSummary || '',
      toolCount: 0,
    }
    g.toolCount++
    byKey.set(t.group, g)
  }
  return [...byKey.values()].sort((a, b) => String(a.key).localeCompare(String(b.key)))
})

const loading = ref(false)

const load = async () => {
  loading.value = true
  try {
    keys.value = await get('/api/mcp/keys')
    tools.value = await get('/api/mcp/tools')
  } finally { loading.value = false }
}
const createKey = async () => {
  const r = await post('/api/mcp/keys', { name: 'key-' + new Date().toISOString().slice(0, 10), scope: newScope.value, auto: newAuto.value })
  newKey.value = r.key
  message.success(t('mcp.keys.generated', { scope: newScope.value }))
  load()
}
const toggleAuto = async (k: any, checked: boolean) => {
  try {
    await post(`/api/mcp/keys/${k.id}/auto`, { auto: !!checked })
    message.success(t('mcp.apiKeys.toggleSuccess', { state: checked ? t('mcp.apiKeys.autoOn') : t('mcp.apiKeys.autoOff') }))
    load()
  } catch (e) {
    message.error(t('mcp.apiKeys.toggleFailed'))
    load()
  }
}
const revoke = async (k: any) => { await del(`/api/mcp/keys/${k.id}`); load() }

onMounted(load)
onActivated(load)
</script>

<style scoped>
@media (max-width: 767px) {
  /* 快速接入 JSON 在窄屏缩小字号，尽量一屏看到完整结构 */
  .code-block { padding: 8px; font-size: 11px; line-height: 1.5; }
}
</style>
