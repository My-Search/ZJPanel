<template>
  <div class="plugins-page">
    <header class="page-hero">
      <div class="hero-copy">
        <h1 class="page-title">{{ t('plugins.pageTitle') }}</h1>
        <p class="page-desc">{{ t('plugins.pageDesc') }}</p>
      </div>
      <div class="hero-actions header-actions">
        <a-button class="check-updates-btn" :loading="checkingUpdates" @click="checkUpdates">
          <template #icon><SyncOutlined /></template>
          {{ t('plugins.checkUpdates') }}
        </a-button>
        <a-button class="refresh-btn" :loading="loading" @click="load()">
          <template #icon><ReloadOutlined /></template>
          {{ t('common.refresh') }}
        </a-button>
      </div>
    </header>

    <!-- 安装入口：说明安装与授权的后果与安全边界，右侧按来源分层选择 -->
    <a-card size="small" class="surface-card install-card">
      <template #title>
        <div class="card-title-wrap">
          <CloudUploadOutlined class="title-icon" aria-hidden="true" />
          <h2>{{ t('plugins.installSectionTitle') }}</h2>
        </div>
      </template>
      <div class="install-layout">
        <div class="install-copy">
          <p class="install-flow">{{ t('plugins.installSectionDesc') }}</p>
          <p class="install-note">
            <SafetyCertificateOutlined class="note-icon" aria-hidden="true" />
            <span>{{ t('plugins.alert') }}</span>
          </p>
        </div>
        <PluginDelivery ref="delivery" :plugins="plugins" @changed="reloadWithMenu" />
      </div>
    </a-card>

    <section class="installed-section" :aria-label="t('plugins.installedTitle')">
      <div class="section-head">
        <AppstoreOutlined class="section-icon" aria-hidden="true" />
        <h2>{{ t('plugins.installedTitle') }}</h2>
        <span class="count-badge">{{ plugins.length }}</span>
      </div>
      <a-spin :spinning="loading">
        <div v-if="plugins.length" class="plugin-grid">
          <a-card v-for="p in plugins" :key="p.id" size="small" class="plugin-card">
            <template #title>
              <span class="plugin-title">
                <span class="plugin-icon"><component :is="pluginIcon(p.icon || p.menu?.[0]?.icon)" /></span>
                <span class="plugin-name" :title="p.name">{{ p.name }}</span>
              </span>
            </template>
            <template #extra>
              <span class="status-pill" :data-tone="pluginStatus(p).tone">{{ pluginStatus(p).text }}</span>
            </template>

            <div class="desc-block">
              <p class="desc-text" :class="{ expanded: expandedDesc[p.id] }">{{ p.description || t('plugins.noDescription') }}</p>
              <a-button v-if="isLongDesc(p.description)" type="link" size="small" class="desc-toggle"
                @click="expandedDesc[p.id] = !expandedDesc[p.id]">
                {{ t(expandedDesc[p.id] ? 'plugins.collapseDesc' : 'plugins.expandDesc') }}
              </a-button>
            </div>

            <div v-if="p.update && !p.builtin" class="update-strip">
              <span class="update-text">{{ t('plugins.updateAvailable', { version: p.update.version }) }}</span>
              <a-button type="primary" size="small" @click="openUpdate(p)">{{ t('plugins.updateNow') }}</a-button>
            </div>

            <a-alert v-if="p.problem" type="error" show-icon class="plugin-problem" :message="t('plugins.invalid')" />

            <div v-if="p.pendingValidation || p.blockedBy || p.retryAt" class="plugin-notices">
              <p v-if="p.pendingValidation" class="plugin-note">
                <ClockCircleOutlined class="note-icon" aria-hidden="true" />
                <span>{{ t('plugins.awaitingValidation') }}</span>
              </p>
              <p v-if="p.blockedBy" class="plugin-note">
                <LinkOutlined class="note-icon" aria-hidden="true" />
                <span>{{ t('plugins.blockedBy', { id: p.blockedBy }) }}</span>
              </p>
              <p v-if="p.retryAt" class="plugin-note">
                <ClockCircleOutlined class="note-icon" aria-hidden="true" />
                <span>{{ t('plugins.retryAt', { count: (p.retries || 0) + 1, time: fmtDateTime(p.retryAt) }) }}</span>
              </p>
            </div>

            <div v-if="p.inheritedMcp?.length" class="imcp">
              <div v-for="m in p.inheritedMcp" :key="m.id" class="imcp-row"
                :title="m.error || t('plugins.inheritedMcp.syncedAt', { time: syncedAtText(m) })">
                <span class="imcp-name">{{ t('plugins.inheritedMcp.label', { name: m.name }) }}</span>
                <span v-if="m.syncing" class="imcp-meta">{{ t('plugins.inheritedMcp.syncing') }}</span>
                <span v-else-if="m.error" class="imcp-error">{{ t('plugins.inheritedMcp.failed') }}</span>
                <span v-else class="imcp-meta">{{ t('plugins.inheritedMcp.tools', { count: m.toolCount }) }}</span>
                <a-tooltip :title="t('plugins.inheritedMcp.sync')">
                  <a-button size="small" type="text" class="imcp-sync" :aria-label="t('plugins.inheritedMcp.sync')"
                    :loading="syncingKey === `${p.id}/${m.id}`" @click="syncInherited(p, m)">
                    <ReloadOutlined />
                  </a-button>
                </a-tooltip>
              </div>
            </div>

            <div class="meta-block">
              <p class="meta-line">ID: {{ p.id }} · v{{ p.version || '-' }} · {{ p.builtin ? t('plugins.builtin') : t('plugins.external') }}</p>
              <p v-if="!p.builtin" class="meta-line meta-secondary">
                <span v-if="p.approved" class="approval-badge">
                  <CheckCircleOutlined aria-hidden="true" />
                  {{ t('plugins.approved') }}
                </span>
                <span class="meta-author">{{ p.author }} · SDK {{ p.apiVersion }} · {{ p.source || 'zip' }}</span>
              </p>
            </div>

            <div class="card-actions">
              <div class="primary-actions">
                <a-button v-if="!p.builtin && !p.approved && !p.problem" type="primary" size="small" @click="delivery?.approve(p)">{{ t('plugins.approve') }}</a-button>
                <a-button v-else-if="!p.running && !p.problem && !p.draining" size="small" type="primary" @click="enable(p)">{{ t('common.enable') }}</a-button>
                <a-button v-if="p.enabled" size="small" @click="disable(p)">{{ t('common.disable') }}</a-button>
                <a-button v-if="p.settings?.length" size="small" @click="openSettings(p)">{{ t('plugins.settings') }}</a-button>
              </div>
              <div class="secondary-actions">
                <a-button size="small" type="text" class="diagnose-btn" @click="diagnose(p)">{{ t('plugins.diagnostics') }}</a-button>
                <a-dropdown v-if="!p.builtin" :trigger="['click']" placement="bottomRight">
                  <a-button size="small" type="text" class="more-btn">{{ t('common.more') }} <DownOutlined /></a-button>
                  <template #overlay>
                    <a-menu class="plugin-more-menu">
                      <a-menu-item v-if="p.digest && !p.problem" key="policy" @click="controls?.openPolicy(p)">{{ t('plugins.policy') }}</a-menu-item>
                      <a-menu-item v-if="p.digest" key="history" @click="controls?.openHistory(p)">{{ t('plugins.history') }}</a-menu-item>
                      <a-menu-divider v-if="p.digest" />
                      <a-menu-item v-if="p.approved" key="revoke" danger @click="confirmRevoke(p)">{{ t('plugins.revoke') }}</a-menu-item>
                      <a-menu-item key="uninstall" danger @click="confirmUninstall(p)">{{ t('plugins.uninstall') }}</a-menu-item>
                    </a-menu>
                  </template>
                </a-dropdown>
              </div>
            </div>
          </a-card>
        </div>
      </a-spin>
      <div v-if="!loading && !plugins.length" class="plugins-empty">
        <AppstoreOutlined class="empty-icon" aria-hidden="true" />
        <p class="empty-title">{{ t('plugins.empty') }}</p>
        <p class="empty-desc">{{ t('plugins.emptyHint') }}</p>
      </div>
    </section>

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
  </div>
