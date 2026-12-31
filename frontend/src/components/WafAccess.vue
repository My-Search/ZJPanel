<template>
  <a-card :title="t('edge.groups')" size="small">
    <div v-for="(_,key) in draft.groups" :key="key" class="tools">
      <b>{{ key }}</b>
      <a-select v-model:value="draft.groups[key]" style="flex:1;min-width:180px" mode="tags" :token-separators="[',',' ','\n']" placeholder="IP / CIDR" />
      <a-button danger type="text" :disabled="draft.rules.some(r => r.ipGroup === key)" @click="delete draft.groups[key]">{{ t('common.remove') }}</a-button>
    </div>
    <div class="tools"><a-input v-model:value="name" :placeholder="t('edge.copyName')" /><a-button @click="addGroup">{{ t('common.add') }}</a-button></div>
  </a-card>
  <a-card :title="t('edge.combined')" size="small">
    <template #extra><a-button @click="addRule">{{ t('common.add') }}</a-button></template>
    <p class="dim">{{ t('edge.combinedHint') }}</p>
    <a-collapse v-model:active-key="open">
      <a-collapse-panel v-for="(r,i) in draft.rules" :key="String(i)" :header="`${r.priority} · ${r.group || '—'} / ${r.name || t('edge.newRule')} · ${t('edge.'+r.action)}`">
        <a-form layout="vertical" class="fields">
          <a-form-item :label="t('waf.add.name')"><a-input v-model:value="r.name" :maxlength="40" /></a-form-item>
          <a-form-item :label="t('edge.ruleGroup')"><a-input v-model:value="r.group" :maxlength="20" /></a-form-item>
          <a-form-item :label="t('edge.priority')"><a-input-number v-model:value="r.priority" /></a-form-item>
          <a-form-item :label="t('edge.site')"><a-select v-model:value="r.site" :options="['',...domains].map(value => ({ value,label:value || t('edge.all') }))" /></a-form-item>
          <a-form-item :label="t('edge.prefix')"><a-input v-model:value="r.prefix" /></a-form-item>
          <a-form-item :label="t('edge.method')"><a-input v-model:value="r.method" /></a-form-item>
          <a-form-item :label="t('edge.groups')"><a-select v-model:value="r.ipGroup" :options="['',...Object.keys(draft.groups)].map(value => ({value,label:value || t('edge.all')}))" /></a-form-item>
          <a-form-item :label="t('edge.country')"><a-input :value="r.country" :maxlength="2" @update:value="(value: string) => r.country = value.toUpperCase()" /></a-form-item>
          <a-form-item :label="t('edge.asn')"><a-input-number v-model:value="r.asn" :min="0" :max="4294967295" /></a-form-item>
          <a-form-item :label="t('edge.client')" :extra="t('edge.clientHint')">
            <a-select v-model:value="r.client" :options="['', 'crawler', 'automation', 'empty'].map(value => ({ value, label: t('edge.' + (value || 'all')) }))" />
          </a-form-item>
          <a-form-item :label="t('edge.agent')"><a-input v-model:value="r.agent" :maxlength="512" /></a-form-item>
          <a-form-item :label="t('edge.hours')">
            <a-switch :checked="!!r.hours?.length" @change="(v: boolean) => r.hours = v ? [0,24] : []" />
            <a-space v-if="r.hours?.length"><a-input-number v-model:value="r.hours[0]" :min="0" :max="23" />–<a-input-number v-model:value="r.hours[1]" :min="0" :max="24" /></a-space>
          </a-form-item>
          <a-form-item :label="t('waf.column.action')"><a-select v-model:value="r.action" :options="['log','deny','challenge','ban'].map(value => ({value,label:t('edge.'+value)}))" /></a-form-item>
          <a-form-item :label="t('waf.column.enabled')"><a-switch :checked="!r.disabled" @change="(v: boolean) => r.disabled = !v" /></a-form-item>
        </a-form>
        <a-button danger @click="draft.rules.splice(i,1)">{{ t('common.remove') }}</a-button>
      </a-collapse-panel>
    </a-collapse>
  </a-card>
</template>
<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import type { Policy } from './edgeWaf'
const props = defineProps<{ draft: Policy; domains: string[] }>()
const { t } = useI18n()
const name = ref('')
const open = ref<string[]>([])
function addGroup() {
  if (!/^[A-Za-z0-9_-]{1,48}$/.test(name.value) || name.value in props.draft.groups) return message.warning(t('edge.invalidName'))
  props.draft.groups[name.value] = []
  name.value = ''
}
function addRule() {
  open.value = [String(props.draft.rules.length)]
  props.draft.rules.push({ name: '', group: '', priority: 100, site: '', prefix: '', method: '', ipGroup: '', country: '', asn: 0, hours: [], agent: '', client: '', action: 'log', disabled: false })
}
</script>
