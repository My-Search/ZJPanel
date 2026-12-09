<template>
  <a-modal
    :open="open" :title="editing ? t('mesh.modal.titleEdit') : t('mesh.modal.titleCreate')"
    width="620px" :confirm-loading="saving" destroy-on-close
    :ok-text="t('mesh.modal.saveAndApply')" :cancel-text="t('common.cancel')"
    @ok="submit" @cancel="close"
  >
    <a-alert
      type="info" show-icon class="mb"
      :message="t('mesh.modal.intro')"
    />

    <a-form layout="vertical" :model="form" class="mt">
      <a-form-item :label="t('mesh.modal.nameLabel')">
        <a-input v-model:value="form.name" :placeholder="t('mesh.modal.namePlaceholder')" allow-clear />
      </a-form-item>

      <div class="grid2">
        <a-form-item :label="t('mesh.modal.srcLabel')" required>
          <a-select
            v-model:value="form.srcHostId" :options="srcOptions"
            :placeholder="t('mesh.modal.srcPlaceholder')" @change="onSrcChange"
          />
        </a-form-item>
        <a-form-item :label="t('mesh.modal.listenPortLabel')" required>
          <a-input-number v-model:value="form.listenPort" :min="1" :max="65535" class="w-full" placeholder="8080" />
        </a-form-item>
      </div>

      <div class="grid2">
        <a-form-item :label="t('mesh.modal.dstLabel')" required>
          <a-select
            v-model:value="form.dstHostId" :options="dstOptions"
            :placeholder="t('mesh.modal.dstPlaceholder')" @change="onDstChange"
          />
        </a-form-item>
        <a-form-item :label="t('mesh.modal.dstPortLabel')" required>
          <a-input-number v-model:value="form.dstPort" :min="1" :max="65535" class="w-full" placeholder="3000" />
        </a-form-item>
      </div>

      <div class="grid2">
        <a-form-item :label="t('mesh.modal.dstAddrLabel')">
          <a-input v-model:value="form.dstAddr" placeholder="127.0.0.1" />
          <template #extra>{{ t('mesh.modal.dstAddrExtra') }}</template>
        </a-form-item>
        <a-form-item :label="t('mesh.modal.protocolLabel')">
          <a-select v-model:value="form.protocol" :options="protoOptions" />
        </a-form-item>
      </div>

      <a-form-item :label="t('mesh.modal.cidrLabel')">
        <a-input v-model:value="form.cidrText" :placeholder="t('mesh.modal.cidrPlaceholder')" />
      </a-form-item>

      <a-alert
        v-if="highRisk" type="warning" show-icon class="mb"
        :message="t('mesh.modal.highRisk')"
      />
      <a-checkbox v-if="highRisk" v-model:checked="form.riskAck">
        {{ t('mesh.modal.riskAck') }}
      </a-checkbox>
    </a-form>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { post, put } from '../api'

const props = defineProps<{
  open: boolean
  hosts: any[]
  rule?: any | null
  presetSrcId?: number | null
  presetDstId?: number | null
}>()
const emit = defineEmits<{ (e: 'update:open', v: boolean): void; (e: 'saved'): void }>()
const { t } = useI18n()

const HIGH_RISK = [22, 2375, 2376, 3306, 5432, 6379, 9000, 9200, 11211, 27017, 5672, 6443]

const editing = computed(() => !!props.rule?.id)
const saving = ref(false)

const form = reactive({
  name: '', srcHostId: undefined as number | undefined, listenPort: undefined as number | undefined,
  dstHostId: undefined as number | undefined, dstPort: undefined as number | undefined,
  dstAddr: '127.0.0.1', protocol: 'tcp', cidrText: '', riskAck: false,
})

const protoOptions = [
  { value: 'tcp', label: 'TCP' },
  { value: 'udp', label: 'UDP' },
]

const capsOf = (h: any) => String(h?.caps || '').split(',').map(s => s.trim()).filter(Boolean)
const canRelay = (h: any) => !!h && (h.local || (h.online && capsOf(h).includes('relay')))

const hostLabel = (h: any, why: string) => {
  const base = `${h.name || h.id}${h.meshIp ? ' · ' + h.meshIp : ''}`
  return why ? t('mesh.modal.hostOptionWhy', { name: base, why }) : base
}

