<template>
  <a-modal v-model:open="open" :title="t('apps.check.title', { domain: site?.domain || '' })" :width="820" :footer="null">
    <a-tabs v-model:activeKey="tab" size="small" @change="onTabChange">
      <a-tab-pane key="config" :tab="t('apps.check.tabConfig')">
        <a-form layout="vertical" size="small" class="check-form">
          <a-row :gutter="16">
            <a-col :span="6">
              <a-form-item :label="t('apps.check.enabled')">
                <a-switch v-model:checked="form.enabled" />
              </a-form-item>
            </a-col>
            <a-col :span="6">
              <a-form-item :label="t('apps.check.interval')">
                <a-input-number v-model:value="form.intervalSec" :min="0" :max="3600" style="width: 100%" />
                <div class="hint">{{ t('apps.check.intervalHint', { interval: view?.effective?.intervalSec ?? 60 }) }}</div>
              </a-form-item>
            </a-col>
            <a-col :span="6">
              <a-form-item :label="t('apps.check.timeout')">
                <a-input-number v-model:value="form.timeoutSec" :min="0" :max="60" style="width: 100%" />
              </a-form-item>
            </a-col>
            <a-col :span="6">
              <a-form-item :label="t('apps.check.method')">
                <a-select v-model:value="form.method" :options="methodOptions" />
              </a-form-item>
            </a-col>
          </a-row>

          <a-row :gutter="16">
            <a-col :span="8">
              <a-form-item :label="t('apps.check.path')">
                <a-input v-model:value="form.path" placeholder="/" />
              </a-form-item>
            </a-col>
            <a-col :span="8">
              <a-form-item :label="t('apps.check.followRedirects')">
                <a-switch v-model:checked="form.followRedirects" />
              </a-form-item>
            </a-col>
            <a-col :span="8">
              <a-form-item :label="t('apps.check.maxRedirects')">
                <a-input-number v-model:value="form.maxRedirects" :min="1" :max="10" :disabled="!form.followRedirects" style="width: 100%" />
              </a-form-item>
            </a-col>
          </a-row>

          <a-form-item :label="t('apps.check.target')">
            <a-input v-model:value="form.targetUrl" placeholder="https://example.com/healthz" allow-clear />
            <div class="hint">{{ t('apps.check.targetHint') }}</div>
          </a-form-item>

          <a-form-item :label="t('apps.check.userAgent')">
            <a-input v-model:value="form.userAgent" :placeholder="view?.effective?.userAgent" allow-clear />
          </a-form-item>

          <a-row :gutter="16">
            <a-col :span="12">
              <a-form-item :label="t('apps.check.expectedStatus')">
                <a-select v-model:value="form.expectedStatus" mode="tags" :options="statusOptions" :token-separators="[',']" />
              </a-form-item>
            </a-col>
            <a-col :span="6">
              <a-form-item :label="t('apps.check.validateSsl')">
                <a-switch v-model:checked="form.validateSsl" />
              </a-form-item>
            </a-col>
            <a-col :span="6">
              <a-form-item :label="t('apps.check.expectedText')">
                <a-input v-model:value="form.expectedText" allow-clear />
              </a-form-item>
            </a-col>
          </a-row>

          <a-form-item :label="t('apps.check.notExpectedText')">
            <a-input v-model:value="form.notExpectedText" allow-clear />
          </a-form-item>

          <div class="section-title">{{ t('apps.check.headers') }}</div>
          <div v-for="(h, i) in form.headers" :key="i" class="hdr-row">
            <a-input v-model:value="h.key" :placeholder="t('apps.check.headerKey')" style="width: 240px" />
            <a-input v-model:value="h.value" :placeholder="t('apps.check.headerValue')" />
            <a-button type="text" danger @click="form.headers.splice(i, 1)">×</a-button>
          </div>
          <a-button size="small" @click="form.headers.push({ key: '', value: '' })">＋ {{ t('apps.check.addHeader') }}</a-button>

          <a-divider />
          <div class="section-title">{{ t('apps.check.alertEnabled') }}</div>
          <a-row :gutter="16">
            <a-col :span="6">
              <a-form-item :label="t('apps.check.alertEnabled')">
                <a-switch v-model:checked="form.alertEnabled" />
              </a-form-item>
            </a-col>
            <a-col :span="10">
              <a-form-item :label="t('apps.check.alertStatusCodes')">
                <a-select v-model:value="form.alertStatusCodes" mode="tags" :options="alertStatusOptions" :token-separators="[',']" :disabled="!form.alertEnabled" />
              </a-form-item>
            </a-col>
            <a-col :span="8">
              <a-form-item :label="t('apps.check.alertNetworkErrors')">
                <a-switch v-model:checked="form.alertNetworkErrors" :disabled="!form.alertEnabled" />
              </a-form-item>
            </a-col>
          </a-row>
          <a-row :gutter="16">
            <a-col :span="8">
              <a-form-item :label="t('apps.check.alertThreshold')">
                <a-input-number v-model:value="form.alertFailureThreshold" :min="1" :max="10" :disabled="!form.alertEnabled" style="width: 100%" />
              </a-form-item>
            </a-col>
            <a-col :span="8">
              <a-form-item :label="t('apps.check.alertCooldown')">
                <a-input-number v-model:value="form.alertCooldownSec" :min="0" :max="86400" :disabled="!form.alertEnabled" style="width: 100%" />
              </a-form-item>
            </a-col>
            <a-col :span="8">
              <a-form-item :label="t('apps.check.alertRecovery')">
                <a-switch v-model:checked="form.alertRecoveryEnabled" :disabled="!form.alertEnabled" />
              </a-form-item>
            </a-col>
          </a-row>
        </a-form>

        <a-alert v-if="testResult" :type="testResult.status === 'online' ? 'success' : 'error'" show-icon
          :message="t('apps.check.testResult')"
          :description="resultText(testResult)" closable @close="testResult = null" />

        <div class="modal-actions">
          <a-button @click="open = false">{{ t('common.cancel') }}</a-button>
          <a-button :loading="checking" @click="checkNow">{{ t('apps.check.now') }}</a-button>
          <a-button :loading="testing" @click="test">{{ t('apps.check.test') }}</a-button>
          <a-button type="primary" :loading="saving" @click="save">{{ t('apps.check.save') }}</a-button>
        </div>
      </a-tab-pane>

      <a-tab-pane key="history" :tab="t('apps.check.tabHistory')">
        <a-radio-group v-model:value="historyHours" size="small" button-style="solid" style="margin-bottom: 12px" @change="loadHistory">
          <a-radio-button :value="24">24h</a-radio-button>
          <a-radio-button :value="168">7d</a-radio-button>
          <a-radio-button :value="720">30d</a-radio-button>
        </a-radio-group>
        <a-spin :spinning="historyLoading">
          <template v-if="history.length">
            <a-row :gutter="16" class="stats">
              <a-col :span="8">
                <div class="stat">
                  <div class="stat-label">{{ t('apps.check.availability') }}</div>
                  <div class="stat-value">{{ availability == null ? '-' : availability + '%' }}</div>
                </div>
              </a-col>
              <a-col :span="8">
                <div class="stat">
                  <div class="stat-label">{{ t('apps.check.avgLatency') }}</div>
                  <div class="stat-value">{{ avgLatency == null ? '-' : avgLatency + ' ms' }}</div>
                </div>
              </a-col>
              <a-col :span="8">
                <div class="stat">
                  <div class="stat-label">{{ t('apps.check.certDays') }}</div>
                  <div class="stat-value">{{ certDays == null ? '-' : t('apps.check.days', { days: certDays }) }}</div>
                </div>
              </a-col>
            </a-row>

            <svg class="spark" viewBox="0 0 600 170" preserveAspectRatio="none">
              <line v-for="g in 4" :key="g" x1="12" :y1="12 + (g - 1) * 48" x2="588" :y2="12 + (g - 1) * 48" class="grid" />
              <polyline :points="chart.line" class="line" />
              <circle v-for="(p, i) in chart.dots" :key="i" :cx="p.cx" :cy="p.cy" r="2.5" :class="['dot', p.color]" />
            </svg>
            <div class="axis">
              <span>{{ fmtShortClock(history[0]?.at) }}</span>
              <span>{{ t('apps.check.latencyAxis', { max: chart.max }) }}</span>
              <span>{{ fmtShortClock(history[history.length - 1]?.at) }}</span>
            </div>
            <div class="legend">
              <span><i class="dot green" />{{ t('apps.status.online') }}</span>
              <span><i class="dot orange" />{{ t('apps.status.abnormal') }}</span>
              <span><i class="dot red" />{{ t('apps.status.offline') }}</span>
            </div>
          </template>
          <a-empty v-else :description="t('apps.check.historyEmpty')" />
        </a-spin>
      </a-tab-pane>
    </a-tabs>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, post, put } from '../api'