</template>

<script setup lang="ts">
import { onActivated, onMounted, ref } from 'vue'
import { message, Modal } from 'ant-design-vue'
import {
  AppstoreOutlined,
  CheckCircleOutlined,
  ClockCircleOutlined,
  CloudUploadOutlined,
  DownOutlined,
  LinkOutlined,
  ReloadOutlined,
  SafetyCertificateOutlined,
  SyncOutlined,
} from '@ant-design/icons-vue'
import { useI18n } from 'vue-i18n'
import { usePolling } from '../composables/usePolling'
import { get, post, del, fmtBytes } from '../api'
import PluginControls from '../components/PluginControls.vue'
import PluginDelivery from '../components/PluginDelivery.vue'
import { fmtDateTime } from '../utils/format'
import { pluginIcon } from '../utils/pluginIcons'
import { usePluginMenu } from '../store/pluginMenu'

const { t } = useI18n()
const plugins = ref<any[]>([])
const loading = ref(false)
const checkingUpdates = ref(false)
const expandedDesc = ref<Record<string, boolean>>({})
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

type Tone = 'ok' | 'warn' | 'danger' | 'neutral'
/** 卡片右上角只展示一个“主要状态”：异常/过渡 > 待授权 > 运行中 > 未运行/已停用。 */
function pluginStatus(p: any): { text: string; tone: Tone } {
  if (p.draining) return { text: t('plugins.draining'), tone: 'warn' }
  if (p.health === 'degraded') return { text: t('plugins.degraded'), tone: 'warn' }
  if (['crashed', 'failed', 'blocked', 'restarting', 'rolled_back'].includes(p.state)) {
    return { text: t(`plugins.states.${p.state}`), tone: ['crashed', 'failed'].includes(p.state) ? 'danger' : 'warn' }
  }
  if (!p.builtin && !p.approved && !p.problem) return { text: t('plugins.pending'), tone: 'warn' }
  if (p.running) return { text: t('plugins.running'), tone: 'ok' }
  return { text: t(p.enabled ? 'plugins.notRunning' : 'plugins.stopped'), tone: p.enabled ? 'warn' : 'neutral' }
}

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
const loadUpdates = async (refresh = false) => {
  const r = await get<{ updates?: Record<string, unknown> }>('/api/plugins/updates', refresh ? { refresh: 1 } : undefined, { silent: true, timeout: 60000 })
  return Object.keys(r?.updates || {}).length
}
const checkUpdates = async () => {
  if (checkingUpdates.value) return
  checkingUpdates.value = true
  try {
    const count = await loadUpdates(true)
    await load(true)
    message.success(t(count ? 'plugins.updateCheckDone' : 'plugins.noUpdates'))
  } catch { await load(true) /* 错误由拦截器提示 */ } finally {
    checkingUpdates.value = false
  }
}
const openUpdate = (p: any) => {
  if (p.update) void delivery.value?.updateFrom(p.update)
}
const isLongDesc = (desc?: string) => !!desc && desc.trim().length > 64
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
const confirmRevoke = (p: {id: string}) => {
  Modal.confirm({
    title: t('plugins.revoke'),
    content: t('plugins.revokeConfirm'),
    okText: t('plugins.revoke'),
    cancelText: t('common.cancel'),
    okButtonProps: { danger: true },
    onOk: () => revoke(p).catch(() => { /* API 拦截器统一提示 */ }),
  })
}
const confirmUninstall = (p: {id: string}) => {
  Modal.confirm({
    title: t('plugins.uninstall'),
    content: t('plugins.uninstallConfirm'),
    okText: t('plugins.uninstall'),
    cancelText: t('common.cancel'),
    okButtonProps: { danger: true },
    onOk: () => uninstall(p).catch(() => { /* API 拦截器统一提示 */ }),
  })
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
onMounted(async () => {
  await Promise.allSettled([load(), loadUpdates()])
  await load(true)
})
onActivated(() => { if (!loading.value) void load() })
</script>

<style scoped>
.plugins-page {
  display: flex;
  flex-direction: column;
  gap: 16px;
  width: 100%;
  max-width: 1560px;
  min-width: 0;
  margin: 0 auto;
}

/* ---------- 页头：与 MCP 页保持同一规格 ---------- */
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
  flex-wrap: wrap;
  gap: 8px;
}
.hero-actions :deep(.ant-btn) { height: 34px; white-space: nowrap; }
.check-updates-btn { min-width: 108px; }
.refresh-btn { min-width: 78px; }

