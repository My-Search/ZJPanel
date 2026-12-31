<template>
  <a-modal open :width="680" :title="restore ? t('fw.restoreFrom', { n: restore }) : t('fw.preview')"
    :ok-text="t('hosts.firewall.saveAndApply')" :confirm-loading="busy" :cancel-button-props="{ disabled: busy }"
    :closable="!busy" :mask-closable="false" :keyboard="!busy" :ok-button-props="{ disabled: invalid }"
    @cancel="emit('close')" @ok="submit">
    <div class="review">
      <a-alert v-if="stale" type="warning" show-icon :message="t('fw.unverifiedBase')" />
      <template v-if="!restore">
        <a-form layout="vertical" :disabled="busy">
          <div class="pair">
            <div v-for="k in entries" :key="k">
              <a-form-item>
                <template #label>{{ k === 'ssh' ? `SSH · TCP ${ssh.join(', ')}` : `${t('fw.panel')} · TCP ${panel}` }}<HelpTip :text="t(advanced ? 'fw.accessHint' : 'fw.upgrade')" /></template>
                <a-select v-model:value="settings[k].mode" :options="options" :disabled="!advanced" @change="settings[k].sources = ''" />
                <a-textarea v-if="settings[k].mode === 'sources'" v-model:value="settings[k].sources" :rows="2"
                  :placeholder="t('hosts.firewall.sourcePlaceholder')" style="margin-top: 8px" />
              </a-form-item>
            </div>
          </div>
          <a-alert v-if="conflicting" type="error" show-icon :message="t('fw.samePort')" />
          <div class="pair">
            <a-form-item>
              <template #label>{{ t('fw.site') }}<HelpTip :text="t('fw.siteHint')" /></template>
              <a-select v-model:value="settings.checkSiteId" :options="sites" :loading="loadingSites" />
            </a-form-item>
            <a-form-item :label="t('hosts.firewall.confirmTimeout')">
              <a-input-number v-model:value="draft.policy.confirmTimeoutSec" :min="60" :max="1800" :precision="0" addon-after="s" />
            </a-form-item>
          </div>
          <a-checkbox v-model:checked="settings.manualConfirm">{{ t('fw.manual') }}</a-checkbox>
        </a-form>
      </template>
      <a-alert v-if="!draft.policy.enabled" type="warning" show-icon :message="t('fw.noGate')" />
      <a-alert v-else-if="!draft.rules.some(r => r.enabled)" type="warning" show-icon :message="t('hosts.firewall.confirmEnableContent')" />
      <b>{{ t('fw.diff') }}</b>
      <PolicyChanges :before="before" :after="draft" />
      <div v-if="applied" class="muted">{{ t('fw.impactBase', { n: applied.revision }) }}</div>
      <div v-if="affected.length" class="bindings">{{ t('fw.affected') }} {{ affected.join(' · ') }}<HelpTip :text="t('fw.impactHint')" /></div>
      <a-alert v-if="previousRestricted && draft.policy.enabled" type="warning" show-icon :message="t('fw.previousRestricted')" />
      <a-alert v-if="draft.policy.enabled" type="info" show-icon :message="t(manual ? 'fw.waitManual' : 'fw.waitAuto')" />
      <a-checkbox v-if="ackRequired" v-model:checked="ack" :disabled="busy">{{ t('fw.ack') }}</a-checkbox>
    </div>
  </a-modal>
</template>
<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { get } from '../../api'
import { accessChanged, affectedBindings, copyBundle, type Bound, type Bundle, type Effective } from './policy'
import PolicyChanges from './PolicyChanges.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'

const props = defineProps<{
  before: Bundle; candidate: Bundle; hostId: number; panel: number; ssh: number[]; bound: Bound
  busy: boolean; advanced: boolean; stale: boolean; restore: number
  applied?: Effective | null; previousRestricted: boolean
}>()
const emit = defineEmits<{ close: []; apply: [draft: Bundle, ack: boolean] }>()
const { t } = useI18n()
const draft = ref(copyBundle(props.candidate.policy, props.candidate.rules))
const settings = draft.value.policy.settings
const entries = computed(() => props.panel ? ['ssh', 'panel'] as const : ['ssh'] as const)
const options = computed(() => [
  { value: '', label: t('fw.autoAllow') }, { value: 'sources', label: t('fw.limited') }, { value: 'internal', label: t('fw.internal') },
])
const ack = ref(false)
const ackRequired = computed(() => accessChanged(props.before.policy.settings, settings) ||
  (draft.value.policy.enabled && !!(props.previousRestricted || settings.ssh.mode || settings.panel.mode)))
const manual = computed(() => settings.manualConfirm || ackRequired.value || !!props.restore)
const affected = computed(() => affectedBindings(props.before, draft.value, props.bound, props.ssh, props.panel, props.applied))
const conflicting = computed(() => draft.value.policy.enabled && props.ssh.includes(props.panel) &&
  (settings.ssh.mode !== settings.panel.mode || settings.ssh.sources.trim() !== settings.panel.sources.trim()))
const invalid = computed(() => conflicting.value || (ackRequired.value && !ack.value) || !draft.value.policy.confirmTimeoutSec ||
  [settings.ssh, settings.panel].some(a => a.mode === 'sources' && !a.sources.trim()))
watch(() => [settings.ssh, settings.panel], () => { ack.value = false }, { deep: true })
const submit = () => { if (!invalid.value && !props.busy) emit('apply', draft.value, ack.value) }
const loadingSites = ref(false)
const siteList = ref<{ id: number; domain: string }[]>([])
const sites = computed(() => [{ value: 0, label: t('fw.noCheck') }, ...siteList.value.map(s => ({ value: s.id, label: `#${s.id} ${s.domain}` }))])
onMounted(async () => {
  if (props.restore) return
  loadingSites.value = true
  try { siteList.value = await get(`/api/hosts/${props.hostId}/firewall/check-sites`) }
  catch { /* 请求层显示原因；保留原有站点选择 */ }
  finally { loadingSites.value = false }
})
</script>
<style scoped>
.review { display: grid; gap: 12px; padding-top: 8px; }
.pair { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(220px, 100%), 1fr)); gap: 8px; }
.pair :deep(.ant-form-item) { margin-bottom: 6px; min-width: 0; }
.muted { color: var(--color-slate); font-size: 12px; margin-bottom: 8px; }
.bindings { font-size: 13px; max-height: 120px; overflow: auto; overflow-wrap: anywhere; }
</style>
