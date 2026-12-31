<template>
  <a-modal v-model:open="policyOpen" :title="`${t('plugins.policy')} · ${target?.name}`"
    :confirm-loading="saving" :mask-closable="!saving" :closable="!saving" :keyboard="!saving"
    :cancel-button-props="{ disabled: saving }" :ok-text="t('common.save')" @ok="savePolicy">
    <a-form layout="vertical">
      <a-form-item :label="t('plugins.autoRestart')" :extra="t('plugins.autoRestartHint')">
        <a-switch v-model:checked="autoRestart" />
      </a-form-item>
      <template v-if="fields.length">
        <a-alert type="info" show-icon :message="t('plugins.scopeHint')" style="margin-bottom:16px" />
        <a-form-item v-for="field in basicFields" :key="field" :label="t(`plugins.scope.${field}`)">
          <a-radio-group v-model:value="limited[field]" class="modes">
            <a-radio :value="false">{{ t('plugins.allResources') }}</a-radio>
            <a-radio :value="true">{{ t('plugins.onlyListed') }}</a-radio>
          </a-radio-group>
          <template v-if="limited[field]">
            <a-select v-if="field === 'hosts'" v-model:value="hosts" mode="multiple" show-search
              option-filter-prop="label" :options="hostOptions" :placeholder="t('plugins.denyAll')" />
            <a-select v-else v-model:value="tags[field]" mode="tags" :token-separators="[',', ' ', '，']"
              :placeholder="t('plugins.denyAll')" :open="false" />
          </template>
        </a-form-item>
        <a-collapse v-if="advancedFields.length" ghost class="scope-more">
          <a-collapse-panel key="advanced" :header="t('plugins.advancedScope')">
            <a-form-item v-for="field in advancedFields" :key="field" :label="t(`plugins.scope.${field}`)">
              <a-radio-group v-model:value="limited[field]" class="modes">
                <a-radio :value="false">{{ t('plugins.allResources') }}</a-radio>
                <a-radio :value="true">{{ t('plugins.onlyListed') }}</a-radio>
              </a-radio-group>
              <template v-if="limited[field]">
                <a-select v-model:value="tags[field]" mode="tags" :token-separators="[',', ' ', '，']"
                  :placeholder="t('plugins.denyAll')" :open="false" />
              </template>
            </a-form-item>
          </a-collapse-panel>
        </a-collapse>
      </template>
    </a-form>
  </a-modal>

  <a-drawer v-model:open="historyOpen" :title="`${t('plugins.history')} · ${target?.name}`" width="min(560px, 100vw)">
    <a-alert type="warning" show-icon :message="t('plugins.rollbackHint')" />
    <a-spin :spinning="loading">
      <a-list :data-source="history">
        <template #renderItem="{ item: revision }">
          <a-list-item>
            <div class="revision">
              <strong>v{{ revision.version }} → v{{ revision.replacedBy }}</strong>
              <a-tag>{{ t(`plugins.actions.${revision.action}`) }}</a-tag>
              <a-tag :color="revision.verified ? 'green' : 'orange'">{{ t(revision.verified ? 'plugins.verified' : 'plugins.unverified') }}</a-tag>
              <div>{{ fmtDateTime(revision.createdAt) }} · {{ revision.source || 'zip' }} · #{{ revision.id }}</div>
              <code>SHA-256 · {{ revision.digest }}</code>
              <div>{{ t('plugins.permissions') }}: {{ revision.permissions?.join(', ') || '—' }}</div>
              <a-tag v-if="revision.unavailable" color="red">{{ t('plugins.archiveUnavailable') }}</a-tag>
              <a-popconfirm v-else :title="t('plugins.rollbackConfirm', { version: revision.version })" @confirm="rollback(revision)">
                <a-button size="small" :disabled="saving" :loading="restoring === revision.id">{{ t('plugins.rollback') }}</a-button>
              </a-popconfirm>
            </div>
          </a-list-item>
        </template>
      </a-list>
    </a-spin>
  </a-drawer>
</template>

<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, post } from '../api'
import { fmtDateTime } from '../utils/format'

