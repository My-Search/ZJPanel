<template>
  <!-- 不换行：按钮超出操作列宽时由表格横向滚动容纳 -->
  <a-space :size="6" class="site-actions">
    <a-button v-if="site.enabled !== false && !site.maintenance" size="small" @click="setState('maintenance')">{{ t('certs.site.action.maintenance') }}</a-button>
    <a-button v-if="site.maintenance" size="small" type="primary" ghost @click="setState('enable')">{{ t('certs.site.action.restore') }}</a-button>
    <a-button v-else-if="site.enabled !== false" size="small" @click="setState('disable')">{{ t('certs.site.action.disable') }}</a-button>
    <a-button v-else size="small" type="primary" ghost @click="setState('enable')">{{ t('certs.site.action.enable') }}</a-button>
    <a-button size="small" @click="openEdit">{{ t('common.edit') }}</a-button>
    <a-button size="small" @click="openConf">{{ t('certs.site.action.config') }}</a-button>
    <!-- 仅 Compose 应用详情传入 projectId：取消关联保留站点与 nginx 配置，只解除应用归属 -->
    <a-popconfirm v-if="composeProjectId" :title="unlinkTitle" :ok-text="t('certs.site.action.unlink')" :cancel-text="t('certs.site.action.unlinkCancel')" @confirm="unlink">
      <a-button size="small">{{ t('certs.site.action.unlink') }}</a-button>
    </a-popconfirm>
    <a-popconfirm :title="deleteTitle" @confirm="remove">
      <a-button size="small" danger>{{ t('common.delete') }}</a-button>
    </a-popconfirm>
  </a-space>

  <!-- 编辑站点 -->
  <a-modal v-model:open="editOpen" :title="t('certs.site.edit.title')" @ok="saveSite" :width="560">
    <a-form layout="vertical">
      <a-form-item :label="t('certs.site.edit.domain')">
        <a-input v-model:value="form.domain" disabled placeholder="panel.example.com" />
      </a-form-item>
      <a-form-item :label="t('certs.site.edit.type')">
        <a-radio-group v-model:value="form.type" disabled>
          <a-radio value="proxy">{{ t('certs.site.edit.proxy') }}</a-radio>
          <a-radio value="static">{{ t('certs.site.edit.static') }}</a-radio>
        </a-radio-group>
      </a-form-item>
      <a-form-item v-if="form.type === 'proxy'" :label="t('certs.site.edit.upstream')">
        <a-input v-model:value="form.upstream" placeholder="127.0.0.1:8080" />
      </a-form-item>
      <a-form-item v-if="form.type === 'static'" :label="t('certs.site.edit.root')">
        <a-input v-model:value="form.root" :placeholder="form.root || t('certs.site.edit.rootPlaceholder')" />
      </a-form-item>
      <a-form-item :label="t('certs.site.edit.https')">
        <a-switch v-model:checked="form.ssl" />
        <span class="dim" style="margin-left: 8px">{{ t('certs.site.edit.httpsHint') }}</span>
      </a-form-item>
      <SiteSSLSource :form="form" />
      <a-form-item :label="t('certs.site.edit.remark')"><a-input v-model:value="form.remark" /></a-form-item>
      <a-form-item :label="t('certs.site.edit.maintenanceHtml')">
        <a-textarea v-model:value="form.maintenanceHtml" :rows="4" :placeholder="maintenancePlaceholder" />
      </a-form-item>
    </a-form>
  </a-modal>

  <!-- 配置编辑（nginx conf 高级模式） -->
  <a-modal v-model:open="confOpen" :title="t('certs.site.confirm.title')" :width="900" @ok="saveConf" :ok-text="t('certs.site.confirm.save')">
    <div style="height: 480px">
      <AceEditor v-model="confContent" mode="nginx" />
    </div>
  </a-modal>
</template>