/* ---------- 安装卡片：规格与 MCP 页卡片一致 ---------- */
.surface-card {
  min-width: 0;
  max-width: 100%;
  border-color: var(--border-card);
  background: var(--surface-card);
}
.surface-card :deep(.ant-card-head),
.surface-card :deep(.ant-card-head-wrapper),
.surface-card :deep(.ant-card-head-title) { min-width: 0; }
.surface-card :deep(.ant-card-head) {
  min-height: 52px;
  padding: 0 20px;
  border-bottom-color: var(--border-card);
}
.surface-card :deep(.ant-card-head-title) { padding: 14px 0; font-weight: 600; }
.surface-card :deep(.ant-card-body) { padding: 20px; min-width: 0; }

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

.install-layout {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 14px 24px;
  min-width: 0;
}
.install-copy { flex: 1 1 380px; min-width: 0; max-width: 660px; }
.install-flow {
  margin: 0;
  font-size: 13px;
  line-height: 1.65;
  font-weight: 500;
  color: var(--color-ink);
}
.install-note {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  margin: 8px 0 0;
  font-size: 12px;
  line-height: 1.6;
  color: var(--color-slate);
}
.install-note .note-icon { margin-top: 3px; flex: none; color: var(--color-slate); }
.install-layout :deep(.delivery-actions) {
  flex: 1 1 auto;
  justify-content: flex-end;
  min-width: 0;
  max-width: 100%;
}

