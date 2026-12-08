<template>
  <a-modal
    :open="open" :title="editing ? '编辑跨主机转发' : '新建跨主机转发'"
    width="620px" :confirm-loading="saving" destroy-on-close
    ok-text="保存并下发" cancel-text="取消"
    @ok="submit" @cancel="close"
  >
    <a-alert
      type="info" show-icon class="mb"
      message="流量经入口主机公网端口进入，由面板中继到目标主机的 Agent，再由它拨本地端口；两端都不需要额外公网入站。"
    />

    <a-form layout="vertical" :model="form" class="mt">
      <a-form-item label="规则名称">
        <a-input v-model:value="form.name" placeholder="例如：美西公网访问本机 Web 面板" allow-clear />
      </a-form-item>

      <div class="grid2">
        <a-form-item label="入口主机（监听端）" required>
          <a-select
            v-model:value="form.srcHostId" :options="srcOptions"
            placeholder="选择入口主机" @change="onSrcChange"
          />
        </a-form-item>
        <a-form-item label="监听端口" required>
          <a-input-number v-model:value="form.listenPort" :min="1" :max="65535" class="w-full" placeholder="8080" />
        </a-form-item>
      </div>

      <div class="grid2">
        <a-form-item label="目标主机" required>
          <a-select
            v-model:value="form.dstHostId" :options="dstOptions"
            placeholder="选择目标主机" @change="onDstChange"
          />
        </a-form-item>
        <a-form-item label="目标本地端口" required>
          <a-input-number v-model:value="form.dstPort" :min="1" :max="65535" class="w-full" placeholder="3000" />
        </a-form-item>
      </div>

      <div class="grid2">
        <a-form-item label="目标本地地址">
          <a-input v-model:value="form.dstAddr" placeholder="127.0.0.1" />
          <template #extra>目标主机上服务的监听地址，默认 127.0.0.1（仅本机回环）。</template>
        </a-form-item>
        <a-form-item label="协议">
          <a-select v-model:value="form.protocol" :options="protoOptions" />
        </a-form-item>
      </div>

      <a-form-item label="来源 CIDR 过滤">
        <a-input v-model:value="form.cidrText" placeholder="0.0.0.0/0（留空或该值表示不限来源）" />
      </a-form-item>

      <a-alert
        v-if="highRisk" type="warning" show-icon class="mb"
        message="高危端口暴露：目标端口属于常见数据库/管理端口且监听所有地址。请确认来源限制，并勾选下方风险确认。"
      />
      <a-checkbox v-if="highRisk" v-model:checked="form.riskAck">
        我已确认该端口暴露到公网的风险
      </a-checkbox>
    </a-form>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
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

const srcOptions = computed(() => (props.hosts || [])
  .filter(h => !h.local)
  .map(h => {
    const why = !h.online ? '离线' : capsOf(h).includes('relay') ? '' : '需升级 Agent'
    return {
      value: h.id,
      label: `${h.name || h.id}${h.meshIp ? ' · ' + h.meshIp : ''}${why ? '（' + why + '）' : ''}`,
      disabled: !h.online || !capsOf(h).includes('relay'),
    }
  }))

const dstOptions = computed(() => (props.hosts || [])
  .map(h => {
    const why = h.local ? '' : !h.online ? '离线' : capsOf(h).includes('relay') ? '' : '需升级 Agent'
    return {
      value: h.id,
      label: `${h.name || h.id}${h.meshIp ? ' · ' + h.meshIp : ''}${why ? '（' + why + '）' : ''}`,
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
  if (!form.srcHostId) return message.warning('请选择入口主机')
  if (!form.dstHostId) return message.warning('请选择目标主机')
  if (form.srcHostId === form.dstHostId) return message.warning('入口主机与目标主机不能相同')
  if (!form.listenPort || !form.dstPort) return message.warning('请填写监听端口与目标端口')
  if (highRisk.value && !form.riskAck) return message.warning('请先勾选风险确认')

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
    message.success(editing.value ? '已保存并重新下发' : '已创建并下发到入口主机')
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
