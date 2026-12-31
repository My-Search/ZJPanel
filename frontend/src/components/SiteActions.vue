<template>
  <RowActions class="site-actions">
    <a-button size="small" @click="openEdit">{{ t('common.edit') }}</a-button>
    <a-button size="small" @click="openConf">{{ t('certs.site.action.config') }}</a-button>
    <template #more>
      <a-menu-item v-if="site.enabled !== false && !site.maintenance" key="maintenance" @click="setState('maintenance')">{{ t('certs.site.action.maintenance') }}</a-menu-item>
      <a-menu-item v-if="site.maintenance" key="restore" @click="setState('enable')">{{ t('certs.site.action.restore') }}</a-menu-item>
      <a-menu-item v-else-if="site.enabled !== false" key="disable" @click="setState('disable')">{{ t('certs.site.action.disable') }}</a-menu-item>
      <a-menu-item v-else key="enable" @click="setState('enable')">{{ t('certs.site.action.enable') }}</a-menu-item>
      <a-menu-divider />
      <a-menu-item v-if="composeProjectId" key="unlink" @click="confirmAction('unlink')">{{ t('certs.site.action.unlink') }}</a-menu-item>
      <a-menu-item key="delete" danger @click="confirmAction('delete')">{{ t('common.delete') }}</a-menu-item>
    </template>
  </RowActions>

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
import { computed, defineAsyncComponent, ref, watch } from 'vue'
import { Modal, message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { get, post, put, del } from '../api'
import RowActions from '../shared/ui/RowActions.vue'
import type { Site } from '../api/resources'
import SiteSSLSource from './SiteSSLSource.vue'
import { buildSiteSavePayload } from '../utils/siteSSL'

const AceEditor = defineAsyncComponent(() => import('./AceEditor.vue'))
const props = defineProps<{ site: Site; deleteTitle?: string; composeProjectId?: number }>()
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
  const s = props.site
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
    const d = await get<{ content: string }>(`/api/sites/${props.site.id}/conf`)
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

// 弹层确认时固定对象；刷新、切换项目不能把确认应用到另一条记录。
function confirmAction(action: 'unlink' | 'delete') {
  const { id, domain } = props.site
  const projectId = props.composeProjectId
  const deleting = action === 'delete'
  Modal.confirm({
    title: deleting ? deleteTitle.value : unlinkTitle.value,
    content: domain,
    okText: deleting ? t('common.delete') : t('certs.site.action.unlink'),
    okType: deleting ? 'danger' : 'primary',
    cancelText: deleting ? t('common.cancel') : t('certs.site.action.unlinkCancel'),
    async onOk() {
      if (deleting) {
        await del(`/api/sites/${id}`)
        message.success(t('certs.site.toast.deleted'))
      } else if (projectId) {
        const r = await post<{ message?: string }>(`/api/compose/${projectId}/unlink`, { siteIds: [id] })
        message.success(r.message || t('certs.site.toast.unlinked'))
      }
      emit('changed')
    },
  })
}
</script>

<style scoped>
.dim { color: var(--color-slate); font-size: 12px; }
</style>
