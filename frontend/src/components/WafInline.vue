<template>
  <a-spin :spinning="busy">
    <a-result v-if="!view || !draft || !health" status="info" :title="t('edge.unavailable')">
      <template #extra><a-button @click="load">{{ t('common.refresh') }}</a-button></template>
    </a-result>
    <section v-else class="edge">
      <!-- 生效链路条：样式对齐「事后防护（封禁IP）」，展示实时检测 → CC 防护 → nginx 执行 -->
      <div class="pipeline">
        <span class="pipe-title">{{ t('waf.pipeline.title') }}</span>
        <span class="pipe-node" :class="modeState"><i class="pipe-dot"></i>{{ t('edge.pipeline.detect') }} · {{ modeText }}</span>
        <span class="pipe-arrow">→</span>
        <span class="pipe-node" :class="ccState"><i class="pipe-dot"></i>{{ t('edge.cc') }} · {{ ccTag }}</span>
        <span class="pipe-arrow">→</span>
        <span class="pipe-node" :class="enforceState"><i class="pipe-dot"></i>{{ t('edge.pipeline.enforce') }} · {{ healthShort }}</span>
        <HelpTip :text="healthMessage" />
        <a-tag v-if="props.active && saving" color="processing" class="pipe-tag">{{ t('edge.saving') }}</a-tag>
        <a-tag v-else-if="props.active && saveFailed" color="error" class="pipe-tag">{{ t('edge.saveFailed') }}</a-tag>
        <a-button size="small" class="push" :disabled="saving || dirty || stale" @click="managing = true">{{ t('edge.manage') }}</a-button>
        <a-button size="small" @click="reload">{{ t('common.refresh') }}</a-button>
      </div>
      <a-alert v-if="props.active && stale" show-icon type="warning" :message="t('edge.stale')" />
      <a-alert v-if="healthLevel === 'warning' || healthLevel === 'error'" :type="healthLevel" show-icon :message="healthMessage" />

      <!-- 默认策略保持即改即存；批量和跨站点编辑使用独立草稿。 -->
      <a-row :gutter="12">
        <a-col :xs="24" :lg="12">
          <a-card size="small" :body-style="{ paddingTop: '12px' }">
            <template #title>{{ t('edge.defaultPolicy') }}<HelpTip :text="t('edge.policyHint')" /></template>
            <template #extra>
              <a-tag :color="modeTagColor">{{ modeTagText }}</a-tag>
            </template>
            <a-form v-if="profile" layout="vertical" class="form-grid">
              <a-form-item :label="t('edge.mode')">
                <a-select v-model:value="profile.mode" :options="options(['off','observe','block'])" />
              </a-form-item>
              <a-form-item :label="t('edge.bodyLimit')">
                <a-input-number v-model:value="profile.bodyKB" :min="1" :max="16384" :precision="0" />
              </a-form-item>
            </a-form>
            <div v-if="profile" class="dim detect-note">{{ t('edge.inspection') }} · {{ t('edge.' + (profile.inspection || 'off')) }} <HelpTip :text="t('edge.detectSummary')" />
              <span v-if="overrides"> · {{ t('edge.overrideCount', { n: overrides }) }}</span>
            </div>
          </a-card>
        </a-col>
        <a-col :xs="24" :lg="12">
          <a-card v-if="profile" size="small" :body-style="{ paddingTop: '12px' }">
            <template #title>{{ t('edge.cc') }}<HelpTip :text="t('edge.rateHint')" /></template>
            <template #extra>
              <a-tag :color="ccOn ? 'green' : 'default'">{{ ccOn ? t('waf.pipeline.on') : t('waf.pipeline.off') }}</a-tag>
            </template>
            <a-form layout="vertical" class="form-grid">
              <a-form-item :label="t('edge.rate')"><a-input-number v-model:value="profile.rate" :min="0" :max="100000" /></a-form-item>
              <a-form-item :label="t('edge.burst')"><a-input-number v-model:value="profile.burst" :min="0" :max="100000" /></a-form-item>
              <a-form-item :label="t('edge.onLimit')"><a-select v-model:value="profile.onLimit" :options="options(['log','limit','challenge','captcha','ban'])" /></a-form-item>
            </a-form>
          </a-card>
        </a-col>
      </a-row>

      <a-collapse v-model:activeKey="advancedOpen" class="detail-collapse">
        <a-collapse-panel key="exceptions">
          <template #header>{{ t('edge.exact') }} ({{ draft.exceptions.length }})</template>
          <template #extra><span @click.stop><HelpTip :text="t('edge.exactHint')" /></span></template>
          <div class="panel-tools">
            <span class="dim">{{ t('edge.exceptions') }}</span>
            <a-button size="small" @click="startAdd">{{ t('common.add') }}</a-button>
          </div>
          <div v-if="!draft.exceptions.length && !adding" class="dim">{{ t('edge.exactEmpty') }}</div>
          <div v-for="(x,i) in entries" :key="i" class="tools">
            <a-select v-model:value="x.site" :options="domainNames" show-search />
            <a-input v-model:value="x.method" placeholder="POST" />
            <a-input v-model:value="x.path" :placeholder="t('edge.path')" />
            <a-select v-model:value="x.rule" :options="detectorOptions" :placeholder="t('edge.ruleId')" />
            <a-select :value="x.location || ''" :options="locationOptions" @change="(v: string) => x.location = v" />
            <a-input v-model:value="x.arg" :placeholder="t('edge.arg')" />
            <a-select :value="expiryLabel(x)" :options="expiryOptions" :aria-label="t('edge.expiry')" @change="(v: number) => setExpiry(x, v)" />
            <template v-if="adding && i === draft.exceptions.length">
              <a-button type="primary" :disabled="!x.site || !x.arg || !x.path || !x.method" @click="addException(x); adding = undefined">{{ t('common.save') }}</a-button>
              <a-button @click="adding = undefined">{{ t('common.cancel') }}</a-button>
            </template>
            <a-button v-else danger type="text" @click="draft.exceptions.splice(i, 1)">{{ t('common.remove') }}</a-button>
          </div>
        </a-collapse-panel>
      </a-collapse>

      <PolicyEditor v-if="managing" @close="managing = false" />
    </section>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getQuiet } from '../api'
