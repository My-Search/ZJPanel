<template>
  <div class="mcp-page">
    <div class="load-progress" :class="{ active: loading }" aria-hidden="true"><span></span></div>

    <header class="page-hero">
      <div class="hero-copy">
        <h1 class="page-title">{{ t('mcp.hero.title') }}</h1>
        <p class="page-desc">{{ t('mcp.hero.description') }}</p>
      </div>
      <div class="hero-actions">
        <a-button :loading="loading" @click="load">
          <template #icon><ReloadOutlined /></template>
          {{ t('common.refresh') }}
        </a-button>
      </div>
    </header>

    <a-alert
      v-if="loadError"
      type="error"
      show-icon
      class="load-error-alert"
      :message="t('errors.loadFailed')"
    >
      <template #action>
        <a-button size="small" danger @click="load">{{ t('common.retry') }}</a-button>
      </template>
    </a-alert>

    <!-- 快速接入：左为端点与调用方式，右为可直接复制的客户端配置 -->
    <a-card size="small" class="mcp-card connect-card">
      <template #title>
        <div class="card-title-wrap">
          <ThunderboltOutlined class="title-icon" aria-hidden="true" />
          <h2>{{ t('mcp.connect.title') }}</h2>
        </div>
      </template>
      <div class="connect-layout">
        <div class="connect-pane endpoint-pane">
          <h3 class="pane-title">{{ t('mcp.connect.endpointTitle') }}</h3>
          <div class="endpoint-url-box">
            <span class="method-badge">POST</span>
            <code class="endpoint-url" :title="endpointUrl">{{ endpointUrl }}</code>
            <a-button size="small" class="endpoint-copy-btn" @click="copyValue(endpointUrl, 'endpoint')">
              <template #icon><CopyOutlined /></template>
              <span>{{ copiedTarget === 'endpoint' ? t('common.copied') : t('common.copy') }}</span>
            </a-button>
          </div>
          <dl class="endpoint-facts">
            <div class="fact-item">
              <dt>{{ t('mcp.connect.protocolLabel') }}</dt>
              <dd>Streamable HTTP · JSON-RPC 2.0</dd>
            </div>
            <div class="fact-item">
              <dt>{{ t('mcp.connect.authLabel') }}</dt>
              <dd><code>X-Api-Key</code> <span class="fact-or">/</span> <code>Authorization: Bearer</code></dd>
            </div>
          </dl>
          <p class="pane-hint">{{ t('mcp.connect.endpointHint') }}</p>
          <ol class="usage-steps">
            <li class="usage-step">
              <span class="step-num">1</span>
              <span class="step-text">{{ t('mcp.connect.stepDiscover') }}</span>
              <code class="inline-code">{{ discoverExample }}</code>
            </li>
            <li class="usage-step">
              <span class="step-num">2</span>
              <span class="step-text">{{ t('mcp.connect.stepInvoke') }}</span>
              <code class="inline-code">{{ invokeExample }}</code>
            </li>
          </ol>
        </div>

        <div class="connect-pane config-pane quickstart-card">
          <div class="pane-head">
            <h3 class="pane-title">{{ t('mcp.connect.configTitle') }}</h3>
            <p class="pane-hint">{{ t('mcp.connect.configHint') }}</p>
          </div>
          <div class="code-window">
            <div class="code-window-bar">
              <span class="code-file">mcp.json</span>
              <span class="code-lang">JSON</span>
              <a-button size="small" type="text" class="code-copy-btn" @click="copyValue(configJson, 'config')">
                <template #icon><component :is="copiedTarget === 'config' ? CheckOutlined : CopyOutlined" /></template>
                <span>{{ copiedTarget === 'config' ? t('common.copied') : t('common.copy') }}</span>
              </a-button>
            </div>
            <pre class="code-block config-code"><code>{{ configJson }}</code></pre>
          </div>
        </div>
      </div>
    </a-card>

    <!-- API Keys：生成入口统一收在卡片标题栏，创建与一次性密钥在弹窗内完成 -->
    <a-card id="mcp-api-keys" size="small" class="mcp-card api-keys-card">
      <template #title>
        <div class="card-title-wrap">
          <KeyOutlined class="title-icon" aria-hidden="true" />
          <h2>{{ t('mcp.apiKeys.title') }}</h2>
          <span class="count-badge">{{ keys.length }}</span>
        </div>
      </template>
      <template #extra>
        <a-button type="primary" @click="openCreateModal">
          <template #icon><PlusOutlined /></template>
          {{ t('mcp.apiKeys.generate') }}
        </a-button>
      </template>

      <div v-if="!loading && !keys.length" class="keys-empty">
        <KeyOutlined class="empty-icon" aria-hidden="true" />
        <p class="empty-title">{{ t('mcp.apiKeys.empty') }}</p>
        <p class="empty-desc">{{ t('mcp.apiKeys.emptyHint') }}</p>
      </div>
      <a-table
        v-else
        :data-source="keys"
        :columns="keyCols"
        :loading="loading && !keys.length"
        size="small"
        row-key="id"
        :pagination="false"
        :scroll="{ x: 780 }"
        class="keys-table"
      >
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'name'">
            <div class="key-name-cell">
              <KeyOutlined class="key-row-icon" aria-hidden="true" />
              <span>{{ record.name }}</span>
            </div>
          </template>
          <template v-else-if="column.key === 'scope'">
            <span class="scope-pill" :data-scope="record.scope || 'read'">{{ record.scope || 'read' }}</span>
          </template>
          <template v-else-if="column.key === 'prefix'">
            <code class="prefix-code">{{ record.prefix }}…</code>
          </template>
          <template v-else-if="column.key === 'action'">
            <a-popconfirm
              :title="t('mcp.keys.revokeConfirm')"
              :description="t('mcp.keys.revokeHint')"
              ok-type="danger"
              :ok-text="t('common.confirm')"
              :cancel-text="t('common.cancel')"
              @confirm="revoke(record)"
            >
              <a-button size="small" danger type="text" class="revoke-btn" :loading="revokingId === record.id">
                <template #icon><DeleteOutlined /></template>
                {{ t('mcp.keys.revoke') }}
              </a-button>
            </a-popconfirm>
          </template>
        </template>
      </a-table>
    </a-card>

    <!-- 工具目录：搜索全局生效；类型筛选与展开控制只属于可展开工具组 -->
    <a-card size="small" class="mcp-card catalog-card">
      <template #title>
        <div class="card-title-wrap">
          <AppstoreOutlined class="title-icon" aria-hidden="true" />
          <h2>{{ t('mcp.tools.title') }}</h2>
          <span class="count-badge">{{ tools.length }}</span>
        </div>
      </template>

      <div class="catalog-toolbar">
        <a-input
          v-model:value="keyword"
          allow-clear
          class="catalog-search"
          :placeholder="t('mcp.tools.searchPlaceholder')"
          :aria-label="t('mcp.tools.searchPlaceholder')"
        >
          <template #prefix><SearchOutlined aria-hidden="true" /></template>
        </a-input>
        <div v-if="keyword.trim()" class="search-meta" aria-live="polite">
          <span>{{ t('mcp.tools.searchResultCount', { count: matchedToolTotal }) }}</span>
          <a-button type="link" size="small" @click="keyword = ''">{{ t('mcp.tools.clearSearch') }}</a-button>
        </div>
      </div>

      <div v-if="visibleCoreTools.length" class="tool-section core-tools-card">
        <div class="tool-section-head">
          <div class="tool-section-heading">
            <h3 class="tool-section-title">
              {{ t('mcp.tools.coreTitle') }}
              <span class="count-badge">{{ visibleCoreTools.length }}</span>
            </h3>
            <p class="tool-section-hint">{{ t('mcp.tools.coreHint') }}</p>
          </div>
        </div>
        <McpToolTable :tools="visibleCoreTools" />
      </div>

      <div v-if="visibleGroups.length" class="tool-section grouped-tools-card">
        <div class="tool-section-head">
          <div class="tool-section-heading">
            <h3 class="tool-section-title">
              {{ t('mcp.tools.groupedTitle') }}
              <span class="count-badge">{{ visibleGroups.length }}</span>
            </h3>
            <p class="tool-section-hint">{{ t('mcp.tools.groupsHint') }}</p>
          </div>
          <div class="group-tools-bar">
            <a-radio-group v-model:value="groupKind" size="small" class="group-kind-filter" :aria-label="t('mcp.tools.groupedTitle')">
              <a-radio-button value="all">{{ t('mcp.tools.filterAll') }}</a-radio-button>
              <a-radio-button value="feature">{{ t('mcp.tools.groupTagFeature') }}</a-radio-button>
              <a-radio-button value="plugin">{{ t('mcp.tools.groupTagPlugin') }}</a-radio-button>
            </a-radio-group>
            <a-button size="small" @click="expandAll">{{ t('mcp.tools.expandAll') }}</a-button>
            <a-button size="small" @click="collapseAll">{{ t('mcp.tools.collapseAll') }}</a-button>
          </div>
        </div>
        <a-collapse v-model:activeKey="expandedGroups" class="groups-collapse">
          <a-collapse-panel v-for="g in visibleGroups" :key="g.key" :class="['tool-group-panel', 'group-key-' + g.key]">
            <template #header>
              <div class="group-head">
                <span class="group-kind-icon" :data-kind="g.kind" aria-hidden="true">
                  <AppstoreOutlined v-if="g.kind === 'feature'" />
                  <DeploymentUnitOutlined v-else />
                </span>
                <div class="group-head-text">
                  <strong class="group-label">{{ g.label }}</strong>
                  <code class="group-key">{{ g.key }}</code>
                </div>
                <span class="kind-tag" :data-kind="g.kind">
                  {{ t(g.kind === 'plugin' ? 'mcp.tools.groupTagPlugin' : 'mcp.tools.groupTagFeature') }}
                </span>
                <span class="group-count">{{ t('mcp.tools.toolCount', { count: g.tools.length }) }}</span>
              </div>
            </template>
            <p v-if="g.summary" class="group-summary">{{ g.summary }}</p>
            <div class="group-call-bar">
              <span class="call-label">{{ t('mcp.tools.callLabel') }}</span>
              <code>{{ expandCommand(g.key) }}</code>
              <a-button type="text" size="small" class="call-copy-btn" @click="copyValue(expandCommand(g.key), 'cmd-' + g.key)">
                <template #icon><component :is="copiedTarget === 'cmd-' + g.key ? CheckOutlined : CopyOutlined" /></template>
                <span>{{ copiedTarget === 'cmd-' + g.key ? t('common.copied') : t('common.copy') }}</span>
              </a-button>
            </div>
            <McpToolTable :tools="g.tools" />
          </a-collapse-panel>
        </a-collapse>
      </div>

      <div v-if="keyword.trim() && matchedToolTotal === 0" class="tools-empty-state">
        <SearchOutlined class="empty-icon" aria-hidden="true" />
        <h3>{{ t('mcp.tools.noResults') }}</h3>
        <p>{{ t('mcp.tools.noResultsHint', { keyword: keyword.trim() }) }}</p>
        <a-button @click="keyword = ''">{{ t('mcp.tools.clearSearch') }}</a-button>
      </div>
    </a-card>

    <a-modal
      v-model:open="createOpen"
      :title="t('mcp.apiKeys.createTitle')"
      :width="500"
      :mask-closable="false"
      :footer="null"
      @cancel="closeCreateModal"
    >
      <template v-if="!newKey">
        <div class="key-modal-field">
          <label class="field-label" for="mcp-key-name">{{ t('mcp.apiKeys.nameLabel') }}</label>
          <a-input
            id="mcp-key-name"
            ref="keyNameInputRef"
            v-model:value="newKeyName"
            :maxlength="64"
            :placeholder="t('mcp.apiKeys.namePlaceholder')"
            :status="keyNameError ? 'error' : undefined"
            :aria-invalid="keyNameError ? 'true' : undefined"
            aria-describedby="mcp-key-name-feedback"
            allow-clear
            @press-enter="createKey"
          />
          <p v-if="keyNameError" id="mcp-key-name-feedback" class="field-error" role="alert">
            <WarningOutlined aria-hidden="true" />
            <span>{{ keyNameError }}</span>
          </p>
        </div>

        <div class="key-modal-field">
          <span class="field-label">{{ t('mcp.apiKeys.scopeLabel') }}</span>
          <a-radio-group v-model:value="newScope" class="scope-option-group" :aria-label="t('mcp.apiKeys.scopeLabel')">
            <a-radio v-for="scope in scopeOptions" :key="scope" :value="scope" class="scope-option" :data-scope="scope">
              <span class="scope-option-body">
                <span class="scope-option-title">
                  <i class="scope-dot" aria-hidden="true"></i>
                  <code>{{ scope }}</code>
                  <span class="scope-option-name">{{ t('mcp.apiKeys.scope.' + scope) }}</span>
                </span>
                <span class="scope-option-desc">{{ t('mcp.apiKeys.scopeDesc.' + scope) }}</span>
              </span>
            </a-radio>
          </a-radio-group>
          <p class="scope-footnote">{{ t('mcp.apiKeys.scopeHint') }}</p>
        </div>

        <div class="modal-actions">
          <a-button @click="closeCreateModal">{{ t('common.cancel') }}</a-button>
          <a-button type="primary" :loading="creatingKey" @click="createKey">
            <template #icon><PlusOutlined /></template>
            {{ t('mcp.apiKeys.generate') }}
          </a-button>
        </div>
      </template>

      <div v-else class="new-key-panel" role="status" aria-live="polite">
        <div class="new-key-head">
          <CheckCircleFilled class="ok-icon" aria-hidden="true" />
          <strong>{{ t('mcp.apiKeys.newKeyTitle') }}</strong>
        </div>
        <p class="new-key-hint">{{ t('mcp.apiKeys.newKeyHint') }}</p>
        <code class="new-key-secret">{{ newKey }}</code>
        <div class="new-key-actions">
          <a-button @click="copyValue(newKey, 'new-key')">
            <template #icon><component :is="copiedTarget === 'new-key' ? CheckOutlined : CopyOutlined" /></template>
            <span>{{ copiedTarget === 'new-key' ? t('common.copied') : t('mcp.apiKeys.copyKey') }}</span>
          </a-button>
          <a-button type="primary" @click="copyValue(configWithKeyJson, 'config-key')">
            <template #icon><component :is="copiedTarget === 'config-key' ? CheckOutlined : CopyOutlined" /></template>
            <span>{{ copiedTarget === 'config-key' ? t('common.copied') : t('mcp.apiKeys.copyConfig') }}</span>
          </a-button>
        </div>
        <div class="new-key-result-footer">
          <a-button @click="closeCreateModal">{{ t('mcp.apiKeys.done') }}</a-button>
        </div>
      </div>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onActivated, onDeactivated, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import {
  AppstoreOutlined,
  CheckCircleFilled,
  CheckOutlined,
  CopyOutlined,
  DeleteOutlined,
  DeploymentUnitOutlined,
  KeyOutlined,
  PlusOutlined,
  ReloadOutlined,
  SearchOutlined,
  ThunderboltOutlined,
  WarningOutlined,
} from '@ant-design/icons-vue'
import { get, post, del } from '../api'
import { fmtDateTime } from '../utils/format'
import { copyText } from '../utils/clipboard'
import McpToolTable from '../components/McpToolTable.vue'

