<template>
  <a-card size="small">
    <a-alert type="info" show-icon style="margin-bottom: 12px"
      :message="t('plugins.alert')"
    />
    <a-space wrap style="margin-bottom: 12px">
      <PluginDelivery ref="delivery" :plugins="plugins" @changed="reloadWithMenu" />
      <a-button @click="load()">{{ t('common.refresh') }}</a-button>
    </a-space>

    <a-spin :spinning="loading">
    <a-row :gutter="[12, 12]">
      <a-col v-for="p in plugins" :key="p.id" :span="8" :xs="24" :sm="12" :lg="8" style="margin-bottom: 12px">
        <a-card size="small" :title="p.name">
          <template #extra>
            <a-tag v-if="p.draining" color="orange">{{ t('plugins.draining') }}</a-tag>
            <a-tag v-else-if="p.health === 'degraded'" color="orange">{{ t('plugins.degraded') }}</a-tag>
            <a-tag v-else-if="['crashed','failed','blocked','restarting','rolled_back'].includes(p.state)" :color="['crashed','failed'].includes(p.state) ? 'red' : 'orange'">{{ t(`plugins.states.${p.state}`) }}</a-tag>
            <a-tag v-else :color="p.running ? 'green' : p.enabled ? 'orange' : 'default'">{{ p.running ? t('plugins.running') : p.enabled ? t('plugins.notRunning') : t('plugins.stopped') }}</a-tag>
          </template>
          <p class="dim">{{ p.description || t('plugins.noDescription') }}</p>
          <p class="dim">ID: {{ p.id }} · v{{ p.version || '-' }} · {{ p.builtin ? t('plugins.builtin') : t('plugins.external') }}</p>
          <a-alert v-if="p.problem" type="error" show-icon :message="t('plugins.invalid')" />
          <p v-else-if="!p.builtin" class="dim">
            <a-tag :color="p.approved ? 'green' : 'orange'">{{ t(p.approved ? 'plugins.approved' : 'plugins.pending') }}</a-tag>
            {{ p.author }} · SDK {{ p.apiVersion }} · {{ p.source || 'zip' }}
          </p>
          <p v-if="p.pendingValidation" class="dim">{{ t('plugins.awaitingValidation') }}</p>
          <p v-if="p.blockedBy" class="dim">{{ t('plugins.blockedBy', { id: p.blockedBy }) }}</p>
          <p v-if="p.retryAt" class="dim">{{ t('plugins.retryAt', { count: (p.retries || 0) + 1, time: fmtDateTime(p.retryAt) }) }}</p>
          <div v-if="p.inheritedMcp?.length" class="imcp">
            <div v-for="m in p.inheritedMcp" :key="m.id" class="imcp-row"
              :title="m.error || t('plugins.inheritedMcp.syncedAt', { time: syncedAtText(m) })">
              <span class="imcp-name">{{ t('plugins.inheritedMcp.label', { name: m.name }) }}</span>
              <span v-if="m.syncing" class="imcp-meta">{{ t('plugins.inheritedMcp.syncing') }}</span>
              <a-tag v-else-if="m.error" color="red" style="margin: 0">{{ t('plugins.inheritedMcp.failed') }}</a-tag>
              <span v-else class="imcp-meta">{{ t('plugins.inheritedMcp.tools', { count: m.toolCount }) }}</span>
              <a-tooltip :title="t('plugins.inheritedMcp.sync')">
                <a-button size="small" type="text" class="imcp-sync"
                  :loading="syncingKey === `${p.id}/${m.id}`" @click="syncInherited(p, m)">
                  <ReloadOutlined />
                </a-button>
              </a-tooltip>
            </div>
          </div>
          <a-space wrap>
            <a-button v-if="!p.builtin && !p.approved && !p.problem" type="primary" size="small" @click="delivery?.approve(p)">{{ t('plugins.approve') }}</a-button>
            <a-button v-else-if="!p.running && !p.problem && !p.draining" size="small" type="primary" @click="enable(p)">{{ t('common.enable') }}</a-button>
            <a-button v-if="p.enabled" size="small" @click="disable(p)">{{ t('common.disable') }}</a-button>
            <a-button v-if="p.settings?.length" size="small" @click="openSettings(p)">{{ t('plugins.settings') }}</a-button>
            <a-button size="small" @click="diagnose(p)">{{ t('plugins.diagnostics') }}</a-button>
            <template v-if="!p.builtin && p.digest">
              <a-button v-if="!p.problem" size="small" @click="controls?.openPolicy(p)">{{ t('plugins.policy') }}</a-button>
              <a-button size="small" @click="controls?.openHistory(p)">{{ t('plugins.history') }}</a-button>
            </template>
            <a-popconfirm v-if="!p.builtin && p.approved" :title="t('plugins.revokeConfirm')" @confirm="revoke(p)">
              <a-button size="small">{{ t('plugins.revoke') }}</a-button>
            </a-popconfirm>
            <a-popconfirm v-if="!p.builtin" :title="t('plugins.uninstallConfirm')" @confirm="uninstall(p)">
              <a-button size="small" danger>{{ t('plugins.uninstall') }}</a-button>
            </a-popconfirm>
          </a-space>
        </a-card>
      </a-col>
    </a-row>
    </a-spin>

    <PluginControls ref="controls" @changed="reloadWithMenu" />
    <a-drawer v-model:open="diagnosticsOpen" :title="t('plugins.diagnostics')" width="min(620px, 100vw)">
      <template v-if="diagnostics">
        <h3>{{ diagnostics.name }} · {{ diagnostics.id }}</h3>
        <p v-if="diagnostics.started">{{ t('plugins.started') }} · {{ fmtDateTime(diagnostics.started) }}</p>
        <p v-if="diagnostics.rss">RSS {{ fmtBytes(diagnostics.rss) }} · {{ t('plugins.cpuTime') }} {{ diagnostics.cpuMillis || 0 }} ms</p>
        <p v-if="diagnostics.digest" class="digest">SHA-256 · {{ diagnostics.digest }}</p>
        <a-tag v-for="permission in diagnostics.permissions" :key="permission">{{ permission }}</a-tag>
        <template v-if="diagnostics.callbacks?.length">
          <h4>{{ t('plugins.callbacks') }}</h4>
          <div v-for="cb in diagnostics.callbacks" :key="cb.name" class="callback">
            <strong>{{ cb.name }}</strong> · {{ t('plugins.callSummary', cb) }} · {{ cb.durationMillis }} ms
            <div v-if="cb.lastSuccess">{{ t('plugins.lastSuccess') }} · {{ fmtDateTime(cb.lastSuccess) }}</div>
            <div v-if="cb.lastFailure" :class="{ failing: cb.consecutive }">{{ t('plugins.lastFailure') }} · {{ fmtDateTime(cb.lastFailure) }} · {{ cb.lastError }}</div>
          </div>
        </template>
        <template v-if="events.length">
          <h4>{{ t('plugins.eventsLog') }}</h4>
          <pre class="logs">{{ events.map(e => `${fmtDateTime(e.createdAt)}  ${e.kind}: ${e.reason}`).join('\n') }}</pre>
        </template>
        <h4>{{ t('plugins.logs') }}</h4>
        <pre class="logs">{{ logs.join('\n') || '—' }}</pre>
        <a-button @click="diagnose(diagnostics)">{{ t('common.refresh') }}</a-button>
      </template>
    </a-drawer>

    <a-modal v-model:open="settingsOpen" :title="t('plugins.settingsTitle', { name: settingsPlugin?.name || '' })"
      :confirm-loading="saving" :mask-closable="!saving" :closable="!saving" :keyboard="!saving"
      :cancel-button-props="{ disabled: saving }" @ok="saveSettings">
      <a-form layout="vertical">
        <a-form-item v-for="s in settingsDefs" :key="s.key" :label="s.title" :help="s.help">
          <a-select v-if="s.type === 'select'" v-model:value="settingsValues[s.key]" :options="(s.options || []).map((o: string) => ({ label: s.optionLabels?.[o] || o, value: o }))" />
          <a-switch v-else-if="s.type === 'switch'" :checked="settingsValues[s.key] === 'true'" @update:checked="(v: boolean) => setSwitch(s.key, v)" />
          <a-textarea v-else-if="s.type === 'textarea'" v-model:value="settingsValues[s.key]" :rows="3" />
          <a-input-password v-else-if="s.type === 'password'" v-model:value="settingsValues[s.key]" />
          <a-input v-else v-model:value="settingsValues[s.key]" />
        </a-form-item>
      </a-form>
    </a-modal>
  </a-card>
