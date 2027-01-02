<template>
  <a-form layout="vertical" :disabled="disabled" class="scope-adv-form">
    <a-collapse v-model:activeKey="openKeys" ghost class="scope-adv-collapse">
      <slot name="panels" />

      <a-collapse-panel key="files">
        <template #header>
          <span class="panel-head">
            <span class="panel-title">{{ t('edge.uploadSettings') }}</span>
            <a-tag :color="fileSummary ? 'blue' : 'default'">{{ fileSummary || t('edge.panelDefault') }}</a-tag>
          </span>
        </template>
        <template #extra><span @click.stop><HelpTip :text="t('edge.bodyAboveHint')" :width="360" /></span></template>
        <div class="adv-grid">
          <a-form-item :label="t('edge.files')"><a-input-number v-model:value="profile.files" :min="-1" :max="256" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.fileKB')"><a-input-number v-model:value="profile.fileKB" :min="0" :max="16384" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.extensions')">
            <a-select v-model:value="profile.extensions" mode="tags" :token-separators="[',', ' ']" :open="false" placeholder="jpg, png" />
          </a-form-item>
        </div>
        <a-form-item>
          <template #label>{{ t('edge.mimeTypes') }}<HelpTip :text="t('edge.mimeHint')" :width="360" /></template>
          <a-select v-model:value="profile.mimeTypes" mode="tags" :token-separators="[',', ' ']" :open="false" placeholder="image/jpeg, image/png" />
        </a-form-item>
      </a-collapse-panel>

      <a-collapse-panel key="parse">
        <template #header>
          <span class="panel-head">
            <span class="panel-title">{{ t('edge.parseSettings') }}</span>
            <a-tag :color="parseSummary ? 'blue' : 'default'">{{ parseSummary || t('edge.panelDefault') }}</a-tag>
          </span>
        </template>
        <template #extra><span @click.stop><HelpTip :text="t('edge.riskHint')" :width="360" /></span></template>
        <div class="adv-grid two">
          <a-form-item :label="t('edge.riskThreshold')"><a-input-number v-model:value="profile.riskThreshold" :min="0" :max="64" :precision="0" placeholder="0" @change="riskChanged" /></a-form-item>
          <a-form-item :label="t('edge.riskAction')"><a-select v-model:value="profile.riskAction" :options="mitigations" /></a-form-item>
        </div>
      </a-collapse-panel>

      <a-collapse-panel key="bot">
        <template #header>
          <span class="panel-head">
            <span class="panel-title">{{ t('edge.botSettings') }}</span>
            <a-tag :color="botSummary ? 'blue' : 'default'">{{ botSummary || t('edge.panelDefault') }}</a-tag>
          </span>
        </template>
        <template #extra><span @click.stop><HelpTip :text="t('edge.botHint')" :width="360" /></span></template>
        <div class="adv-grid">
          <a-form-item :label="t('edge.botAction')"><a-select v-model:value="botChoice" :options="botActions" /></a-form-item>
          <a-form-item :label="t('edge.sessionCookie')"><a-input v-model:value="profile.sessionCookie" :maxlength="64" placeholder="sid" /></a-form-item>
          <a-form-item :label="t('edge.trustedCrawlers')"><a-select v-model:value="profile.trustedCrawlers" :options="groupOptions" allow-clear :placeholder="t('edge.selectGroup')" /></a-form-item>
          <a-form-item :label="t('edge.reputation')"><a-select v-model:value="profile.reputation" :options="groupOptions" allow-clear :placeholder="t('edge.selectGroup')" /></a-form-item>
          <a-form-item>
            <template #label>{{ t('edge.botMinSignals') }}<HelpTip :text="t('edge.botThresholdHint')" :width="360" /></template>
            <a-input-number v-model:value="profile.botMinSignals" :min="0" :max="6" :precision="0" placeholder="2" @change="botChanged" />
          </a-form-item>
          <a-form-item :label="t('edge.botWindow')"><a-input-number v-model:value="profile.botWindow" :min="0" :max="300" :precision="0" placeholder="10" /></a-form-item>
          <a-form-item :label="t('edge.botVelocity')"><a-input-number v-model:value="profile.botVelocity" :min="0" :max="100000" :precision="0" placeholder="40" /></a-form-item>
          <a-form-item :label="t('edge.botProbes')"><a-input-number v-model:value="profile.botProbes" :min="0" :max="256" :precision="0" placeholder="4" /></a-form-item>
          <a-form-item :label="t('edge.botSessions')"><a-input-number v-model:value="profile.botSessions" :min="0" :max="256" :precision="0" placeholder="5" /></a-form-item>
        </div>
      </a-collapse-panel>

      <a-collapse-panel key="identity">
        <template #header>
          <span class="panel-head">
            <span class="panel-title">{{ t('edge.identitySettings') }}</span>
            <a-tag :color="identitySummary ? 'blue' : 'default'">{{ identitySummary || t('edge.panelDefault') }}</a-tag>
          </span>
        </template>
        <template #extra><span @click.stop><HelpTip :text="t('edge.identityHint')" :width="360" /></span></template>
        <div class="adv-grid">
          <a-form-item :label="t('edge.userRate')"><a-input-number v-model:value="profile.userRate" :min="0" :max="100000" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.userHeader')"><a-input v-model:value="profile.userHeader" :maxlength="64" placeholder="X-Auth-User" /></a-form-item>
          <a-form-item :label="t('edge.identityPeers')"><a-select v-model:value="profile.identityPeers" :options="groupOptions" allow-clear :placeholder="t('edge.selectGroup')" /></a-form-item>
        </div>
      </a-collapse-panel>

      <a-collapse-panel key="response">
        <template #header>
          <span class="panel-head">
            <span class="panel-title">{{ t('edge.reason.response') }}</span>
            <a-tag :color="responseSummary ? 'blue' : 'default'">{{ responseSummary || t('edge.panelDefault') }}</a-tag>
          </span>
        </template>
        <template #extra><span @click.stop><HelpTip :text="t('edge.responseHint')" :width="360" /></span></template>
        <div class="adv-grid two">
          <a-form-item :label="t('edge.responseHeaders')"><a-switch v-model:checked="profile.responseHeaders" /></a-form-item>
          <a-form-item :label="t('edge.responseKB')"><a-input-number v-model:value="profile.responseKB" :min="0" :max="64" :precision="0" placeholder="0" /></a-form-item>
        </div>
        <a-form-item :label="t('edge.responseMIME')">
          <a-select v-model:value="profile.responseMIME" mode="tags" :token-separators="[',', ' ']" :open="false" :disabled="disabled || !profile.responseKB" placeholder="text/html, application/json" />
        </a-form-item>
      </a-collapse-panel>

      <a-collapse-panel key="traffic">
        <template #header>
          <span class="panel-head">
            <span class="panel-title">{{ t('edge.trafficAdvanced') }}</span>
            <a-tag :color="trafficSummary ? 'blue' : 'default'">{{ trafficSummary || t('edge.panelDefault') }}</a-tag>
          </span>
        </template>
        <template #extra><span @click.stop><HelpTip :text="t('edge.concurrencyHint')" :width="360" /></span></template>
        <div class="adv-grid">
          <a-form-item :label="t('edge.scopeRate')"><a-input-number v-model:value="profile.scopeRate" :min="0" :max="100000" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.maxPerIP')"><a-input-number v-model:value="profile.maxPerIP" :min="0" :max="65535" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.maxConcurrent')"><a-input-number v-model:value="profile.maxConcurrent" :min="0" :max="65535" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.banSeconds')"><a-input-number v-model:value="profile.banSeconds" :min="1" :max="86400" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.adaptive')"><a-switch v-model:checked="profile.adaptive" /></a-form-item>
          <a-form-item>
            <template #label>{{ t('edge.budgetMS') }}<HelpTip :text="t('edge.failureHint')" :width="360" /></template>
            <a-input-number v-model:value="profile.budgetMS" :min="0" :max="1000" :precision="0" placeholder="0" />
          </a-form-item>
        </div>
      </a-collapse-panel>
    </a-collapse>
  </a-form>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import type { Policy, Profile } from '../edgeWaf'