const srcOptions = computed(() => (props.hosts || [])
  .filter(h => !h.local)
  .map(h => {
    const why = !h.online ? t('mesh.modal.offline') : capsOf(h).includes('relay') ? '' : t('mesh.modal.needUpgrade')
    return {
      value: h.id,
      label: hostLabel(h, why),
      disabled: !h.online || !capsOf(h).includes('relay'),
    }
  }))

const dstOptions = computed(() => (props.hosts || [])
  .map(h => {
    const why = h.local ? '' : !h.online ? t('mesh.modal.offline') : capsOf(h).includes('relay') ? '' : t('mesh.modal.needUpgrade')
    return {
      value: h.id,
      label: hostLabel(h, why),
      disabled: !canRelay(h),
    }
  }))

const highRisk = computed(() =>
  form.listenPort != null && HIGH_RISK.includes(Number(form.dstPort)) &&
  (!form.cidrText.trim() || ['0.0.0.0/0', '::/0'].includes(form.cidrText.trim())))

// 弹窗打开时按编辑/新建预填。
watch(() => props.open, (v) => {
  if (!v) return
  const r = props.rule
  if (r) {
    form.name = r.name || ''
    form.srcHostId = r.srcHostId
    form.listenPort = r.listenPort
    form.dstHostId = r.dstHostId
    form.dstPort = r.dstPort
    form.dstAddr = r.dstAddr || '127.0.0.1'
    form.protocol = r.protocol || 'tcp'
    form.cidrText = r.sourceCidrs || ''
    form.riskAck = false
  } else {
    form.name = ''
    form.srcHostId = props.presetSrcId || undefined
    form.listenPort = undefined
    form.dstHostId = props.presetDstId || undefined
    form.dstPort = undefined
    form.dstAddr = '127.0.0.1'
    form.protocol = 'tcp'
    form.cidrText = ''
    form.riskAck = false
  }
})

const onSrcChange = () => {
  if (form.srcHostId && form.srcHostId === form.dstHostId) form.dstHostId = undefined
}
const onDstChange = () => {
  if (form.srcHostId && form.srcHostId === form.dstHostId) form.dstHostId = undefined
}

const close = () => emit('update:open', false)

const submit = async () => {
  if (!form.srcHostId) return message.warning(t('mesh.modal.warnSrcRequired'))
  if (!form.dstHostId) return message.warning(t('mesh.modal.warnDstRequired'))
  if (form.srcHostId === form.dstHostId) return message.warning(t('mesh.modal.warnSameHost'))
  if (!form.listenPort || !form.dstPort) return message.warning(t('mesh.modal.warnPortsRequired'))
  if (highRisk.value && !form.riskAck) return message.warning(t('mesh.modal.warnRiskAck'))

  const hostName = (id?: number) => {
    const h = (props.hosts || []).find((x: any) => x.id === id)
    return h?.name || String(id || '')
  }

  const payload = {
    srcHostId: form.srcHostId,
    dstHostId: form.dstHostId,
    // 自动名用主机名而不是 ID：拓扑上直接显示也能看懂「谁转到谁」。
    name: form.name.trim() || `${hostName(form.srcHostId)}→${hostName(form.dstHostId)}`,
    listenAddr: '0.0.0.0',
    listenPort: Number(form.listenPort),
    dstAddr: form.dstAddr.trim() || '127.0.0.1',
    dstPort: Number(form.dstPort),
    protocol: form.protocol,
    sourceCidrs: form.cidrText.trim() ? [form.cidrText.trim()] : [],
    riskAck: form.riskAck,
  }
  saving.value = true
  try {
    if (editing.value) await put(`/api/mesh/rules/${props.rule.id}`, payload)
    else await post('/api/mesh/rules', payload)
    message.success(editing.value ? t('mesh.modal.msgSaved') : t('mesh.modal.msgCreated'))
    emit('saved')
    close()
  } catch { /* 拦截器已提示 */ } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.mb { margin-bottom: 12px; }
.mt { margin-top: 4px; }
.grid2 { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
.w-full { width: 100%; }
@media (max-width: 560px) {
  .grid2 { grid-template-columns: 1fr; gap: 0; }
}
</style>
