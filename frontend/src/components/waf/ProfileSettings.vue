<template>
  <div class="row">
    <template v-if="!lockProfile">
      <a-select v-model:value="name" :options="profiles" :aria-label="t('edge.profiles')" />
      <a-button v-if="name !== config.default" @click="emit('useDefault', name)">{{ t('edge.useDefault') }}</a-button>
      <a-button @click="copying = !copying">{{ t('edge.copy') }}</a-button>
      <a-button danger type="text" :disabled="used" @click="remove">{{ t('common.remove') }}</a-button>
    </template>
    <strong v-else>{{ profileLabel || name }}</strong>
  </div>
  <div v-if="copying" class="row">
    <a-input v-model:value="newName" :placeholder="t('edge.nameHint')" :maxlength="48" />
    <a-button :disabled="!validName" @click="copy">{{ t('common.add') }}</a-button>
  </div>
  <p class="note">{{ t(lockProfile ? 'edge.sitePolicyHint' : name === config.default ? 'edge.globalHint' : 'edge.profileHint') }}</p>
  <a-form v-if="p" layout="vertical">
    <div class="grid">
      <a-form-item :label="t('edge.mode')"><a-select v-model:value="p.mode" :options="modes" /></a-form-item>
      <a-form-item :label="t('edge.inspection')"><a-select v-model:value="p.inspection" :options="modes" /></a-form-item>
    </div>
    <p class="note">{{ t('edge.inspectionHint') }}</p>
    <a-collapse accordion>
      <a-collapse-panel key="rules" :header="t('edge.detectors')">
        <p class="note">{{ t('edge.detectorHint') }}</p>
        <div v-for="(reason, id) in detectors" :key="id" class="row">
          <span>{{ id }} · {{ t('edge.reason.' + reason) }}<small v-if="Number(id) >= 910250"> · {{ t('edge.extended') }}</small></span>
          <a-select :value="p.ruleModes?.[id] || 'inherit'" :options="ruleOptions" @change="(v: string) => changeRule(Number(id), v)" />
        </div>
      </a-collapse-panel>
      <a-collapse-panel key="files" :header="t('edge.uploadSettings')">
        <p class="note">{{ t('edge.bodyLimitHint') }}</p>
        <div class="grid">
          <a-form-item :label="t('edge.bodyLimitMode')"><a-select v-model:value="bodyLimitMode" :options="dispositionModes" /></a-form-item>
          <a-form-item :label="t('edge.bodyLimit')"><a-input-number v-model:value="p.bodyKB" :min="1" :max="16384" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.files')"><a-input-number v-model:value="p.files" :min="-1" :max="256" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.fileKB')"><a-input-number v-model:value="p.fileKB" :min="0" :max="16384" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.extensions')"><a-select v-model:value="p.extensions" mode="tags" :token-separators="[',', ' ']" :open="false" placeholder="jpg, png" /></a-form-item>
        </div>
        <a-form-item :label="t('edge.mimeTypes')"><a-select v-model:value="p.mimeTypes" mode="tags" :token-separators="[',', ' ']" :open="false" placeholder="image/jpeg, image/png" /></a-form-item>
        <p class="note">{{ t('edge.mimeHint') }}</p>
      </a-collapse-panel>
      <a-collapse-panel key="parse" :header="t('edge.parseSettings')">
        <p class="note">{{ t('edge.parseHint') }}</p>
        <div class="grid">
          <a-form-item :label="t('edge.parseMode')"><a-select v-model:value="p.parseMode" :options="modes" /></a-form-item>
          <a-form-item :label="t('edge.riskThreshold')"><a-input-number v-model:value="p.riskThreshold" :min="0" :max="64" :precision="0" placeholder="0" @change="riskChanged" /></a-form-item>
          <a-form-item :label="t('edge.riskAction')"><a-select v-model:value="p.riskAction" :options="mitigations" /></a-form-item>
        </div>
        <p class="note">{{ t('edge.riskHint') }}</p>
      </a-collapse-panel>
      <a-collapse-panel key="bot" :header="t('edge.botSettings')">
        <p class="note">{{ t('edge.botHint') }}</p>
        <div class="grid">
          <a-form-item :label="t('edge.botAction')"><a-select v-model:value="botChoice" :options="botActions" /></a-form-item>
          <a-form-item :label="t('edge.sessionCookie')"><a-input v-model:value="p.sessionCookie" :maxlength="64" placeholder="sid" /></a-form-item>
          <a-form-item :label="t('edge.trustedCrawlers')"><a-select v-model:value="p.trustedCrawlers" :options="groupOptions" allow-clear :placeholder="t('edge.selectGroup')" /></a-form-item>
          <a-form-item :label="t('edge.reputation')"><a-select v-model:value="p.reputation" :options="groupOptions" allow-clear :placeholder="t('edge.selectGroup')" /></a-form-item>
          <a-form-item :label="t('edge.botMinSignals')"><a-input-number v-model:value="p.botMinSignals" :min="0" :max="6" :precision="0" placeholder="2" @change="botChanged" /></a-form-item>
          <a-form-item :label="t('edge.botWindow')"><a-input-number v-model:value="p.botWindow" :min="0" :max="300" :precision="0" placeholder="10" /></a-form-item>
          <a-form-item :label="t('edge.botVelocity')"><a-input-number v-model:value="p.botVelocity" :min="0" :max="100000" :precision="0" placeholder="40" /></a-form-item>
          <a-form-item :label="t('edge.botProbes')"><a-input-number v-model:value="p.botProbes" :min="0" :max="256" :precision="0" placeholder="4" /></a-form-item>
          <a-form-item :label="t('edge.botSessions')"><a-input-number v-model:value="p.botSessions" :min="0" :max="256" :precision="0" placeholder="5" /></a-form-item>
        </div>
        <p class="note">{{ t('edge.botThresholdHint') }}</p>
      </a-collapse-panel>
      <a-collapse-panel key="identity" :header="t('edge.identitySettings')">
        <p class="note">{{ t('edge.identityHint') }}</p>
        <div class="grid">
          <a-form-item :label="t('edge.userRate')"><a-input-number v-model:value="p.userRate" :min="0" :max="100000" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.userHeader')"><a-input v-model:value="p.userHeader" :maxlength="64" placeholder="X-Auth-User" /></a-form-item>
          <a-form-item :label="t('edge.identityPeers')"><a-select v-model:value="p.identityPeers" :options="groupOptions" allow-clear :placeholder="t('edge.selectGroup')" /></a-form-item>
        </div>
      </a-collapse-panel>
      <a-collapse-panel key="response" :header="t('edge.reason.response')">
        <p class="note">{{ t('edge.responseHint') }}</p>
        <div class="grid">
          <a-form-item :label="t('edge.responseHeaders')"><a-switch v-model:checked="p.responseHeaders" /></a-form-item>
          <a-form-item :label="t('edge.responseKB')"><a-input-number v-model:value="p.responseKB" :min="0" :max="64" :precision="0" placeholder="0" /></a-form-item>
        </div>
        <a-form-item :label="t('edge.responseMIME')">
          <a-select v-model:value="p.responseMIME" mode="tags" :token-separators="[',', ' ']" :open="false" :disabled="!p.responseKB" placeholder="text/html, application/json" />
        </a-form-item>
      </a-collapse-panel>
      <a-collapse-panel key="cc" :header="t('edge.traffic')">
        <div class="grid">
          <a-form-item :label="t('edge.rate')"><a-input-number v-model:value="p.rate" :min="0" :max="100000" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.scopeRate')"><a-input-number v-model:value="p.scopeRate" :min="0" :max="100000" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.burst')"><a-input-number v-model:value="p.burst" :min="0" :max="100000" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.onLimit')"><a-select v-model:value="p.onLimit" :options="options(['limit','log','challenge','captcha','ban'])" /></a-form-item>
          <a-form-item :label="t('edge.adaptive')"><a-switch v-model:checked="p.adaptive" /></a-form-item>
          <a-form-item :label="t('edge.banSeconds')"><a-input-number v-model:value="p.banSeconds" :min="1" :max="86400" :precision="0" /></a-form-item>
          <a-form-item :label="t('edge.maxPerIP')"><a-input-number v-model:value="p.maxPerIP" :min="0" :max="65535" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.maxConcurrent')"><a-input-number v-model:value="p.maxConcurrent" :min="0" :max="65535" :precision="0" placeholder="0" /></a-form-item>
        </div>
        <p class="note">{{ t('edge.concurrencyHint') }}</p>
      </a-collapse-panel>
      <a-collapse-panel key="budget" :header="t('edge.reliability')">
        <div class="grid">
          <a-form-item :label="t('edge.budgetMS')"><a-input-number v-model:value="p.budgetMS" :min="0" :max="1000" :precision="0" placeholder="0" /></a-form-item>
          <a-form-item :label="t('edge.timeoutMode')"><a-select v-model:value="timeoutMode" :options="dispositionModes" /></a-form-item>
        </div>
        <p class="note">{{ t('edge.failureHint') }}</p>
      </a-collapse-panel>
    </a-collapse>
  </a-form>