import HelpTip from '../../shared/ui/HelpTip.vue'

const props = withDefaults(defineProps<{ profile: Profile; config: Policy; disabled?: boolean }>(), { disabled: false })
const { t } = useI18n()
const { options } = useEdgeWaf()
const openKeys = ref<string[]>([])
const mitigations = computed(() => options(['log', 'deny', 'challenge', 'captcha']))
const botActions = computed(() => [{ value: 'off', label: t('edge.botOff') }, ...mitigations.value])
const botChoice = computed({
  get: () => props.profile.botAction || 'off',
  set: (v: string) => { props.profile.botAction = v === 'off' ? '' : v as Profile['botAction'] },
})
const groupOptions = computed(() => Object.keys(props.config.groups).map(value => ({ value, label: value })))

// 折叠标题只展示“是否已配置”的短摘要，具体配置项在展开后编辑。
const fileSummary = computed(() => {
  const p = props.profile
  const active = [p.files !== -1, p.fileKB > 0, (p.extensions?.length || 0) > 0, (p.mimeTypes?.length || 0) > 0].filter(Boolean).length
  return active ? t('edge.panelActiveCount', { n: active }) : ''
})
const parseSummary = computed(() => props.profile.riskThreshold ? t('edge.riskThresholdSummary', { n: props.profile.riskThreshold }) : '')
const botSummary = computed(() => {
  const action = props.profile.botAction
  return action ? t('edge.botActionSummary', { action: t('edge.actions.' + action) }) : ''
})
const identitySummary = computed(() => props.profile.userRate ? t('edge.userRateSummary', { n: props.profile.userRate }) : '')
const responseSummary = computed(() => {
  const p = props.profile
  if (p.responseKB) return t('edge.responseSampleSummary', { n: p.responseKB })
  return p.responseHeaders ? t('edge.panelEnabled') : ''
})
const trafficSummary = computed(() => {
  const p = props.profile
  const active = [p.scopeRate, p.maxPerIP, p.maxConcurrent, p.adaptive, p.budgetMS].filter(Boolean).length
  return active ? t('edge.panelActiveCount', { n: active }) : ''
})
function riskChanged(v?: number) { if (v && !props.profile.riskAction) props.profile.riskAction = 'log' }
function botChanged(v?: number) { if (v && !props.profile.botAction) props.profile.botAction = 'log' }
</script>