interface ApiKeyItem {
  id: number | string
  name: string
  prefix: string
  scope?: string
  createdAt?: string
  lastUsedAt?: string | null
}

interface McpTool {
  name: string
  description?: string
  category?: string
  group?: string
  groupLabel?: string
  groupSummary?: string
  mutating?: boolean
  destructive?: boolean
  actions?: Record<string, { mutating?: boolean; destructive?: boolean; desc?: string }> | null
}

interface ToolGroup {
  key: string
  label: string
  summary: string
  kind: 'plugin' | 'feature'
  tools: McpTool[]
}

const { t } = useI18n()

const scopeOptions = ['read', 'write', 'admin'] as const

const keys = ref<ApiKeyItem[]>([])
const tools = ref<McpTool[]>([])
const createOpen = ref(false)
const newKey = ref('')
const newKeyName = ref(defaultKeyName())
const newScope = ref('read')
const keyNameError = ref('')
const creatingKey = ref(false)
const revokingId = ref<number | string | null>(null)
const keyNameInputRef = ref<any>(null)
const keyword = ref('')
const groupKind = ref<'all' | 'feature' | 'plugin'>('all')
const expandedGroups = ref<string[]>([])
const loading = ref(false)
const loadError = ref(false)
const copiedTarget = ref('')
const origin = location.origin
let copyTimer: ReturnType<typeof setTimeout> | undefined

