<template>
  <a-form layout="vertical">
    <div class="grid">
      <a-form-item :label="t('edge.ruleName')" :html-for="`waf-rule-name-${uid}-${index}`">
        <a-input :id="`waf-rule-name-${uid}-${index}`" v-model:value="rule.name" :maxlength="128" />
      </a-form-item>
      <a-form-item :label="t('edge.priority')"><a-input-number v-model:value="rule.priority" :precision="0" /></a-form-item>
      <a-form-item :label="t('edge.site')"><a-select v-model:value="rule.site" :options="[{ value: '', label: t('edge.all') }, ...domainNames]" show-search /></a-form-item>
      <a-form-item :label="t('waf.column.action')"><a-select v-model:value="rule.action" :options="options(['log', 'allow', 'deny', 'limit', 'challenge', 'captcha', 'ban'])" /></a-form-item>
      <a-form-item :label="t('edge.prefix')"><a-input v-model:value="rule.prefix" placeholder="/" /></a-form-item>
      <a-form-item :label="t('edge.method')"><a-input v-model:value="rule.method" @blur="rule.method = rule.method.trim().toUpperCase()" /></a-form-item>
      <a-form-item :label="t('edge.expiry')">
        <a-select :value="expiryChoice" :options="expiryOptions" @change="setExpiry" />
        <div v-if="rule.expires" class="dim">{{ expiryLabel }}</div>
      </a-form-item>
    </div>
    <a-collapse ghost>
      <a-collapse-panel key="source" :header="t('edge.sourceConditions')">
        <div class="grid">
          <a-form-item :label="t('edge.ipGroup')"><a-select v-model:value="rule.ipGroup" :options="[{ value: '', label: t('edge.all') }, ...groups]" /></a-form-item>
          <a-form-item :label="t('edge.countryCode')"><a-input v-model:value="rule.country" :maxlength="2" @blur="rule.country = rule.country.toUpperCase()" /></a-form-item>
          <a-form-item label="ASN"><a-input-number v-model:value="rule.asn" :min="0" :max="4294967295" /></a-form-item>
          <a-form-item :label="t('edge.client')"><a-select v-model:value="rule.client" :options="[{ value: '', label: t('edge.all') }, ...options(['empty', 'crawler', 'automation'])]" /></a-form-item>
          <a-form-item label="User-Agent"><a-input v-model:value="rule.agent" :placeholder="t('edge.pattern')" /></a-form-item>
          <a-form-item :label="t('edge.group')"><a-input v-model:value="rule.group" :maxlength="64" /></a-form-item>
        </div>
        <div class="row">
          <a-checkbox :checked="!!rule.hours?.length" @change="rule.hours = rule.hours?.length ? [] : [0, 24]">{{ t('edge.hours') }}</a-checkbox>
          <template v-if="rule.hours?.length"><a-input-number v-model:value="rule.hours[0]" :min="0" :max="23" :precision="0" /> — <a-input-number v-model:value="rule.hours[1]" :min="0" :max="24" :precision="0" /></template>
        </div>
        <p class="note">{{ t('edge.geoHint') }}</p>
      </a-collapse-panel>
    </a-collapse>
    <div v-for="(cond, n) in rule.conditions" :key="n" class="row">
      <a-select v-model:value="cond.location" :options="places" @change="cond.name = ''" />
      <a-input v-if="cond.location !== 'text'" v-model:value="cond.name" :placeholder="t('edge.arg')" />
      <a-input v-model:value="cond.pattern" :maxlength="512" :placeholder="t('edge.pattern')" />
      <a-button type="text" @click="rule.conditions!.splice(n, 1)">{{ t('common.remove') }}</a-button>
    </div>
    <div class="row">
      <a-button :disabled="(rule.conditions?.length || 0) >= 8" @click="addCondition">{{ t('edge.addCondition') }}</a-button>
      <a-button type="text" danger @click="emit('remove')">{{ t('common.delete') }}</a-button>
    </div>
    <a-alert v-if="unrestricted" type="warning" show-icon :message="t('edge.allWarning')" />
  </a-form>
</template>
<script setup lang="ts">
import { computed, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import { locations, type AccessRule } from '../edgeWaf'
const uid = useId()
const props = defineProps<{ rule: AccessRule; index: number; groups: { value: string; label: string }[] }>()
const emit = defineEmits<{ remove: [] }>()
const { t } = useI18n()
const { domainNames, options } = useEdgeWaf()
const places = computed(() => locations.map(value => ({ value, label: t('edge.loc.' + value) })))
const expiryOptions = computed(() => [0, 10, 60, 1440, 10080].map(value => ({ value, label: t('edge.duration.' + value) })))
const expiryChoice = computed(() => {
  if (!props.rule.expires) return 0
  const remaining = (props.rule.expires * 1000 - Date.now()) / 60000
  return remaining <= 0 ? 10 : [10, 60, 1440, 10080].reduce((a, b) => Math.abs(b - remaining) < Math.abs(a - remaining) ? b : a, 10)
})
const expiryLabel = computed(() => {
  if (!props.rule.expires) return ''
  return props.rule.expires * 1000 <= Date.now() ? t('edge.expired') : new Date(props.rule.expires * 1000).toLocaleString()
})
const unrestricted = computed(() => {
  const r = props.rule
  return !r.disabled && !['log', 'allow'].includes(r.action) && !(r.conditions?.length || r.ipGroup || r.agent || r.asn || r.country || r.client || r.hours?.length || r.method || (r.prefix && r.prefix !== '/'))
})
function setExpiry(minutes: number) {
  if (minutes) props.rule.expires = Math.floor(Date.now() / 1000) + minutes * 60
  else delete props.rule.expires
}
function addCondition() {
  const list = props.rule.conditions ??= []
  list.push({ location: 'header', name: '', pattern: '' })
}
</script>