import { fmtShortClock } from '../utils/format'
import { checkErrorLabel, checkStatusLabel } from '../utils/siteCheck'

const props = defineProps<{ site: any }>()
const emit = defineEmits<{ (e: 'saved'): void }>()
const open = defineModel<boolean>('open', { required: true })
const { t } = useI18n()

const tab = ref('config')
const view = ref<any>(null)
const saving = ref(false)
const testing = ref(false)
const checking = ref(false)
const historyLoading = ref(false)
const testResult = ref<any>(null)
const history = ref<any[]>([])
const historyHours = ref(24)

const methodOptions = [
  { label: 'GET', value: 'GET' },
  { label: 'HEAD', value: 'HEAD' },
]
const statusOptions = [200, 201, 204, 301, 302, 401, 403, 404].map(code => ({ label: String(code), value: code }))
const alertStatusOptions = [500, 502, 503, 504, 429].map(code => ({ label: String(code), value: code }))

const form = reactive<any>({
  enabled: true,
  intervalSec: 0,
  timeoutSec: 0,
  method: 'GET',
  path: '/',
  targetUrl: '',
  userAgent: '',
  followRedirects: true,
  maxRedirects: 3,
  expectedStatus: [200],
  expectedText: '',
  notExpectedText: '',
  validateSsl: false,
  headers: [] as { key: string; value: string }[],
  alertEnabled: true,
  alertStatusCodes: [502, 503, 504],
  alertNetworkErrors: true,
  alertFailureThreshold: 2,
  alertRecoveryEnabled: true,
  alertCooldownSec: 900,
})