const endpointUrl = `${origin}/mcp`
const discoverExample = 'expand_tools({"group":"site"})'
const invokeExample = 'call_tool({"name":"tool_name","arguments":{...}})'

function buildConfig(apiKey: string) {
  return [
    '{',
    '  "mcpServers": {',
    '    "zjpanel": {',
    `      "url": ${JSON.stringify(endpointUrl)},`,
    `      "headers": { "X-Api-Key": ${JSON.stringify(apiKey)} }`,
    '    }',
    '  }',
    '}',
  ].join('\n')
}

const configJson = computed(() => buildConfig(`<${t('mcp.connect.apiKeyPlaceholder')}>`))
const configWithKeyJson = computed(() => (newKey.value ? buildConfig(newKey.value) : ''))

function defaultKeyName() {
  return 'key-' + new Date().toISOString().slice(0, 10)
}

const coreTools = computed(() => tools.value.filter(x => !x.group))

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
  }
  return [...byKey.values()].sort((a, b) => {
    if (a.kind !== b.kind) return a.kind === 'feature' ? -1 : 1
    return a.key.localeCompare(b.key)
  })
})

function toolMatches(tool: McpTool, q: string) {
  const actions = tool.actions ? Object.keys(tool.actions).join(' ') : ''
  return `${tool.name} ${tool.description || ''} ${tool.category || ''} ${actions}`.toLowerCase().includes(q)
}