import { usePolling } from '../composables/usePolling'
import { useEdgeWaf } from '../composables/useEdgeWaf'
import type { EdgeHealth } from './edgeWaf'
import { edgeURL, detectors, locations, type Exception } from './edgeWaf'
import PolicyEditor from './waf/PolicyEditor.vue'
import { fmtDateTime } from '../utils/format'
import HelpTip from '../shared/ui/HelpTip.vue'

const { t } = useI18n()
const props = defineProps<{ active: boolean }>()
const {
  busy, saving, saveFailed, view, health, healthUnknown, draft, advancedOpen,
  dirty, stale, healthLevel, healthShort, healthMessage, options, profile, domainNames,
  addException, load, ensureLoaded, reload, markChanged,
} = useEdgeWaf()

const managing = ref(false), adding = ref<Exception>()
const entries = computed(() => adding.value ? [...(draft.value?.exceptions || []), adding.value] : draft.value?.exceptions || [])
const overrides = computed(() => Object.keys(draft.value?.sites || {}).length + (draft.value?.routes.length || 0))
const detectorOptions = computed(() => Object.entries(detectors).map(([id, reason]) => ({ value: Number(id), label: `${id} · ${t('edge.reason.' + reason)}` })))
const locationOptions = computed(() => [{ value: '', label: t('edge.loc.basic') }, ...locations.map(value => ({ value, label: t('edge.loc.' + value) }))])
const expiryOptions = computed(() => [0, 10, 60, 1440, 10080].map(value => ({ value, label: t('edge.duration.' + value) })))
function startAdd() {
  adding.value = { site: domainNames.value[0]?.value || '', method: 'POST', path: '/', arg: '', rule: 910200, location: 'form' }
}
function expiryLabel(x: Exception) {
  if (!x.expires) return t('edge.duration.0')
  return x.expires * 1000 <= Date.now() ? t('edge.expired') : fmtDateTime(x.expires * 1000)
}
function setExpiry(x: Exception, minutes: number) {
  if (minutes) x.expires = Math.floor(Date.now() / 1000) + minutes * 60
  else delete x.expires
}