</template>

<script setup lang="ts">
import { onActivated, onMounted, ref } from 'vue'
import { message } from 'ant-design-vue'
import { ReloadOutlined } from '@ant-design/icons-vue'
import { useI18n } from 'vue-i18n'
import { usePolling } from '../composables/usePolling'
import { get, post, del, fmtBytes } from '../api'
import PluginControls from '../components/PluginControls.vue'
import PluginDelivery from '../components/PluginDelivery.vue'
import { fmtDateTime } from '../utils/format'
import { usePluginMenu } from '../store/pluginMenu'

const { t } = useI18n()
const plugins = ref<any[]>([])
const loading = ref(false)
const settingsOpen = ref(false)
const saving = ref(false)
const settingsPlugin = ref<any>(null)
const settingsDefs = ref<any[]>([])
const settingsValues = ref<Record<string, string>>({})
const delivery = ref<InstanceType<typeof PluginDelivery>>()
const controls = ref<InstanceType<typeof PluginControls>>()
const events = ref<{createdAt: string; kind: string; reason: string}[]>([])
const diagnosticsOpen = ref(false)
const diagnostics = ref<any>()
const logs = ref<string[]>([])
const syncingKey = ref('')

let listRequest = 0
const load = async (quiet = false) => {
  const request = ++listRequest
  if (!quiet) loading.value = true
  try {
    const list = await get<any[]>('/api/plugins', undefined, { silent: quiet })
    if (request === listRequest) plugins.value = list
  } catch { /* API 拦截器提示，轮询失败保留最近一次快照 */ }
  finally { if (request === listRequest) loading.value = false }
}
// 插件安装/启停/卸载会影响侧栏菜单挂载，变更后联动刷新菜单缓存
const menus = usePluginMenu()
const reloadWithMenu = () => { load(); menus.load(true) }
const enable = async (p: any) => {
  try {
    await post(`/api/plugins/${p.id}/enable`, undefined, { timeout: 120000 })
    message.success(t('common.enabled'))
  } finally { reloadWithMenu() } // 首次启动失败可能已还原旧版本及设置
}
const disable = async (p: any) => { await post(`/api/plugins/${p.id}/disable`); message.success(t('common.disabled')); reloadWithMenu() }
const uninstall = async (p: any) => { await del(`/api/plugins/${p.id}`); message.success(t('plugins.uninstalledToast')); reloadWithMenu() }
const revoke = async (p: {id: string}) => {
  await post(`/api/plugins/${p.id}/approval`, { revoke: true })
  reloadWithMenu()
}
const diagnose = async (p: {id: string}) => {
  const [lines, records] = await Promise.all([
    get<string[]>(`/api/plugins/${p.id}/logs`),
    get<typeof events.value>(`/api/plugins/${p.id}/diagnostics`), load(),
  ])
  events.value = records
  diagnostics.value = plugins.value.find(plugin => plugin.id === p.id)
  logs.value = lines
  diagnosticsOpen.value = true
}
const openSettings = async (p: any) => {
  settingsPlugin.value = p
  const d = await get<{ settings: Record<string, unknown>[]; values: Record<string, string> }>(`/api/plugins/${p.id}/settings`)
  settingsDefs.value = d.settings || []
  settingsValues.value = d.values || {}
  settingsOpen.value = true
}
const saveSettings = async () => {
  if (saving.value) return
  saving.value = true
  try {
    await post(`/api/plugins/${settingsPlugin.value.id}/settings`, settingsValues.value, { timeout: 120000 })
    message.success(t('plugins.settingsSavedToast'))
    settingsOpen.value = false
  } catch { /* 保留输入供修正，错误由 API 拦截器提示 */ }
  finally {
    saving.value = false
    // 候选设置失败时旧实例也可能已重建，刷新实例标识和真实运行状态。
    reloadWithMenu()
  }
}
// 插件设置值统一为字符串：switch 的 "true"/"false" 不能被 a-switch 直接当真值绑定。
const setSwitch = (key: string, v: boolean) => { settingsValues.value[key] = v ? 'true' : 'false' }
const syncedAtText = (m: any) => {
  if (!m?.syncedAt) return '-'
  const d = new Date(m.syncedAt)
  return d.getFullYear() > 2000 ? fmtDateTime(d) : '-'
}
const syncInherited = async (p: any, m: any) => {
  syncingKey.value = `${p.id}/${m.id}`
  try {
    await post(`/api/plugins/${p.id}/inherited-mcp/${m.id}/sync`)
    message.success(t('plugins.inheritedMcp.syncSuccess'))
    await load()
  } catch { await load() /* 失败也刷新状态，错误由拦截器提示 */ } finally {
    syncingKey.value = ''
  }
}

usePolling(async () => {
  if (!loading.value) await load(true)
}, 3000, {immediate:false, enabled: () => plugins.value.some(p => p.draining || (!p.builtin && p.enabled))})
onMounted(() => load())
onActivated(() => { if (!loading.value) void load() })
</script>

<style scoped>
.callback { margin: 8px 0; font-size: 13px; }
.failing { color: var(--color-danger, #cf4536); }
.logs { max-height: 280px; overflow-y: auto; }
.logs, .digest { white-space: pre-wrap; overflow-wrap: anywhere; font: 12px/1.65 monospace; }
.dim { color: var(--color-slate); font-size: 12px; margin: 4px 0; }
.imcp { margin: 6px 0; }
.imcp-row { display: flex; align-items: center; gap: 6px; min-width: 0; }
.imcp-row + .imcp-row { margin-top: 2px; }
.imcp-name { font-size: 12px; color: var(--color-slate); font-weight: 400; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; flex: 1 1 auto; min-width: 0; }
.imcp-meta { font-size: 12px; color: var(--color-slate); white-space: nowrap; flex: none; }
.imcp-sync { flex: none; height: 20px; padding: 0 4px; color: var(--color-slate); }
</style>