const visibleCoreTools = computed(() => {
  const q = keyword.value.trim().toLowerCase()
  if (!q) return coreTools.value
  return coreTools.value.filter(x => toolMatches(x, q))
})

const visibleGroups = computed<ToolGroup[]>(() => {
  const q = keyword.value.trim().toLowerCase()
  const out: ToolGroup[] = []
  for (const g of allGroups.value) {
    if (groupKind.value !== 'all' && g.kind !== groupKind.value) continue
    if (!q) {
      out.push(g)
      continue
    }
    const groupHit = `${g.key} ${g.label} ${g.summary}`.toLowerCase().includes(q)
    const matchedTools = groupHit ? g.tools : g.tools.filter(tool => toolMatches(tool, q))
    if (matchedTools.length) out.push({ ...g, tools: matchedTools })
  }
  return out
})

const matchedToolTotal = computed(() =>
  visibleCoreTools.value.length
  + visibleGroups.value.reduce((sum, g) => sum + g.tools.length, 0),
)

watch([keyword, groupKind], ([kw]) => {
  if (kw.trim()) expandedGroups.value = visibleGroups.value.map(g => g.key)
})

function expandCommand(key: string) {
  return `expand_tools({"group":"${key}"})`
}

function expandAll() {
  expandedGroups.value = visibleGroups.value.map(g => g.key)
}
function collapseAll() {
  expandedGroups.value = []
}

function openCreateModal() {
  newKey.value = ''
  newKeyName.value = defaultKeyName()
  newScope.value = 'read'
  keyNameError.value = ''
  copiedTarget.value = ''
  createOpen.value = true
  nextTick(() => keyNameInputRef.value?.focus?.())
}

function closeCreateModal() {
  createOpen.value = false
  newKey.value = ''
  keyNameError.value = ''
  copiedTarget.value = ''
}

async function copyValue(value: string, target: string) {
  if (await copyText(value)) {
    copiedTarget.value = target
    clearTimeout(copyTimer)
    copyTimer = setTimeout(() => { copiedTarget.value = '' }, 1800)
  } else {
    message.error(t('mcp.copyFailed'))
  }
}

const keyCols = computed(() => [
  { title: t('common.name'), dataIndex: 'name', key: 'name', width: 190 },
  { title: t('mcp.keys.scope'), key: 'scope', width: 105 },
  { title: t('mcp.keys.prefix'), key: 'prefix', width: 140 },
  { title: t('mcp.keys.createdAt'), dataIndex: 'createdAt', key: 'createdAt', width: 175, customRender: (o: any) => fmtDateTime(o.value, { hour12: false }) },
  { title: t('mcp.keys.lastUsed'), dataIndex: 'lastUsedAt', key: 'lastUsedAt', width: 165, customRender: (o: any) => o.value ? fmtDateTime(o.value, { hour12: false }) : t('mcp.keys.neverUsed') },
  { title: t('common.actions'), key: 'action', width: 105 },
])