/* ---------- 已安装插件 ---------- */
.installed-section { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.section-head {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 28px;
}
.section-icon { color: var(--color-corporate-blue); font-size: 15px; }
.section-head h2 {
  margin: 0;
  font-size: 16px;
  line-height: 1.4;
  font-weight: 600;
  color: var(--color-ink);
}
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

.plugins-empty {
  padding: 36px 16px;
  text-align: center;
  border: 1px dashed var(--border-card);
  border-radius: var(--radius-cards);
  background: var(--surface-card);
}
.empty-icon { font-size: 28px; color: var(--color-slate); }
.empty-title { margin: 10px 0 4px; font-size: 14px; font-weight: 600; color: var(--color-ink); }
.empty-desc { margin: 0; font-size: 12.5px; color: var(--color-slate); }

.plugin-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(330px, 100%), 1fr));
  gap: 14px;
  min-width: 0;
}
.plugin-card {
  height: 100%;
  min-width: 0;
  display: flex;
  flex-direction: column;
  border-color: var(--border-card);
  border-radius: var(--radius-cards);
  background: var(--surface-card);
  box-shadow: var(--shadow-rest);
  transition: box-shadow var(--motion-fast), border-color var(--motion-fast);
}
.plugin-card:hover { box-shadow: var(--shadow-hover); }
.plugin-card :deep(.ant-card-head) {
  flex: none;
  min-height: 52px;
  padding: 0 16px;
  border-bottom-color: var(--border-card);
}
.plugin-card :deep(.ant-card-head-wrapper),
.plugin-card :deep(.ant-card-head-title),
.plugin-card :deep(.ant-card-extra) { min-width: 0; }
.plugin-card :deep(.ant-card-head-title) { padding: 12px 0; }
.plugin-card :deep(.ant-card-extra) { flex: none; padding: 10px 0; margin-inline-start: 8px; }
.plugin-card :deep(.ant-card-body) {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 14px 16px 12px;
}

.plugin-title {
  display: inline-flex;
  align-items: center;
  gap: 9px;
  min-width: 0;
  max-width: 100%;
}
.plugin-icon {
  flex: none;
  width: 28px;
  height: 28px;
  border-radius: 7px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  background: var(--bg-selected);
  color: var(--color-corporate-blue);
  font-size: 15px;
}
.plugin-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 14.5px;
  font-weight: 600;
  color: var(--color-ink);
}

/* 状态与授权维度分开：右上角是唯一的状态胶囊，授权仅在元信息中以小徽标出现 */
.status-pill {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 2px 10px;
  border-radius: 999px;
  font-size: 12px;
  font-weight: 500;
  line-height: 1.5;
  white-space: nowrap;
  border: 1px solid transparent;
}
.status-pill::before {
  content: '';
  width: 6px;
  height: 6px;
  border-radius: 50%;
  flex: none;
}
.status-pill[data-tone='ok'] {
  color: var(--status-ok);
  background: rgba(16, 185, 129, 0.08);
  border-color: rgba(16, 185, 129, 0.2);
}
.status-pill[data-tone='ok']::before { background: var(--status-ok); }
.status-pill[data-tone='warn'] {
  color: var(--status-warn);
  background: rgba(217, 119, 6, 0.09);
  border-color: rgba(217, 119, 6, 0.2);
}
.status-pill[data-tone='warn']::before { background: var(--status-warn); }
.status-pill[data-tone='danger'] {
  color: var(--status-critical);
  background: rgba(220, 38, 38, 0.08);
  border-color: rgba(220, 38, 38, 0.2);
}
.status-pill[data-tone='danger']::before { background: var(--status-critical); }
.status-pill[data-tone='neutral'] {
  color: var(--color-slate);
  background: var(--surface-canvas);
  border-color: var(--border-card);
}
.status-pill[data-tone='neutral']::before { background: var(--color-slate); }