<style scoped>
.scope-adv-collapse { margin-top: 4px; background: transparent !important; border: 0 !important; }
.scope-adv-collapse :deep(.ant-collapse-item) { border-bottom: 1px solid var(--border-card); background: transparent; }
.scope-adv-collapse :deep(.ant-collapse-item:last-child) { border-bottom: 0; }
.scope-adv-collapse :deep(.ant-collapse-header) { padding: 9px 4px !important; align-items: center !important; font-size: 13px !important; color: var(--color-slate) !important; }
.scope-adv-collapse :deep(.ant-collapse-item-active > .ant-collapse-header) { color: var(--color-ink) !important; }
.scope-adv-collapse :deep(.ant-collapse-content-box) { padding: 6px 0 4px !important; }
.panel-head { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; min-width: 0; }
.panel-title { font-weight: 500; }
.panel-head :deep(.ant-tag) { margin-inline-end: 0; font-weight: 400; font-size: 11px; }
.adv-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 0 14px; }
.adv-grid.two { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.scope-adv-form :deep(.ant-input-number), .scope-adv-form :deep(.ant-select) { width: 100%; }
.scope-adv-form :deep(.ant-form-item) { margin-bottom: 12px; }
.scope-adv-form :deep(.ant-form-item-label) { white-space: normal; }
@media (max-width: 991px) { .adv-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
@media (max-width: 575px) { .adv-grid, .adv-grid.two { grid-template-columns: minmax(0, 1fr); } }
</style>