const load = async () => {
  if (loading.value) return
  loading.value = true
  loadError.value = false
  try {
    const [k, list] = await Promise.all([get<ApiKeyItem[]>('/api/mcp/keys'), get<McpTool[]>('/api/mcp/tools')])
    keys.value = Array.isArray(k) ? k : []
    tools.value = Array.isArray(list) ? list : []
  } catch {
    loadError.value = true
  } finally {
    loading.value = false
  }
}

const createKey = async () => {
  if (creatingKey.value) return
  const name = newKeyName.value.trim()
  if (!name) {
    keyNameError.value = t('mcp.apiKeys.nameRequired')
    keyNameInputRef.value?.focus?.()
    return
  }
  keyNameError.value = ''
  creatingKey.value = true
  try {
    const r = await post<{ key: string }>('/api/mcp/keys', { name, scope: newScope.value })
    newKey.value = r.key
    newKeyName.value = defaultKeyName()
    await load()
  } catch {
    // 拦截器已统一提示错误，保留用户输入以便修正后重试
  } finally {
    creatingKey.value = false
  }
}

watch(newKeyName, () => { if (keyNameError.value) keyNameError.value = '' })

const revoke = async (k: ApiKeyItem) => {
  revokingId.value = k.id
  try {
    await del(`/api/mcp/keys/${k.id}`)
    message.success(t('mcp.keys.revoked'))
    await load()
  } catch {
    // 拦截器已统一提示错误
  } finally {
    revokingId.value = null
  }
}

let activatedOnce = false
onMounted(() => { void load() })
onActivated(() => {
  if (activatedOnce) void load()
  activatedOnce = true
})
onDeactivated(() => { if (createOpen.value) closeCreateModal() })
onUnmounted(() => clearTimeout(copyTimer))
</script>

<style scoped>
.mcp-page {
  position: relative;
  display: flex;
  flex-direction: column;
  gap: 16px;
  width: 100%;
  max-width: 1560px;
  min-width: 0;
  margin: 0 auto;
}

.load-progress {
  position: absolute;
  top: -16px;
  left: 0;
  right: 0;
  height: 2px;
  overflow: hidden;
  opacity: 0;
  transition: opacity var(--motion-fast);
  pointer-events: none;
}
.load-progress.active { opacity: 1; }
.load-progress span {
  display: block;
  width: 36%;
  height: 100%;
  border-radius: 2px;
  background: var(--color-corporate-blue);
  animation: mcp-loading-slide 1.1s ease-in-out infinite;
}
@keyframes mcp-loading-slide {
  from { transform: translateX(-100%); }
  to { transform: translateX(380%); }
}

/* ---------- 页头：标题与说明，刷新为次级操作 ---------- */
.page-hero {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 16px;
  min-width: 0;
  padding: 4px 2px 0;
}
.hero-copy { min-width: 0; max-width: 100%; }
.page-title {
  margin: 0 0 6px;
  font-size: 24px;
  line-height: 1.3;
  font-weight: 650;
  letter-spacing: -0.02em;
  color: var(--color-ink);
}
.page-desc {
  margin: 0;
  max-width: 960px;
  font-size: 13.5px;
  line-height: 1.65;
  color: var(--color-slate);
}
.hero-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}
.hero-actions :deep(.ant-btn) { height: 34px; }

.load-error-alert :deep(.ant-alert-action) { align-self: center; }

/* ---------- 同级卡片共用一套尺寸与标题规格 ---------- */
.mcp-card {
  min-width: 0;
  max-width: 100%;
  border-color: var(--border-card);
  background: var(--surface-card);
}
.mcp-card :deep(.ant-card-head),
.mcp-card :deep(.ant-card-head-wrapper),
.mcp-card :deep(.ant-card-head-title),
.mcp-card :deep(.ant-card-extra) { min-width: 0; }
.mcp-card :deep(.ant-card-head) {
  min-height: 52px;
  padding: 0 20px;
  border-bottom-color: var(--border-card);
}
.mcp-card :deep(.ant-card-head-title) {
  padding: 14px 0;
  font-weight: 600;
}
.mcp-card :deep(.ant-card-extra) { padding: 10px 0; }
.mcp-card :deep(.ant-card-body) { padding: 20px; min-width: 0; }

.card-title-wrap {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
}
.card-title-wrap h2 {
  margin: 0;
  font-size: 15px;
  line-height: 1.4;
  font-weight: 600;
  color: var(--color-ink);
}
.title-icon { color: var(--color-corporate-blue); font-size: 15px; }
.count-badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 22px;
  height: 22px;
  padding: 0 7px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 600;
  line-height: 1;
  color: var(--color-corporate-blue);
  background: var(--bg-selected);
}

/* ---------- 快速接入：左端点 / 右配置 ---------- */
.connect-layout {
  display: grid;
  grid-template-columns: minmax(0, 1.06fr) minmax(0, 1fr);
  min-width: 0;
}
.connect-pane { min-width: 0; display: flex; flex-direction: column; }
.endpoint-pane { padding-right: 24px; }
.config-pane {
  padding-left: 24px;
  border-left: 1px solid var(--border-card);
}
.pane-title {
  margin: 0;
  font-size: 13px;
  line-height: 1.5;
  font-weight: 600;
  color: var(--color-ink);
}
.pane-hint {
  margin: 6px 0 0;
  font-size: 12.5px;
  line-height: 1.65;
  color: var(--color-slate);
}