function applyConfig(data: any) {
  view.value = data
  const c = data?.config || {}
  Object.assign(form, {
    enabled: c.enabled ?? true,
    intervalSec: c.intervalSec ?? 0,
    timeoutSec: c.timeoutSec ?? 0,
    method: c.method || 'GET',
    path: c.path || '/',
    targetUrl: c.targetUrl || '',
    userAgent: c.userAgent || '',
    followRedirects: c.followRedirects ?? true,
    maxRedirects: c.maxRedirects || 3,
    expectedStatus: (c.expectedStatus?.length ? c.expectedStatus : [200]).map(Number),
    expectedText: c.expectedText || '',
    notExpectedText: c.notExpectedText || '',
    validateSsl: !!c.validateSsl,
    headers: Object.entries(c.headers || {}).map(([key, value]) => ({ key, value: String(value) })),
    alertEnabled: c.alertEnabled ?? true,
    alertStatusCodes: (c.alertStatusCodes?.length ? c.alertStatusCodes : [502, 503, 504]).map(Number),
    alertNetworkErrors: c.alertNetworkErrors ?? true,
    alertFailureThreshold: c.alertFailureThreshold || 2,
    alertRecoveryEnabled: c.alertRecoveryEnabled ?? true,
    alertCooldownSec: c.alertCooldownSec ?? 900,
  })
}

const load = async () => {
  if (!props.site?.id) return
  try {
    applyConfig(await get(`/api/sites/${props.site.id}/check`))
    if (tab.value === 'history') await loadHistory()
  } catch { /* 全局拦截器已提示 */ }
}

const loadHistory = async () => {
  if (!props.site?.id) return
  historyLoading.value = true
  try {
    const data = await get(`/api/sites/${props.site.id}/checks`, { hours: historyHours.value })
    history.value = data?.samples || []
  } catch {
    history.value = []
  } finally {
    historyLoading.value = false
  }
}

const onTabChange = (key: string) => { if (key === 'history') loadHistory() }

watch(() => props.site?.id, () => { if (open.value) load() })
watch(open, (v) => { if (v) load() })

const headersObject = () => {
  const out: Record<string, string> = {}
  for (const h of form.headers) {
    const key = String(h.key || '').trim()
    if (key) out[key] = String(h.value || '')
  }
  return out
}

const payload = () => ({
  enabled: !!form.enabled,
  intervalSec: Number(form.intervalSec) || 0,
  timeoutSec: Number(form.timeoutSec) || 0,
  method: form.method,
  path: form.path || '/',
  targetUrl: String(form.targetUrl || '').trim(),
  userAgent: form.userAgent || '',
  followRedirects: !!form.followRedirects,
  maxRedirects: Number(form.maxRedirects) || 3,
  expectedStatus: form.expectedStatus.map(Number).filter((n: number) => n >= 100 && n <= 599),
  expectedText: form.expectedText || '',
  notExpectedText: form.notExpectedText || '',
  validateSsl: !!form.validateSsl,
  headers: headersObject(),
  alertEnabled: !!form.alertEnabled,
  alertStatusCodes: form.alertStatusCodes.map(Number).filter((n: number) => n >= 100 && n <= 599),
  alertNetworkErrors: !!form.alertNetworkErrors,
  alertFailureThreshold: Number(form.alertFailureThreshold) || 2,
  alertRecoveryEnabled: !!form.alertRecoveryEnabled,
  alertCooldownSec: Number(form.alertCooldownSec) || 0,
})