type Scope = { hosts: number[] | null; domains: string[] | null; events: string[] | null }
type Plugin = { id: string; name: string; digest: string; autoRestart: boolean; scope: Scope; permissions?: string[] }
type Revision = { id: number; version: string; digest: string; source: string; createdAt: string; verified: boolean; unavailable?: boolean; permissions: string[]; action: string; replacedBy: string }
const { t } = useI18n()
const emit = defineEmits<{ changed: [] }>()
const target = ref<Plugin>()
const policyOpen = ref(false)
const historyOpen = ref(false)
const loading = ref(false)
const saving = ref(false)
const restoring = ref<number>()
const autoRestart = ref(true)
const history = ref<Revision[]>([])
const limited = reactive({ hosts: false, domains: false, events: false })
const hosts = ref<number[]>([])
const hostOptions = ref<{label: string; value: number}[]>([])
const tags = reactive<{domains: string[]; events: string[]}>({ domains: [], events: [] })
const capabilities = { hosts: ['host.exec', 'host.select'], domains: ['network.http', 'mcp.inherit'], events: ['events'] }
const fields = computed(() => (Object.keys(capabilities) as (keyof Scope)[]).filter(field =>
  capabilities[field].some(perm => target.value?.permissions?.includes(perm))))
const basicFields = computed(() => fields.value.filter(field => field === 'hosts'))
const advancedFields = computed(() => fields.value.filter(field => field !== 'hosts'))

async function openPolicy(p: Plugin) {
  target.value = p
  autoRestart.value = p.autoRestart
  hosts.value = [...(p.scope.hosts || [])]
  tags.domains = [...(p.scope.domains || [])]
  tags.events = [...(p.scope.events || [])]
  for (const key of Object.keys(limited) as (keyof Scope)[]) limited[key] = p.scope[key] !== null
  hostOptions.value = []
  policyOpen.value = true
  if (fields.value.includes('hosts')) {
    const list = await get<{id: number; name: string; local?: boolean}[]>('/api/hosts')
    hostOptions.value = list.filter(h => h.id > 0 && !h.local).map(h => ({ label: `${h.name} · #${h.id}`, value: h.id }))
  }
}

async function savePolicy() {
  const p = target.value
  if (!p || saving.value) return
  saving.value = true
  try {
    const scope: Scope = {
      hosts: limited.hosts ? hosts.value : null,
      domains: limited.domains ? tags.domains : null,
      events: limited.events ? tags.events : null,
    }
    await post(`/api/plugins/${p.id}/policy`, { digest: p.digest, autoRestart: autoRestart.value, scope }, { timeout: 120000 })
    policyOpen.value = false
    message.success(t('plugins.policySaved'))
  } finally {
    saving.value = false
    emit('changed')
  }
}

async function openHistory(p: Plugin) {
  target.value = p
  history.value = []
  loading.value = true
  historyOpen.value = true
  try {
    const revisions = await get<Revision[]>(`/api/plugins/${p.id}/history`)
    if (target.value?.id === p.id) history.value = revisions
  } finally { loading.value = false }
}

async function rollback(revision: Revision) {
  const p = target.value
  if (!p || saving.value) return
  restoring.value = revision.id
  saving.value = true
  try {
    await post(`/api/plugins/${p.id}/rollback`, { current: p.digest, digest: revision.digest, revision: revision.id }, { timeout: 120000 })
    historyOpen.value = false
    message.success(t('plugins.restored', { version: revision.version }))
  } finally {
    saving.value = false
    restoring.value = undefined
    emit('changed')
  }
}

defineExpose({ openPolicy, openHistory })
</script>

<style scoped>
.modes { margin-bottom: 6px; }
.scope-more { margin-bottom: 6px; }
.scope-more :deep(.ant-collapse-header) { padding-inline: 0 !important; color: var(--color-slate); font-size: 13px; }
.scope-more :deep(.ant-collapse-content-box) { padding-inline: 0 !important; }
.revision { overflow-wrap: anywhere; line-height: 1.8; }
.revision strong { margin-right: 8px; }
.revision code { font-size: 12px; color: var(--color-slate); }
.revision button { margin-top: 6px; }
</style>