.endpoint-url-box {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-top: 12px;
  padding: 8px 8px 8px 12px;
  border-radius: 8px;
  background: var(--surface-canvas);
  border: 1px solid var(--border-card);
}
.method-badge {
  flex: none;
  padding: 2px 7px;
  border-radius: 5px;
  font-family: var(--font-mono);
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.04em;
  color: var(--status-ok);
  background: rgba(16, 185, 129, 0.11);
}
.endpoint-url {
  flex: 1;
  min-width: 0;
  overflow-x: auto;
  white-space: nowrap;
  font-family: var(--font-mono);
  font-size: 13px;
  font-weight: 600;
  color: var(--color-ink);
  background: transparent;
  scrollbar-width: none;
}
.endpoint-copy-btn { flex: none; }

.endpoint-facts {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  margin: 14px 0 0;
}
.fact-item { min-width: 0; }
.fact-item dt {
  margin-bottom: 3px;
  font-size: 12px;
  color: var(--color-slate);
}
.fact-item dd {
  margin: 0;
  font-size: 12.5px;
  font-weight: 500;
  color: var(--color-ink);
  overflow-wrap: anywhere;
}
.fact-item code {
  font-family: var(--font-mono);
  font-size: 11.5px;
  color: var(--color-ink);
  background: transparent;
  padding: 0;
}
.fact-or { color: var(--color-slate); }

.usage-steps {
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin: 14px 0 0;
  padding: 0;
}
.usage-step {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
  max-width: 100%;
  font-size: 12.5px;
  color: var(--color-slate);
}
.step-num {
  width: 20px;
  height: 20px;
  border-radius: 50%;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: none;
  font-size: 11px;
  font-weight: 600;
  color: var(--color-corporate-blue);
  background: var(--bg-selected);
}
.step-text { color: var(--color-ink); font-weight: 500; }
.inline-code {
  font-family: var(--font-mono);
  font-size: 11.5px;
  padding: 2px 7px;
  border-radius: 6px;
  color: var(--color-ink);
  background: var(--surface-canvas);
  border: 1px solid var(--border-card);
  max-width: 100%;
  overflow-x: auto;
}

.config-pane .code-window { margin-top: 12px; }
.code-window {
  min-width: 0;
  max-width: 100%;
  border-radius: 10px;
  overflow: hidden;
  border: 1px solid #1e293b;
  background: #0f172a;
}
.code-window-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 5px 8px 5px 14px;
  background: #1e293b;
  font-size: 12px;
  color: #cbd5e1;
}
.code-file { font-family: var(--font-mono); font-weight: 600; }
.code-lang { font-size: 11px; color: #94a3b8; letter-spacing: 0.04em; }
.code-copy-btn { margin-left: auto; height: 26px; padding: 0 8px; font-size: 12px; color: #cbd5e1; }
.code-copy-btn:hover { color: #fff; background: rgba(255, 255, 255, 0.08); }
.config-code.code-block {
  margin: 0;
  padding: 14px 16px;
  border: 0;
  border-radius: 0;
  background: #0f172a;
  color: #e2e8f0;
  font-family: var(--font-mono);
  font-size: 12.5px;
  line-height: 1.65;
  overflow-x: auto;
}

/* ---------- API Keys ---------- */
.key-name-cell {
  display: flex;
  align-items: center;
  gap: 8px;
  font-weight: 500;
  color: var(--color-ink);
  min-width: 0;
}
.key-name-cell span { overflow-wrap: anywhere; }
.key-row-icon { color: var(--color-slate); font-size: 13px; flex: none; }
.scope-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 1px 9px;
  border-radius: 999px;
  font-family: var(--font-mono);
  font-size: 12px;
  font-weight: 500;
  border: 1px solid transparent;
}
.scope-pill::before {
  content: '';
  width: 6px;
  height: 6px;
  border-radius: 50%;
}
.scope-pill[data-scope='read'] {
  color: var(--status-ok);
  background: rgba(16, 185, 129, 0.08);
  border-color: rgba(16, 185, 129, 0.2);
}
.scope-pill[data-scope='read']::before { background: var(--status-ok); }
.scope-pill[data-scope='write'] {
  color: var(--status-warn);
  background: rgba(217, 119, 6, 0.09);
  border-color: rgba(217, 119, 6, 0.2);
}
.scope-pill[data-scope='write']::before { background: var(--status-warn); }
.scope-pill[data-scope='admin'] {
  color: var(--status-critical);
  background: rgba(220, 38, 38, 0.08);
  border-color: rgba(220, 38, 38, 0.2);
}
.scope-pill[data-scope='admin']::before { background: var(--status-critical); }
.prefix-code {
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--color-slate);
  background: transparent;
}
.revoke-btn { min-height: 30px; padding-inline: 8px; }

.keys-empty,
.tools-empty-state {
  padding: 32px 16px;
  text-align: center;
  border: 1px dashed var(--border-card);
  border-radius: 10px;
  background: var(--surface-canvas);
}
.empty-icon { font-size: 28px; color: var(--color-slate); }
.empty-title { margin: 10px 0 4px; font-size: 14px; font-weight: 600; color: var(--color-ink); }
.empty-desc { margin: 0; font-size: 12.5px; color: var(--color-slate); }

/* ---------- 生成 Key 弹窗 ---------- */
.key-modal-field + .key-modal-field { margin-top: 16px; }
.field-label {
  display: block;
  margin-bottom: 6px;
  font-size: 12.5px;
  font-weight: 500;
  color: var(--color-ink);
}
.field-error {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 6px 0 0;
  font-size: 12px;
  color: var(--status-critical);
}
.scope-option-group {
  display: flex;
  flex-direction: column;
  gap: 8px;
  width: 100%;
}
.scope-option {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  width: 100%;
  margin: 0;
  padding: 10px 12px;
  border: 1px solid var(--border-card);
  border-radius: 8px;
  background: var(--surface-card);
  transition: border-color var(--motion-fast), background-color var(--motion-fast);
}
.scope-option:hover { border-color: var(--border-input); }
.scope-option.ant-radio-wrapper-checked {
  border-color: var(--color-action-blue);
  background: var(--bg-selected);
}
.scope-option :deep(.ant-radio) { margin-top: 2px; }
.scope-option :deep(.ant-radio + span) { flex: 1; min-width: 0; padding-inline-end: 0; display: flex; }
.scope-option-body { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
.scope-option-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 500;
  color: var(--color-ink);
}
.scope-option-title code {
  font-family: var(--font-mono);
  font-size: 12px;
  font-weight: 600;
  color: var(--color-ink);
  background: transparent;
  padding: 0;
}
.scope-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  display: inline-block;
  flex: none;
}
.scope-option[data-scope='read'] .scope-dot { background: var(--status-ok); }
.scope-option[data-scope='write'] .scope-dot { background: var(--status-warn); }
.scope-option[data-scope='admin'] .scope-dot { background: var(--status-critical); }
.scope-option-desc {
  font-size: 12.5px;
  line-height: 1.5;
  color: var(--color-slate);
}
.scope-footnote {
  margin: 10px 0 0;
  font-size: 12px;
  line-height: 1.6;
  color: var(--color-slate);
}
.modal-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 20px;
}

