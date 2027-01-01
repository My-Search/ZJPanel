<template>
  <a-form layout="vertical" :disabled="disabled" class="scope-adv-form">
    <a-collapse v-model:activeKey="openKeys" class="scope-adv-collapse">
      <slot name="panels" />
      <a-collapse-panel key="files" :header="t('edge.uploadSettings')">
        <p class="note">{{ t('edge.bodyAboveHint') }}</p>
        <div class="adv-grid">
          <a-form-item :label="t('edge.files')"><a-input-number v-model:value="profile.files" :min="-1" :max="256" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.fileKB')"><a-input-number v-model:value="profile.fileKB" :min="0" :max="16384" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.extensions')"><a-select v-model:value="profile.extensions" mode="tags" :token-separators="[',', ' ']" :open="false" placeholder="jpg, png" /></a-form-item>
        </div>
        <a-form-item :label="t('edge.mimeTypes')"><a-select v-model:value="profile.mimeTypes" mode="tags" :token-separators="[',', ' ']" :open="false" placeholder="image/jpeg, image/png" /></a-form-item>
        <p class="note">{{ t('edge.mimeHint') }}</p>
      </a-collapse-panel>

      <a-collapse-panel key="parse" :header="t('edge.parseSettings')">
        <p class="note">{{ t('edge.parseHint') }}</p>
        <div class="adv-grid two">
          <a-form-item :label="t('edge.riskThreshold')"><a-input-number v-model:value="profile.riskThreshold" :min="0" :max="64" :precision="0" placeholder="0" @change="riskChanged" /></a-form-item>
          <a-form-item :label="t('edge.riskAction')"><a-select v-model:value="profile.riskAction" :options="mitigations" /></a-form-item>
        </div>
        <p class="note">{{ t('edge.riskHint') }}</p>
      </a-collapse-panel>

      <a-collapse-panel key="bot" :header="t('edge.botSettings')">
        <p class="note">{{ t('edge.botHint') }}</p>
        <div class="adv-grid">
          <a-form-item :label="t('edge.botAction')"><a-select v-model:value="botChoice" :options="botActions" /></a-form-item>
          <a-form-item :label="t('edge.sessionCookie')"><a-input v-model:value="profile.sessionCookie" :maxlength="64" placeholder="sid" /></a-form-item>
          <a-form-item :label="t('edge.trustedCrawlers')"><a-select v-model:value="profile.trustedCrawlers" :options="groupOptions" allow-clear :placeholder="t('edge.selectGroup')" /></a-form-item>
          <a-form-item :label="t('edge.reputation')"><a-select v-model:value="profile.reputation" :options="groupOptions" allow-clear :placeholder="t('edge.selectGroup')" /></a-form-item>
          <a-form-item :label="t('edge.botMinSignals')"><a-input-number v-model:value="profile.botMinSignals" :min="0" :max="6" :precision="0" placeholder="2" @change="botChanged" /></a-form-item>
          <a-form-item :label="t('edge.botWindow')"><a-input-number v-model:value="profile.botWindow" :min="0" :max="300" :precision="0" placeholder="10" /></a-form-item>
          <a-form-item :label="t('edge.botVelocity')"><a-input-number v-model:value="profile.botVelocity" :min="0" :max="100000" :precision="0" placeholder="40" /></a-form-item>
          <a-form-item :label="t('edge.botProbes')"><a-input-number v-model:value="profile.botProbes" :min="0" :max="256" :precision="0" placeholder="4" /></a-form-item>
          <a-form-item :label="t('edge.botSessions')"><a-input-number v-model:value="profile.botSessions" :min="0" :max="256" :precision="0" placeholder="5" /></a-form-item>
        </div>
        <p class="note">{{ t('edge.botThresholdHint') }}</p>
      </a-collapse-panel>

      <a-collapse-panel key="identity" :header="t('edge.identitySettings')">
        <p class="note">{{ t('edge.identityHint') }}</p>
        <div class="adv-grid">
          <a-form-item :label="t('edge.userRate')"><a-input-number v-model:value="profile.userRate" :min="0" :max="100000" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.userHeader')"><a-input v-model:value="profile.userHeader" :maxlength="64" placeholder="X-Auth-User" /></a-form-item>
          <a-form-item :label="t('edge.identityPeers')"><a-select v-model:value="profile.identityPeers" :options="groupOptions" allow-clear :placeholder="t('edge.selectGroup')" /></a-form-item>
        </div>
      </a-collapse-panel>

      <a-collapse-panel key="response" :header="t('edge.reason.response')">
        <p class="note">{{ t('edge.responseHint') }}</p>
        <div class="adv-grid two">
          <a-form-item :label="t('edge.responseHeaders')"><a-switch v-model:checked="profile.responseHeaders" /></a-form-item>
          <a-form-item :label="t('edge.responseKB')"><a-input-number v-model:value="profile.responseKB" :min="0" :max="64" :precision="0" placeholder="0" /></a-form-item>
        </div>
        <a-form-item :label="t('edge.responseMIME')">
          <a-select v-model:value="profile.responseMIME" mode="tags" :token-separators="[',', ' ']" :open="false" :disabled="disabled || !profile.responseKB" placeholder="text/html, application/json" />
        </a-form-item>
      </a-collapse-panel>

      <a-collapse-panel key="traffic" :header="t('edge.trafficAdvanced')">
        <p class="note">{{ t('edge.concurrencyHint') }}</p>
        <div class="adv-grid">
          <a-form-item :label="t('edge.scopeRate')"><a-input-number v-model:value="profile.scopeRate" :min="0" :max="100000" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.maxPerIP')"><a-input-number v-model:value="profile.maxPerIP" :min="0" :max="65535" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.maxConcurrent')"><a-input-number v-model:value="profile.maxConcurrent" :min="0" :max="65535" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.banSeconds')"><a-input-number v-model:value="profile.banSeconds" :min="1" :max="86400" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.adaptive')"><a-switch v-model:checked="profile.adaptive" /></a-form-item>
          <a-form-item :label="t('edge.budgetMS')"><a-input-number v-model:value="profile.budgetMS" :min="0" :max="1000" :precision="0" placeholder="0" /></a-form-item>
        </div>
        <p class="note">{{ t('edge.failureHint') }}</p>
      </a-collapse-panel>
    </a-collapse>
  </a-form>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import type { Policy, Profile } from '../edgeWaf'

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
function riskChanged(v?: number) { if (v && !props.profile.riskAction) props.profile.riskAction = 'log' }
function botChanged(v?: number) { if (v && !props.profile.botAction) props.profile.botAction = 'log' }
</script>

<style scoped>
.scope-adv-collapse { margin-top: 8px; }
.adv-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 0 14px; }
.adv-grid.two { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.scope-adv-form :deep(.ant-input-number), .scope-adv-form :deep(.ant-select) { width: 100%; }
.scope-adv-form :deep(.ant-form-item) { margin-bottom: 12px; }
.note { margin: 0 0 10px; font-size: 12px; line-height: 1.6; color: var(--color-slate); }
@media (max-width: 991px) { .adv-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
@media (max-width: 575px) { .adv-grid, .adv-grid.two { grid-template-columns: minmax(0, 1fr); } }
</style>