</template>
<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { detectors, type DispositionMode, type Policy, type Profile } from '../edgeWaf'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
const { config, lockProfile = false, profileLabel = '' } = defineProps<{ config: Policy; lockProfile?: boolean; profileLabel?: string }>()
const emit = defineEmits<{ useDefault: [name: string] }>()
const { t } = useI18n()
const { options } = useEdgeWaf()
const name = defineModel<string>('name', { required: true })
const newName = ref(''), copying = ref(false)
const profiles = computed(() => Object.keys(config.profiles).map(value => ({ value, label: value === config.default ? `${value} · ${t('edge.defaultPolicy')}` : value })))
const p = computed(() => config.profiles[name.value]!)
const modes = computed(() => options(['off', 'observe', 'block']))
const ruleOptions = computed(() => options(['inherit', 'block', 'observe', 'off']))
const dispositionModes = computed(() => options(['off', 'observe', 'block']))
const bodyLimitMode = computed({ get: () => p.value.bodyLimitMode || 'off', set: (v: DispositionMode) => { p.value.bodyLimitMode = v } })
const timeoutMode = computed({
  get: () => p.value.timeoutMode || 'off',
  set: (v: DispositionMode) => { p.value.timeoutMode = v; p.value.failOpen = v !== 'block' },
})
const mitigations = computed(() => options(['log', 'deny', 'challenge', 'captcha']))
const botActions = computed(() => [{ value: 'off', label: t('edge.botOff') }, ...mitigations.value])
const botChoice = computed({
  get: () => p.value.botAction || 'off',
  set: (v: string) => { p.value.botAction = v === 'off' ? '' : v as Profile['botAction'] },
})
const groupOptions = computed(() => Object.keys(config.groups).map(value => ({ value, label: value })))
function riskChanged(v?: number) { if (v && !p.value.riskAction) p.value.riskAction = 'log' }
function botChanged(v?: number) { if (v && !p.value.botAction) p.value.botAction = 'log' }
const used = computed(() => name.value === config.default || Object.values(config.sites).includes(name.value) || config.routes.some(r => r.profile === name.value))
const validName = computed(() => /^[a-zA-Z0-9_-]{1,48}$/.test(newName.value) && !(newName.value in config.profiles) && profiles.value.length < 256)
function copy() {
  if (!validName.value) return
  config.profiles[newName.value] = JSON.parse(JSON.stringify(p.value))
  name.value = newName.value
  copying.value = false
  newName.value = ''
}
function remove() {
  if (used.value) return
  delete config.profiles[name.value]
  name.value = config.default
}
function changeRule(id: number, value: string) {
  const rules = p.value.ruleModes ??= {}
  if (value === 'off' || value === 'observe' || value === 'block') rules[id] = value
  else delete rules[id]
}
</script>