.new-key-panel { display: flex; flex-direction: column; }
.new-key-head {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 14px;
  color: var(--color-ink);
}
.ok-icon { color: var(--status-ok); font-size: 16px; }
.new-key-hint {
  margin: 6px 0 0;
  font-size: 12.5px;
  line-height: 1.6;
  color: var(--color-slate);
}
.new-key-secret {
  display: block;
  margin-top: 12px;
  padding: 10px 12px;
  border-radius: 8px;
  border: 1px solid var(--border-card);
  background: var(--surface-canvas);
  font-family: var(--font-mono);
  font-size: 12.5px;
  font-weight: 600;
  color: var(--color-ink);
  overflow-x: auto;
  white-space: nowrap;
}
.new-key-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 12px;
}
.new-key-result-footer {
  display: flex;
  justify-content: flex-end;
  margin-top: 16px;
}

/* ---------- 工具目录 ---------- */
.catalog-toolbar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 10px 12px;
  margin-bottom: 18px;
}
.catalog-search {
  flex: 0 1 420px;
  width: 420px;
  max-width: 100%;
  min-width: 0;
}
.catalog-search :deep(.ant-input-affix-wrapper) { height: 36px; border-radius: 8px; }
.search-meta {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--color-slate);
}
.search-meta :deep(.ant-btn) { padding-inline: 2px; }

.tool-section { min-width: 0; }
.tool-section + .tool-section {
  margin-top: 20px;
  padding-top: 20px;
  border-top: 1px solid var(--border-card);
}
.tool-section-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 10px 16px;
  min-width: 0;
  margin-bottom: 12px;
}
.tool-section-heading { flex: 1 1 260px; min-width: 0; }
.tool-section-title {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin: 0;
  font-size: 14px;
  font-weight: 600;
  color: var(--color-ink);
}
.tool-section-hint {
  margin: 4px 0 0;
  font-size: 12.5px;
  line-height: 1.6;
  color: var(--color-slate);
}
.group-tools-bar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 8px;
  min-width: 0;
  max-width: 100%;
}
.group-tools-bar :deep(.ant-radio-group) { max-width: 100%; }

.groups-collapse {
  background: transparent;
  border: 0;
}
.groups-collapse :deep(.ant-collapse-item) {
  margin-bottom: 10px;
  border: 1px solid var(--border-card) !important;
  border-radius: 10px !important;
  overflow: hidden;
  background: var(--surface-card);
}
.groups-collapse :deep(.ant-collapse-item:last-child) { margin-bottom: 0; }
.groups-collapse :deep(.ant-collapse-header) {
  align-items: center !important;
  padding: 12px 14px !important;
  transition: background-color var(--motion-fast);
}
.groups-collapse :deep(.ant-collapse-header-text) { flex: 1; min-width: 0; }
.groups-collapse :deep(.ant-collapse-header:hover) { background: var(--surface-canvas); }
.groups-collapse :deep(.ant-collapse-header:focus-visible) {
  outline: 2px solid var(--color-action-blue);
  outline-offset: -2px;
  border-radius: 8px;
}
.groups-collapse :deep(.ant-collapse-content) { border-top: 1px solid var(--border-card); }
.groups-collapse :deep(.ant-collapse-content-box) { padding: 14px 16px 16px !important; }

