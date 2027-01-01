<template>
  <a-modal
    :open="open"
    :title="isEdit ? t('hosts.editor.titleEdit') : t('hosts.editor.titleCreate')"
    :width="narrow ? '94vw' : 540"
    :mask-closable="false"
    :confirm-loading="saving"
    :ok-text="t('common.save')"
    :cancel-text="t('common.cancel')"
    @ok="submit"
    @update:open="onOpenChange"
  >
    <a-form layout="vertical" class="host-form" @submit.prevent>
      <a-row :gutter="12">
        <a-col :xs="24" :sm="12">
          <a-form-item :label="t('hosts.editor.name')" class="host-form__item">
            <a-input v-model:value="form.name" :placeholder="t('hosts.editor.namePh')" :maxlength="64" allow-clear />
          </a-form-item>
        </a-col>
        <a-col :xs="24" :sm="12">
          <a-form-item :label="t('hosts.editor.group')" class="host-form__item">
            <a-input v-model:value="form.group" :placeholder="t('hosts.editor.groupPh')" :maxlength="64" allow-clear />
          </a-form-item>
        </a-col>
      </a-row>
      <a-form-item :label="t('hosts.editor.authType')" class="host-form__item">
        <a-radio-group v-model:value="form.authType" button-style="solid" class="host-auth-switch">
          <a-radio-button value="password">{{ t('hosts.editor.authPassword') }}</a-radio-button>
          <a-radio-button value="key">{{ t('hosts.editor.authKey') }}</a-radio-button>
          <a-radio-button v-if="canUseAgent" value="none">{{ t('hosts.editor.authAgent') }}</a-radio-button>
        </a-radio-group>
      </a-form-item>
      <a-alert
        v-if="form.authType === 'none'"
        type="info" show-icon
        :message="t('hosts.editor.authAgent')"
        :description="t('hosts.editor.agentOnlyHint')"
        class="host-form__hint"
      />
      <template v-else>
        <a-row :gutter="12">
          <a-col :span="16">
            <a-form-item :label="t('hosts.editor.host')" required class="host-form__item">
              <a-input v-model:value="form.host" :placeholder="t('hosts.editor.hostPh')" allow-clear />
            </a-form-item>
          </a-col>
          <a-col :span="8">
            <a-form-item :label="t('hosts.editor.port')" class="host-form__item">
              <a-input-number v-model:value="form.port" :min="1" :max="65535" style="width: 100%" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-form-item :label="t('hosts.editor.username')" class="host-form__item">
          <a-input v-model:value="form.username" placeholder="root" allow-clear />
        </a-form-item>
        <a-form-item v-if="form.authType === 'password'" :label="t('hosts.editor.password')" class="host-form__item">
          <a-input-password
            v-model:value="form.password"
            :placeholder="keepsPassword ? t('hosts.editor.passwordKeepPh') : t('hosts.editor.passwordPh')"
            autocomplete="new-password"
          />
        </a-form-item>
        <template v-else>
          <a-form-item
            :label="t('hosts.editor.privateKey')"
            :extra="keepsKey ? t('hosts.editor.privateKeyKeepPh') : undefined"
            class="host-form__item"
          >
            <a-textarea
              v-model:value="form.privateKey"
              :rows="5"
              class="host-form__key"
              :placeholder="keepsKey ? t('hosts.editor.privateKeyKeepPh') : t('hosts.editor.privateKeyPh')"
            />
          </a-form-item>
          <a-form-item :label="t('hosts.editor.passphrase')" class="host-form__item">
            <a-input-password v-model:value="form.passphrase" :placeholder="t('hosts.editor.passphrasePh')" autocomplete="new-password" />
          </a-form-item>
        </template>
      </template>
      <template v-if="!isEdit">
        <a-checkbox v-model:checked="form.install">{{ t('hosts.editor.installAfterSave') }}</a-checkbox>
        <template v-if="form.install">
          <a-form-item :label="t('hosts.editor.panelUrl')" class="host-form__item host-form__panel-url">
            <a-input v-model:value="form.panelUrl" :placeholder="defaultPanelUrl" />
            <div class="host-form__tip">{{ t('hosts.editor.panelUrlHint') }}</div>
          </a-form-item>
        </template>
      </template>
    </a-form>
  </a-modal>

  <!-- Agent 安装输出：创建成功但安装失败时展示脚本输出供排查 -->
  <a-modal v-model:open="outOpen" :title="t('hosts.editor.installOutput')" :footer="null" :width="narrow ? '94vw' : 760">
    <pre class="out-box mono">{{ output }}</pre>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { post } from '../../api'

const props = defineProps<{ open: boolean; host?: Record<string, any> | null }>()
const emit = defineEmits<{
  (e: 'update:open', v: boolean): void
  (e: 'saved', r: any): void
}>()