.desc-block { flex: none; margin-bottom: 6px; }
.desc-text {
  margin: 0;
  display: -webkit-box;
  -webkit-line-clamp: 3;
  -webkit-box-orient: vertical;
  overflow: hidden;
  font-size: 12.5px;
  line-height: 1.6;
  color: var(--color-slate);
  overflow-wrap: anywhere;
}
.desc-text.expanded { display: block; overflow: visible; -webkit-line-clamp: unset; }
.desc-toggle { height: 24px; padding: 0; font-size: 12px; }

.update-strip {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin: 0 0 8px;
  padding: 6px 8px 6px 10px;
  border: 1px solid rgba(37, 99, 235, 0.22);
  border-radius: 8px;
  background: var(--bg-selected);
}
.update-text {
  font-size: 12px;
  font-weight: 600;
  color: var(--color-corporate-blue);
  overflow-wrap: anywhere;
}
.plugin-problem { margin: 4px 0 8px; }

.plugin-notices {
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin: 2px 0 8px;
}
.plugin-note {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  margin: 0;
  font-size: 12px;
  line-height: 1.55;
  color: var(--color-slate);
  overflow-wrap: anywhere;
}
.plugin-note .note-icon { margin-top: 2px; flex: none; font-size: 12px; color: var(--status-warn); }

.imcp {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin: 0 0 8px;
  padding: 6px 6px 6px 10px;
  border: 1px solid var(--border-card);
  border-radius: 8px;
  background: var(--surface-canvas);
}
.imcp-row { display: flex; align-items: center; gap: 6px; min-width: 0; }
.imcp-name {
  flex: 1 1 auto;
  min-width: 0;
  font-size: 12px;
  color: var(--color-slate);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.imcp-meta { flex: none; font-size: 12px; color: var(--color-slate); white-space: nowrap; }
.imcp-error { flex: none; font-size: 12px; font-weight: 500; color: var(--status-critical); white-space: nowrap; }
.imcp-sync { flex: none; height: 24px; padding: 0 4px; color: var(--color-slate); }

/* 元信息与操作固定在卡片底部，等高的卡片不会出现上下错位 */
.meta-block {
  margin-top: auto;
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
  padding-top: 6px;
}
.meta-line {
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--color-slate);
  overflow-wrap: anywhere;
}
.meta-secondary {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 2px 8px;
  min-height: 20px;
}
.approval-badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  flex: none;
  font-size: 11.5px;
  font-weight: 500;
  color: var(--status-ok);
}
.meta-author { min-width: 0; overflow-wrap: anywhere; }

.card-actions {
  flex: none;
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 6px 8px;
  min-width: 0;
  margin-top: 8px;
  padding-top: 10px;
  border-top: 1px solid var(--border-card);
}
.primary-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.secondary-actions {
  display: flex;
  align-items: center;
  gap: 2px;
  margin-left: auto;
}
.diagnose-btn { padding-inline: 6px; color: var(--color-slate); }
.more-btn { padding-inline: 8px; color: var(--color-slate); }
.card-actions :deep(.ant-btn-sm) { border-radius: 6px; }
@media (pointer: coarse) {
  .card-actions :deep(.ant-btn) { min-height: 36px; }
}

/* 诊断/设置等弹层内沿用原有版式 */
.callback { margin: 8px 0; font-size: 13px; }
.failing { color: var(--color-danger, #cf4536); }
.logs { max-height: 280px; overflow-y: auto; }
.logs, .digest { white-space: pre-wrap; overflow-wrap: anywhere; font: 12px/1.65 monospace; }

@media (max-width: 767px) {
  .plugins-page { gap: 12px; }
  .page-hero { padding-top: 0; gap: 12px; }
  .page-title { font-size: 21px; }
  .page-desc { font-size: 13px; }
  .hero-actions { width: 100%; }
  .hero-actions :deep(.ant-btn) { flex: 1; height: 36px; }
  .surface-card :deep(.ant-card-head) { padding: 0 14px; }
  .surface-card :deep(.ant-card-body) { padding: 14px; }
  .install-copy { flex-basis: 100%; max-width: none; }
  .install-layout :deep(.delivery-actions) { width: 100%; flex-basis: 100%; justify-content: flex-start; }
  .plugin-grid { grid-template-columns: minmax(0, 1fr); }
}
@media (prefers-reduced-motion: reduce) {
  .plugin-card { transition: none; }
}
</style>