<script setup lang="ts">
// SiteActions 站点行操作（维护/恢复、停用/启用、编辑、配置、[取消关联]、删除）。
// 「全部网站」页与「Compose 应用 → 项目 → 网站」共用；「取消关联」只在传入 composeProjectId 时出现。
// 所有操作完成后 emit('changed')，由父组件决定刷新方式。
import { computed, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { get, post, put, del } from '../api'
import AceEditor from './AceEditor.vue'
import SiteSSLSource from './SiteSSLSource.vue'
import { buildSiteSavePayload } from '../utils/siteSSL'

const props = defineProps<{ site: any; deleteTitle?: string; composeProjectId?: number }>()
const emit = defineEmits<{ (e: 'changed'): void }>()
const { t } = useI18n()

const editOpen = ref(false)
const confOpen = ref(false)
const confContent = ref('')
const form = ref<any>({})

const deleteTitle = computed(() => props.deleteTitle || t('certs.site.deleteConfirm'))
const unlinkTitle = computed(() => t('certs.site.unlinkConfirm'))

// 维护页 HTML 的占位符里要展示面板支持的变量，变量名本身保持字面量
const maintenancePlaceholder = computed(() => t('certs.site.edit.maintenanceHtmlPlaceholder', {
  domain: '{{domain}}', time: '{{time}}', message: '{{message}}',
}))

watch(() => props.site?.id, () => {
  editOpen.value = false
  confOpen.value = false
})

const setState = async (state: string) => {
  try {
    await post(`/api/sites/${props.site.id}/state`, { state })
    message.success(t('certs.site.toast.stateChanged'))
    emit('changed')
  } catch { /* 失败提示已由 axios 拦截器输出 */ }
}

const openEdit = () => {
  const s = props.site || {}
  // 回填完整字段：后端 Update 会覆盖 Type/Upstream/Root/SSL/MaintenanceHTML/Remark，
  // 未回填的字段会被清空；composeProjectId 不传，后端保留原关联。
  // sslCertPath/sslKeyPath 供「手动指定路径」回显；仓库选择是一次性动作不回填。
  form.value = {
    id: s.id, domain: s.domain, type: s.type, upstream: s.upstream, root: s.root,
    ssl: !!s.ssl, sslCertPath: s.sslCertPath || '', sslKeyPath: s.sslKeyPath || '', sslCertInfoId: null,
    remark: s.remark || '', maintenanceHtml: s.maintenanceHtml || '',
  }
  editOpen.value = true
}

const saveSite = async () => {
  const built = buildSiteSavePayload(form.value)
  if (built.error) { message.warning(built.error); return }
  try {
    await put(`/api/sites/${form.value.id}`, built.payload)
    message.success(t('certs.site.toast.saved'))
    editOpen.value = false
    emit('changed')
  } catch { /* 失败提示已由 axios 拦截器输出 */ }
}

const openConf = async () => {
  try {
    const d = await get(`/api/sites/${props.site.id}/conf`)
    if (!d?.content) { message.error(t('certs.site.toast.readConfFailed')); return }
    confContent.value = d.content
    confOpen.value = true
  } catch { /* 失败提示已由 axios 拦截器输出 */ }
}

const saveConf = async () => {
  try {
    await put(`/api/sites/${props.site.id}/conf`, { content: confContent.value })
    message.success(t('certs.site.toast.confSaved'))
    confOpen.value = false
    emit('changed')
  } catch { /* 失败提示已由 axios 拦截器输出 */ }
}

const unlink = async () => {
  if (!props.composeProjectId) return
  try {
    const r = await post(`/api/compose/${props.composeProjectId}/unlink`, { siteIds: [props.site.id] })
    message.success(r?.message || t('certs.site.toast.unlinked'))
    emit('changed')
  } catch { /* 失败提示已由 axios 拦截器输出 */ }
}

const remove = async () => {
  try {
    await del(`/api/sites/${props.site.id}`)
    message.success(t('certs.site.toast.deleted'))
    emit('changed')
  } catch { /* 失败提示已由 axios 拦截器输出 */ }
}
</script>

<style scoped>
/* 按钮组强制单行，宽度不足时交给表格横向滚动 */
.site-actions { white-space: nowrap; }
.dim { color: var(--color-slate); font-size: 12px; }
</style>
