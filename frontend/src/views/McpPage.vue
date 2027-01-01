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
        <a-button type="primary" size="small" @click="createKey">{{ t('mcp.apiKeys.generate') }}</a-button>
      </template>
      <a-alert type="info" show-icon style="margin-bottom: 12px"
        :message="t('mcp.apiKeys.scopeHint')" />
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
        </template>
      </a-table>
    </a-card>

    <a-card size="small" style="margin-bottom: 12px" class="core-tools-card">
      <template #title>{{ t('mcp.tools.coreTitle') }} <a-tag color="blue" class="title-tag">{{ coreTools.length }}</a-tag></template>
      <p class="dim-hint">{{ t('mcp.tools.coreHint') }}</p>
      <McpToolTable :tools="coreTools" />
    </a-card>

    <a-card size="small" style="margin-bottom: 12px" class="grouped-tools-card">
      <template #title>{{ t('mcp.tools.groupedTitle') }} <a-tag color="default" class="title-tag">{{ groups.length }}</a-tag></template>
      <template #extra>
        <div class="group-tools-bar">
          <a-input v-model:value="keyword" size="small" allow-clear :placeholder="t('mcp.tools.searchPlaceholder')" class="search-input" />
          <a-button size="small" @click="expandAll">{{ t('mcp.tools.expandAll') }}</a-button>
          <a-button size="small" @click="collapseAll">{{ t('mcp.tools.collapseAll') }}</a-button>
        </div>
      </template>
      <a-alert type="info" show-icon style="margin-bottom: 12px" :message="t('mcp.tools.legacyNotice')" />
      <a-empty v-if="!visibleGroups.length" :description="t('common.empty')" />
      <a-collapse v-else v-model:activeKey="expandedGroups" class="groups-collapse">
        <a-collapse-panel v-for="g in visibleGroups" :key="g.key" :class="['tool-group-panel', 'group-key-' + g.key]">
          <template #header>
            <div class="group-head">
              <strong class="group-label">{{ g.label }}</strong>
              <code class="group-key">{{ g.key }}</code>
              <a-tag :color="g.kind === 'plugin' ? 'purple' : 'blue'">{{ t(g.kind === 'plugin' ? 'mcp.tools.groupTagPlugin' : 'mcp.tools.groupTagFeature') }}</a-tag>
              <span class="dim-hint">{{ t('mcp.tools.toolCount', { count: g.tools.length }) }}</span>
            </div>
          </template>
          <p v-if="g.summary" class="group-summary">{{ g.summary }}</p>
          <div class="group-call-hint"><code>expand_tools({ "group": "{{ g.key }}" })</code></div>
          <McpToolTable :tools="g.tools" />
        </a-collapse-panel>
      </a-collapse>
    </a-card>

    <a-card v-if="legacyTools.length" size="small" style="margin-bottom: 12px" class="legacy-tools-card" :body-style="{ padding: '8px 12px' }">
      <a-collapse v-model:activeKey="legacyOpen" class="legacy-collapse">
        <a-collapse-panel key="legacy">
          <template #header>
            <span>{{ t('mcp.tools.legacyTitle') }}（{{ legacyTools.length }}）</span>
          </template>
          <McpToolTable :tools="legacyTools" />
        </a-collapse-panel>
      </a-collapse>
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
        {{ t('mcp.quick.usagePrefix') }} <code>expand_tools({ "group": "&lt;{{ t('mcp.quick.groupKeyPlaceholder') }}&gt;" })</code> {{ t('mcp.quick.usageThen') }}
        <code>call_tool({ "name": "&lt;{{ t('mcp.quick.toolName') }}&gt;", "arguments": { ... } })</code> {{ t('mcp.quick.usageSuffix') }}
      </a-typography-paragraph>
    </a-card>
  </a-card>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, onActivated, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, post, del } from '../api'
import { fmtDateTime } from '../utils/format'
import McpToolTable from '../components/McpToolTable.vue'

const { t } = useI18n()

const keys = ref<any[]>([])
const tools = ref<any[]>([])
const newKey = ref('')
const newScope = ref('read')
const keyword = ref('')
const expandedGroups = ref<string[]>([])
const legacyOpen = ref<string[]>([])
const origin = location.origin

const coreTools = computed(() => tools.value.filter(x => !x.group && !x.legacy))
const legacyTools = computed(() => tools.value.filter(x => !x.group && x.legacy))

interface ToolGroup {
  key: string
  label: string
  summary: string
  kind: 'plugin' | 'feature'
  tools: any[]
}

