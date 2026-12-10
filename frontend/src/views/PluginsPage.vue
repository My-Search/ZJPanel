<template>
  <a-card size="small">
    <a-alert type="info" show-icon style="margin-bottom: 12px"
      :message="t('plugins.alert')"
    />
    <a-space style="margin-bottom: 12px">
      <a-upload :show-upload-list="false" :custom-request="doInstall" accept=".zip">
        <a-button type="primary">{{ t('plugins.installZip') }}</a-button>
      </a-upload>
      <a-button @click="githubOpen = true">{{ t('plugins.installGithub') }}</a-button>
      <a-button @click="load">{{ t('common.refresh') }}</a-button>
    </a-space>

    <a-spin :spinning="loading">
    <a-row :gutter="[12, 12]">
      <a-col v-for="p in plugins" :key="p.id" :span="8" :xs="24" :sm="12" :lg="8" style="margin-bottom: 12px">
        <a-card size="small" :title="p.name">
          <template #extra>
            <a-tag :color="p.running ? 'green' : p.enabled ? 'orange' : 'default'">{{ p.running ? t('plugins.running') : p.enabled ? t('plugins.pendingRestart') : t('plugins.stopped') }}</a-tag>
          </template>
          <p class="dim">{{ p.description || t('plugins.noDescription') }}</p>
          <p class="dim">ID: {{ p.id }} · v{{ p.version || '-' }} · {{ p.builtin ? t('plugins.builtin') : t('plugins.external') }}</p>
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
          <a-space>
            <a-button v-if="!p.enabled" size="small" type="primary" @click="enable(p)">{{ t('common.enable') }}</a-button>
            <a-button v-else size="small" @click="disable(p)">{{ t('common.disable') }}</a-button>
            <a-button v-if="p.settings?.length" size="small" @click="openSettings(p)">{{ t('plugins.settings') }}</a-button>
            <a-popconfirm v-if="!p.builtin" :title="t('plugins.uninstallConfirm')" @confirm="uninstall(p)">
              <a-button size="small" danger>{{ t('plugins.uninstall') }}</a-button>
            </a-popconfirm>
          </a-space>
        </a-card>
      </a-col>
    </a-row>
    </a-spin>

    <a-modal v-model:open="githubOpen" :title="t('plugins.githubTitle')" :confirm-loading="githubInstalling"
      :ok-text="t('plugins.downloadInstall')" @ok="installFromGithub" destroy-on-close>
      <a-alert type="info" show-icon style="margin-bottom: 12px"
        :message="t('plugins.githubAlert')" />
      <a-input v-model:value="githubURL" :placeholder="t('plugins.githubPlaceholder')"
        allow-clear @press-enter="installFromGithub" />
      <div class="dim" style="margin-top: 8px">
        {{ t('plugins.githubHint') }}
      </div>
    </a-modal>

    <a-modal v-model:open="settingsOpen" :title="t('plugins.settingsTitle', { name: settingsPlugin?.name || '' })" @ok="saveSettings">
      <a-form layout="vertical">
        <a-form-item v-for="s in settingsDefs" :key="s.key" :label="s.title" :help="s.help">
          <a-select v-if="s.type === 'select'" v-model:value="settingsValues[s.key]" :options="(s.options || []).map((o: string) => ({ label: o, value: o }))" />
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
import { get, post, del, upload } from '../api'
import { fmtDateTime } from '../utils/format'
import { usePluginMenu } from '../store/pluginMenu'

const { t } = useI18n()
const plugins = ref<any[]>([])
const loading = ref(false)
const settingsOpen = ref(false)
const settingsPlugin = ref<any>(null)
const settingsDefs = ref<any[]>([])
const settingsValues = ref<Record<string, string>>({})
const githubOpen = ref(false)
const githubURL = ref('')
const githubInstalling = ref(false)
const syncingKey = ref('')

const load = async () => { loading.value = true; plugins.value = await get('/api/plugins'); loading.value = false }
// 插件安装/启停/卸载会影响侧栏菜单挂载，变更后联动刷新菜单缓存
const menus = usePluginMenu()
const reloadWithMenu = () => { load(); menus.load(true) }
const enable = async (p: any) => { await post(`/api/plugins/${p.id}/enable`); message.success(t('common.enabled')); reloadWithMenu() }
const disable = async (p: any) => { await post(`/api/plugins/${p.id}/disable`); message.success(t('common.disabled')); reloadWithMenu() }
const uninstall = async (p: any) => { await del(`/api/plugins/${p.id}`); message.success(t('plugins.uninstalledToast')); reloadWithMenu() }
const doInstall = async (opt: any) => {
  try {
    const r = await upload('/api/plugins/install', opt.file)
    message.success(t('plugins.installedToast', { id: r.id }))
    reloadWithMenu()
  } catch { /* 拦截器提示 */ }
}

// 从 GitHub 拉取 zip 安装：后端只允许 GitHub 域名、限制 32MB。
const installFromGithub = async () => {
  const url = githubURL.value.trim()
  if (!url) { message.warning(t('plugins.githubRequired')); return }
  githubInstalling.value = true
  try {
    const r = await post('/api/plugins/install-github', { url })
    message.success(t('plugins.installedToast', { id: r.id }))
    githubOpen.value = false
    githubURL.value = ''
    reloadWithMenu()
  } catch { /* 拦截器已提示具体失败原因 */ } finally {
    githubInstalling.value = false
  }
}
const openSettings = async (p: any) => {
  settingsPlugin.value = p
  const d = await get(`/api/plugins/${p.id}/settings`)
  settingsDefs.value = d.settings || []
  settingsValues.value = d.values || {}
  settingsOpen.value = true
}
const saveSettings = async () => {
  await post(`/api/plugins/${settingsPlugin.value.id}/settings`, settingsValues.value)
  message.success(t('plugins.settingsSavedToast'))
  settingsOpen.value = false
  load()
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

onMounted(load)
onActivated(load)
</script>

<style scoped>
.dim { color: var(--color-slate); font-size: 12px; margin: 4px 0; }
.imcp { margin: 6px 0; }
.imcp-row { display: flex; align-items: center; gap: 6px; min-width: 0; }
.imcp-row + .imcp-row { margin-top: 2px; }
.imcp-name { font-size: 12px; color: var(--color-slate); font-weight: 400; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; flex: 1 1 auto; min-width: 0; }
.imcp-meta { font-size: 12px; color: var(--color-slate); white-space: nowrap; flex: none; }
.imcp-sync { flex: none; height: 20px; padding: 0 4px; color: var(--color-slate); }
</style>