const { t } = useI18n()
const defaultPanelUrl = `${location.protocol}//${location.host}`

// 与终端页/主机页共用弹框：窄屏收窄到视口宽度，桌面固定 540
const narrow = ref(false)
const mq = window.matchMedia('(max-width: 767px)')
const syncNarrow = () => { narrow.value = mq.matches }
onMounted(() => { syncNarrow(); mq.addEventListener('change', syncNarrow) })
onUnmounted(() => mq.removeEventListener('change', syncNarrow))

const form = reactive({
  id: 0,
  name: '',
  group: '',
  host: '',
  port: 22,
  username: 'root',
  authType: 'password' as 'password' | 'key' | 'none',
  password: '',
  privateKey: '',
  passphrase: '',
  panelUrl: '',
  install: true,
})
const saving = ref(false)
const outOpen = ref(false)
const output = ref('')

const isEdit = computed(() => !!props.host?.id)
// 只有编辑纯 Agent 主机时才出现「Agent 托管」选项；新建必须选密码或私钥
const canUseAgent = computed(() => !!props.host?.id && props.host?.authType === 'none')
// 编辑已有同认证方式的主机时，凭据留空表示沿用已存值
const keepsPassword = computed(() => isEdit.value && props.host?.authType === 'password')
const keepsKey = computed(() => isEdit.value && props.host?.authType === 'key')

const resetForm = () => {
  const h = props.host || {}
  const keep = !!h.id && h.authType === 'none'
  Object.assign(form, {
    id: h.id || 0,
    name: h.name || '',
    group: h.group || '',
    host: h.host || '',
    port: Number(h.port) > 0 ? Number(h.port) : 22,
    username: h.username || 'root',
    authType: keep ? 'none' : (h.authType === 'key' ? 'key' : 'password'),
    password: '',
    privateKey: '',
    passphrase: '',
    panelUrl: '',
    install: !h.id,
  })
}
watch(() => props.open, (v) => { if (v) resetForm() })

const onOpenChange = (v: boolean) => emit('update:open', v)

const validate = () => {
  if (form.authType === 'none') return true
  if (!form.host.trim()) {
    message.warning(t('hosts.editor.hostRequired'))
    return false
  }
  if (form.authType === 'password' && !keepsPassword.value && !form.password) {
    message.warning(t('hosts.editor.passwordRequired'))
    return false
  }
  if (form.authType === 'key' && !keepsKey.value && !form.privateKey.trim()) {
    message.warning(t('hosts.editor.privateKeyRequired'))
    return false
  }
  return true
}

const closeWithSaved = (r: any) => {
  emit('update:open', false)
  emit('saved', r)
}

const submit = async () => {
  if (saving.value || !validate()) return
  const payload: Record<string, any> = {
    name: form.name.trim(),
    group: form.group.trim(),
    host: form.host.trim(),
    port: form.port || 22,
    username: form.username.trim() || 'root',
    authType: form.authType,
    password: form.password,
    privateKey: form.privateKey,
    passphrase: form.passphrase,
  }
  if (isEdit.value) payload.id = form.id
  else {
    payload.install = form.install
    payload.panelUrl = form.install ? form.panelUrl.trim() : ''
  }
  saving.value = true
  try {
    const r = await post<any>('/api/hosts', payload)
    if (r.ok === false) {
      // 主机记录已保存，只是 Agent 安装失败：关闭弹框让主机回到列表（可在列表重试安装），
      // 避免再次提交同一份新建表单生成重复记录。
      message.error(r.error || t('hosts.editor.installFailed'))
      output.value = r.output || ''
      outOpen.value = !!output.value
      closeWithSaved(r)
      return
    }
    message.success(!isEdit.value && form.install ? t('hosts.editor.savedAndInstalled') : t('hosts.editor.saved'))
    closeWithSaved(r)
  } catch {
    // 校验失败的错误提示由 axios 拦截器统一弹出，保持弹窗打开
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.host-form { display: flex; flex-direction: column; }
.host-form__item { margin-bottom: 14px; }
.host-form :deep(.ant-form-item-label) { padding-bottom: 4px; }
.host-form :deep(.ant-form-item-label > label) { font-size: 12.5px; color: var(--color-slate); }
.host-auth-switch { display: flex; width: 100%; }
.host-auth-switch :deep(.ant-radio-button-wrapper) {
  flex: 1 1 0; text-align: center; padding-inline: 6px;
  font-size: 12.5px; white-space: nowrap;
}
.host-form__key, .host-form__key :deep(textarea) {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 12.5px;
}
.host-form__hint { margin-top: 2px; }
.host-form__panel-url { margin-top: 12px; }
.host-form__tip { margin-top: 4px; font-size: 12px; color: var(--color-slate); }
.out-box { max-height: 60vh; overflow: auto; margin: 0; font-size: 12px; white-space: pre-wrap; }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
</style>