.group-head {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
}
.group-kind-icon {
  width: 28px;
  height: 28px;
  border-radius: 7px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex: none;
  font-size: 15px;
}
.group-kind-icon[data-kind='feature'] { color: var(--color-corporate-blue); background: var(--bg-selected); }
.group-kind-icon[data-kind='plugin'] { color: #6d28d9; background: rgba(124, 58, 237, 0.11); }
.group-head-text {
  display: flex;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 8px;
  min-width: 0;
}
.group-label { font-size: 13.5px; color: var(--color-ink); overflow-wrap: anywhere; }
.group-key { font-size: 11.5px; color: var(--color-slate); background: transparent; padding: 0; overflow-wrap: anywhere; }
.kind-tag {
  padding: 1px 8px;
  border-radius: 999px;
  font-size: 11px;
  line-height: 18px;
  color: var(--color-slate);
  background: var(--surface-canvas);
  border: 1px solid var(--border-card);
}
.kind-tag[data-kind='plugin'] {
  color: #6d28d9;
  background: rgba(124, 58, 237, 0.07);
  border-color: rgba(124, 58, 237, 0.22);
}
html[data-theme='dark'] .kind-tag[data-kind='plugin'],
html[data-theme='dark'] .group-kind-icon[data-kind='plugin'] { color: #a78bfa; }
.group-count { margin-left: auto; font-size: 12px; color: var(--color-slate); white-space: nowrap; }
.group-summary { margin: 0 0 10px; font-size: 12.5px; line-height: 1.6; color: var(--color-slate); }
.group-call-bar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-bottom: 12px;
  padding: 6px 8px 6px 12px;
  border-radius: 8px;
  background: var(--surface-canvas);
  border: 1px solid var(--border-card);
}
.call-label { font-size: 12px; color: var(--color-slate); flex: none; }
.group-call-bar code {
  flex: 1;
  min-width: 180px;
  overflow-x: auto;
  white-space: nowrap;
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--color-ink);
  background: transparent;
}
.call-copy-btn { flex: none; height: 26px; padding: 0 8px; font-size: 12px; color: var(--color-slate); }

.tools-empty-state h3 { margin: 12px 0 6px; font-size: 15px; color: var(--color-ink); }
.tools-empty-state p { margin: 0 0 14px; font-size: 12.5px; color: var(--color-slate); }

@media (max-width: 1180px) {
  .connect-layout { grid-template-columns: minmax(0, 1fr); }
  .endpoint-pane { padding-right: 0; }
  .config-pane {
    margin-top: 18px;
    padding-top: 18px;
    padding-left: 0;
    border-left: 0;
    border-top: 1px solid var(--border-card);
  }
}

@media (max-width: 767px) {
  .mcp-page { gap: 12px; }
  .page-hero { padding-top: 0; gap: 12px; }
  .page-title { font-size: 21px; }
  .page-desc { font-size: 13px; }
  .hero-actions { width: 100%; }
  .hero-actions :deep(.ant-btn) { flex: 1; }

  .mcp-card :deep(.ant-card-head) { padding: 0 14px; }
  .mcp-card :deep(.ant-card-body) { padding: 14px; }
  .mcp-card :deep(.ant-card-head-wrapper) { flex-wrap: wrap; }
  .mcp-card :deep(.ant-card-extra) { margin-left: 0; width: 100%; padding: 0 0 12px; }
  .mcp-card :deep(.ant-card-head-title) { flex: 1 1 100%; }
  .api-keys-card :deep(.ant-card-extra .ant-btn) { width: 100%; }

  .endpoint-url-box { flex-wrap: wrap; }
  .endpoint-url { flex: 1 1 calc(100% - 56px); }
  .endpoint-copy-btn { width: 100%; }
  .endpoint-facts { grid-template-columns: minmax(0, 1fr); gap: 10px; }

  .catalog-toolbar { margin-bottom: 14px; }
  .catalog-search { flex: 1 1 100%; width: 100%; }
  .tool-section + .tool-section { margin-top: 16px; padding-top: 16px; }
  .group-tools-bar { justify-content: flex-start; width: 100%; }
  .group-tools-bar :deep(.ant-btn) { flex: 1; }
  .group-tools-bar :deep(.ant-radio-button-wrapper) { height: 34px; line-height: 32px; }
  .groups-collapse :deep(.ant-collapse-header) { padding: 10px 12px !important; min-height: 52px; }
  .groups-collapse :deep(.ant-collapse-content-box) { padding: 12px !important; }
  .group-call-bar code { min-width: 140px; font-size: 11.5px; }
  .config-code.code-block { padding: 12px; font-size: 11.5px; }

  .new-key-actions :deep(.ant-btn) { flex: 1; }
  .modal-actions :deep(.ant-btn) { flex: 1; }
  .new-key-result-footer :deep(.ant-btn) { width: 100%; }

  .mcp-page :deep(.ant-btn-sm) { height: 34px; }
  .mcp-page :deep(.actions-trigger) { height: auto; }
  .code-copy-btn { height: 30px; }
  .call-copy-btn { height: 30px; }
}

@media (prefers-reduced-motion: reduce) {
  .load-progress span { animation: none; }
  .mcp-page *, .mcp-page *::before, .mcp-page *::after { transition: none !important; }
}
</style>