const allGroups = computed<ToolGroup[]>(() => {
  const byKey = new Map<string, ToolGroup>()
  for (const tool of tools.value) {
    if (!tool.group) continue
    const key = String(tool.group)
    let g = byKey.get(key)
    if (!g) {
      g = {
        key,
        label: tool.groupLabel || key,
        summary: tool.groupSummary || '',
        kind: key.startsWith('plugin:') ? 'plugin' : 'feature',
        tools: [],
      }
      byKey.set(key, g)
    }
    g.tools.push(tool)
    if (!g.label && tool.groupLabel) g.label = tool.groupLabel
    if (!g.summary && tool.groupSummary) g.summary = tool.groupSummary
  }
  return [...byKey.values()].sort((a, b) => {
    if (a.kind !== b.kind) return a.kind === 'feature' ? -1 : 1
    return a.key.localeCompare(b.key)
  })
})

function toolMatches(tool: any, q: string) {
  const actions = tool.actions ? Object.keys(tool.actions).join(' ') : ''
  return `${tool.name} ${tool.description || ''} ${tool.category || ''} ${actions}`.toLowerCase().includes(q)
}

const groups = allGroups
const visibleGroups = computed<ToolGroup[]>(() => {
  const q = keyword.value.trim().toLowerCase()
  if (!q) return allGroups.value
  const out: ToolGroup[] = []
  for (const g of allGroups.value) {
    const groupHit = `${g.key} ${g.label} ${g.summary}`.toLowerCase().includes(q)
    const matchedTools = groupHit ? g.tools : g.tools.filter(t => toolMatches(t, q))
    if (matchedTools.length) out.push({ ...g, tools: matchedTools })
  }
  return out
})

watch(keyword, v => {
  if (v.trim()) expandedGroups.value = visibleGroups.value.map(g => g.key)
})

function expandAll() { expandedGroups.value = visibleGroups.value.map(g => g.key) }
function collapseAll() { expandedGroups.value = [] }

const keyCols = computed(() => [
  { title: t('common.name'), dataIndex: 'name', key: 'name', width: 160 },
  { title: t('mcp.keys.scope'), key: 'scope', width: 100 },
  { title: t('mcp.keys.prefix'), key: 'prefix', width: 150 },
  { title: t('mcp.keys.createdAt'), dataIndex: 'createdAt', key: 'createdAt', width: 170, customRender: (o: any) => fmtDateTime(o.value, { hour12: false }) },
  { title: t('mcp.keys.lastUsed'), dataIndex: 'lastUsedAt', key: 'lastUsedAt', width: 170, customRender: (o: any) => o.value ? fmtDateTime(o.value, { hour12: false }) : t('mcp.keys.neverUsed') },
  { title: t('common.actions'), key: 'action', width: 80 },
])

const loading = ref(false)
const load = async () => {
  loading.value = true
  try {
    keys.value = await get('/api/mcp/keys')
    tools.value = await get('/api/mcp/tools')
  } finally { loading.value = false }
}
const createKey = async () => {
  const r = await post<{ key: string }>('/api/mcp/keys', { name: 'key-' + new Date().toISOString().slice(0, 10), scope: newScope.value })
  newKey.value = r.key
  message.success(t('mcp.keys.generated', { scope: newScope.value }))
  load()
}
const revoke = async (k: any) => { await del(`/api/mcp/keys/${k.id}`); load() }

onMounted(load)
onActivated(load)
</script>

<style scoped>
.title-tag { margin-left: 6px; vertical-align: middle; }
.dim-hint { font-size: 12px; color: var(--color-slate); }
p.dim-hint { margin: 0 0 10px; }
.group-tools-bar { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.search-input { width: 220px; }
.groups-collapse { background: transparent; }
.groups-collapse :deep(.ant-collapse-header) { align-items: center !important; }
.group-head { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; min-width: 0; }
.group-label { color: var(--color-ink); }
.group-key { font-size: 12px; color: var(--color-slate); }
.group-summary { margin: 0 0 6px; font-size: 12px; color: var(--color-slate); }
.group-call-hint { margin: 0 0 10px; font-size: 12px; }
.legacy-collapse { background: transparent; border: 0; }
.legacy-collapse :deep(.ant-collapse-content-box) { padding: 4px 0 0; }
@media (max-width: 767px) {
  .code-block { padding: 8px; font-size: 11px; line-height: 1.5; }
  .search-input { width: 100%; }
  .grouped-tools-card :deep(.ant-card-head-wrapper) { flex-direction: column; align-items: flex-start; gap: 8px; }
  .grouped-tools-card :deep(.ant-card-extra) { margin-left: 0; width: 100%; }
  .group-tools-bar { width: 100%; }
}
</style>