const save = async () => {
  if (!props.site?.id) return
  saving.value = true
  try {
    applyConfig(await put(`/api/sites/${props.site.id}/check`, payload()))
    message.success(t('apps.check.saved'))
    emit('saved')
  } catch { /* 全局拦截器已提示 */ } finally {
    saving.value = false
  }
}

const test = async () => {
  if (!props.site?.id) return
  testing.value = true
  testResult.value = null
  try {
    testResult.value = await post(`/api/sites/${props.site.id}/check/test`, payload())
  } catch { /* 全局拦截器已提示 */ } finally {
    testing.value = false
  }
}

const checkNow = async () => {
  if (!props.site?.id) return
  checking.value = true
  try {
    const info = await post(`/api/sites/${props.site.id}/check/now`)
    testResult.value = info
    message.success(t('apps.check.checkNowDone'))
    emit('saved')
    if (tab.value === 'history') await loadHistory()
  } catch { /* 全局拦截器已提示 */ } finally {
    checking.value = false
  }
}

const resultText = (r: any) => {
  const parts = [
    checkStatusLabel(t, r.status),
    r.code ? `HTTP ${r.code}` : '',
    r.latencyMs != null ? `${r.latencyMs} ms` : '',
    checkErrorLabel(t, r.errorType),
  ]
  if (r.error) parts.push(r.error)
  return [...new Set(parts.filter(Boolean))].join(' · ')
}

const availability = computed(() => {
  if (!history.value.length) return null
  let total = 0
  let ok = 0
  for (const s of history.value) {
    total += s.total || 1
    ok += s.online != null ? s.online : (s.status === 'online' ? 1 : 0)
  }
  return total ? Math.round((ok / total) * 1000) / 10 : null
})
const avgLatency = computed(() => {
  const rows = history.value.filter(s => (s.online == null || s.online > 0) && s.latencyMs >= 0)
  if (!rows.length) return null
  return Math.round(rows.reduce((sum, s) => sum + s.latencyMs, 0) / rows.length)
})
const certDays = computed(() => {
  for (let i = history.value.length - 1; i >= 0; i--) {
    const v = history.value[i].certDays
    if (v != null && v >= 0) return v
  }
  return null
})

const chart = computed(() => {
  const rows = history.value
  if (!rows.length) return { line: '', dots: [], max: 100 }
  const w = 600, h = 170, padX = 12, padY = 12
  const max = Math.max(100, ...rows.map(s => Math.max(0, s.latencyMs || 0)))
  const n = rows.length
  const x = (i: number) => padX + (n === 1 ? (w - 2 * padX) / 2 : i * (w - 2 * padX) / (n - 1))
  const y = (v: number) => h - padY - (Math.max(0, v) / max) * (h - 2 * padY)
  const dots = rows.map((s, i) => ({
    cx: x(i), cy: y(s.latencyMs || 0),
    color: s.status === 'online' ? 'green' : s.status === 'offline' ? 'red' : 'orange',
  }))
  return { line: rows.map((s, i) => `${x(i)},${y(s.latencyMs || 0)}`).join(' '), dots, max }
})
</script>

<style scoped>
.check-form :deep(.ant-form-item) { margin-bottom: 10px; }
.hint { color: var(--color-slate); font-size: 12px; line-height: 1.4; margin-top: 2px; }
.section-title { font-weight: 600; margin: 8px 0 6px; }
.hdr-row { display: flex; gap: 8px; align-items: center; margin-bottom: 6px; }
.modal-actions { display: flex; justify-content: flex-end; gap: 8px; margin-top: 16px; }
.stats { margin-bottom: 12px; }
.stat { border: 1px solid var(--color-border); border-radius: 6px; padding: 8px 12px; }
.stat-label { color: var(--color-slate); font-size: 12px; }
.stat-value { font-size: 20px; font-weight: 600; }
.spark { width: 100%; height: 170px; border: 1px solid var(--color-border); border-radius: 6px; background: var(--color-fill-1); }
.grid { stroke: var(--color-border); stroke-width: 1; }
.line { fill: none; stroke: #1677ff; stroke-width: 1.5; }
.dot.green { fill: #52c41a; }
.dot.orange { fill: #faad14; }
.dot.red { fill: #ff4d4f; }
.axis { display: flex; justify-content: space-between; color: var(--color-slate); font-size: 12px; margin-top: 4px; }
.legend { display: flex; gap: 16px; color: var(--color-slate); font-size: 12px; margin-top: 6px; }
.legend .dot { display: inline-block; width: 8px; height: 8px; border-radius: 50%; margin-right: 4px; }
.legend .green { background: #52c41a; }
.legend .orange { background: #faad14; }
.legend .red { background: #ff4d4f; }
</style>