// 顶部生效链路摘要（视觉与「事后防护（封禁IP）」的链路条一致）
const modeState = computed(() => profile.value?.mode === 'block' ? 'on' : profile.value?.mode === 'observe' ? 'warn' : 'off')
const modeText = computed(() => t(`edge.${profile.value?.mode || 'off'}`))
const modeTagText = computed(() => profile.value?.mode === 'block' || profile.value?.mode === 'observe' ? modeText.value : t('waf.mode.closed'))
const modeTagColor = computed(() => profile.value?.mode === 'block' ? 'red' : profile.value?.mode === 'observe' ? 'orange' : 'default')
const ccOn = computed(() => ((profile.value?.rate || profile.value?.scopeRate || profile.value?.maxPerIP || profile.value?.maxConcurrent) || 0) > 0)
const ccState = computed(() => ccOn.value ? 'on' : 'off')
const ccTag = computed(() => ccOn.value ? t('waf.pipeline.on') : t('waf.pipeline.off'))
const enforceState = computed(() => healthLevel.value === 'success' ? 'on' : healthLevel.value === 'error' ? 'warn' : 'off')

usePolling(async () => {
  const current = view.value
  if (busy.value) return
  try {
    const h = await getQuiet<EdgeHealth>(edgeURL + '/health')
    if (view.value !== current || busy.value) return
    healthUnknown.value = false
    health.value = h
  } catch { if (view.value === current && !busy.value) healthUnknown.value = true }
}, 15000, { immediate: false, enabled: () => props.active && !!view.value })

// 配置即改即存：字段变更后自动保存并生效，无需手动验证/发布。
watch(draft, () => { markChanged() }, { deep: true })
watch(() => props.active, on => {
  if (on) void ensureLoaded()
}, { immediate: true })
</script>

<style scoped>
.edge { display: grid; min-width: 0; grid-template-columns: minmax(0, 1fr); gap: 12px; }
.pipeline {
  display: flex; align-items: center; flex-wrap: wrap; gap: 8px;
  padding: 10px 12px; font-size: 12px;
  background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards);
}
.pipe-title { color: var(--color-slate); font-weight: 500; }
.pipe-node { display: inline-flex; align-items: center; gap: 6px; padding: 2px 9px; border-radius: 999px; background: rgba(128, 128, 128, 0.09); color: var(--color-ink); }
.pipe-dot { width: 6px; height: 6px; border-radius: 50%; background: #94a3b8; display: inline-block; }
.pipe-node.on .pipe-dot { background: #10b981; }
.pipe-node.warn .pipe-dot { background: #f59e0b; }
.pipe-node.off { color: var(--color-slate); }
.pipe-arrow { color: var(--color-slate); }
.pipe-tag { margin: 0; }
.push { margin-inline-start: auto; }
.form-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(180px, 100%), 1fr)); gap: 0 14px; }
.form-grid .ant-input-number, .form-grid .ant-select { width: 100%; }
.tools { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin: 8px 0; }
.panel-tools { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 8px; }
.detail-collapse { background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
.tools > label { font-size: 13px; color: var(--color-slate); }
.tools > .ant-input, .tools > .ant-select { width: 165px; max-width: 100%; }
.tools .push { margin-inline-start: auto; }
.dim { font-size: 12px; color: var(--color-slate); overflow-wrap: anywhere; }
.detect-note { margin-top: 8px; line-height: 1.6; }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12px; }
@media (max-width: 767px) {
  .tools > .ant-input, .tools > .ant-select { width: 100%; }
  .tools > .ant-btn { flex: 1 1 auto; }
}
</style>
