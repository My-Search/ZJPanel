<template>
  <a-drawer open :title="t('edge.manage')" width="min(760px, 100vw)" :mask-closable="!saving" :closable="!saving" @close="close">
    <div class="editor">
      <a-alert v-if="stale || view?.revision !== base" type="warning" show-icon :message="t('edge.stale')" />
      <a-alert v-else-if="failed" type="error" show-icon :message="t('edge.saveFailed')" />
      <a-select v-model:value="section" class="section" :options="sections" :aria-label="t('edge.manage')" />
      <fieldset :disabled="saving" :inert="saving">
        <ProfileSettings v-if="section === 'profiles'" v-model:name="selectedProfile" :config="config" />
        <template v-else-if="section === 'routes'">
          <p class="note">{{ t('edge.routeHint') }}</p>
          <div class="row"><strong>{{ t('edge.sites') }}</strong>
            <a-select v-model:value="site" show-search :placeholder="t('edge.site')" :options="available" />
            <a-button :disabled="!site" @click="override">{{ t('common.add') }}</a-button>
          </div>
          <div v-for="(_, domain) in config.sites" :key="domain" class="row">
            <span>{{ domain }}</span><a-select v-model:value="config.sites[domain]" :options="profiles" />
            <a-button type="text" @click="delete config.sites[domain]">{{ t('edge.inherit') }}</a-button>
          </div>
          <a-divider />
          <div class="row"><strong>{{ t('edge.routes') }}</strong>
            <a-button :disabled="!domainNames.length" @click="config.routes.push({ site: domainNames[0]!.value, method: '', prefix: '/', profile: config.default })">{{ t('common.add') }}</a-button>
          </div>
          <div v-for="(r, i) in config.routes" :key="i" class="row group">
            <a-select v-model:value="r.site" :options="domainNames" show-search />
            <a-input v-model:value="r.prefix" :placeholder="t('edge.prefix')" />
            <a-input v-model:value="r.method" :placeholder="t('edge.method')" @blur="r.method = r.method.trim().toUpperCase()" />
            <a-select v-model:value="r.profile" :options="profiles" />
            <a-button type="text" danger @click="config.routes.splice(i, 1)">{{ t('common.remove') }}</a-button>
          </div>
        </template>
        <PackEditor v-else-if="section === 'packs'" :config="config" />
        <AccessRules v-else-if="section === 'access'" :config="config" />
        <PolicyChecks v-else :key="section" :config="config" :history="view?.history || []" :history-mode="section === 'history'" @restore="restore" />
      </fieldset>
    </div>
    <template #footer>
      <div class="row footer">
        <span class="note">{{ t('edge.draft', { id: base }) }}</span>
        <a-button :disabled="saving" @click="close">{{ t('common.cancel') }}</a-button>
        <a-button type="primary" :loading="saving" :disabled="!changed || stale || view?.revision !== base" @click="confirm">{{ t('edge.apply') }}</a-button>
      </div>
    </template>
  </a-drawer>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Modal, message } from 'ant-design-vue'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import type { Policy } from '../edgeWaf'
import ProfileSettings from './ProfileSettings.vue'
import AccessRules from './AccessRules.vue'
import PackEditor from './PackEditor.vue'
import PolicyChecks from './PolicyChecks.vue'

const { t } = useI18n()
const emit = defineEmits<{ close: [] }>()
const { saving, view, stale, publishDraft, domainNames } = useEdgeWaf()
const base = view.value!.revision
const original = JSON.stringify(view.value!.config)
const config = ref<Policy>(JSON.parse(original))
const selectedProfile = ref(config.value.default)
const changed = computed(() => JSON.stringify(config.value) !== original)
const section = ref('profiles'), site = ref<string>(), failed = ref(false)
const sections = computed(() => ['profiles', 'routes', 'packs', 'access', 'verify', 'history'].map(value => ({ value, label: t(`edge.${value}`) })))
const profiles = computed(() => Object.keys(config.value.profiles).map(value => ({ value, label: value })))
const available = computed(() => domainNames.value.filter(d => !Object.hasOwn(config.value.sites, d.value)))
function override() {
  if (site.value) config.value.sites[site.value] = config.value.default
  site.value = undefined
}
function restore(value: Policy) {
  const replace = () => {
    config.value = value
    selectedProfile.value = value.default
    failed.value = false
    section.value = 'profiles'
    message.info(t('edge.restored'))
  }
  if (changed.value) Modal.confirm({ title: t('edge.discard'), onOk: replace })
  else replace()
}
function close() {
  if (saving.value) return
  if (!changed.value) { emit('close'); return }
  Modal.confirm({ title: t('edge.discard'), onOk: () => emit('close') })
}
function confirm() {
  const c = config.value
  const validRule = (r: Policy['rules'][number]) => !!r.name.trim() && !r.conditions?.some(x => !x.pattern || (x.location !== 'text' && !x.name))
  const packed = c.packs || []
  const invalidPacks = packed.length > 32 || new Set(packed.map(p => p.name)).size !== packed.length ||
    c.rules.length + packed.reduce((n, p) => n + p.rules.length, 0) > 256 ||
    packed.some(p => !p.name.trim() || !p.rules.length || p.rules.some(r => !validRule(r)))
  if (invalidPacks || c.rules.some(r => !validRule(r)) || Object.values(c.groups).some(group => !group.length)) {
    message.warning(t('edge.invalidDraft'))
    section.value = invalidPacks ? 'packs' : 'access'
    return
  }
  const current = view.value!.config.default
  const profile = c.profiles[c.default]!
  const packedRules = (c.packs || []).reduce((n, p) => n + p.rules.length, 0)
  const impact = [
    current !== c.default && t('edge.profileSwitch', { from: current, to: c.default }),
    t('edge.impact', { mode: t('edge.' + profile.mode), sites: Object.keys(c.sites).length, routes: c.routes.length, rules: c.rules.length + packedRules }),
    t('edge.sensitiveChange', { inspection: t('edge.' + (profile.inspection || 'off')), failOpen: t(profile.failOpen ? 'common.enabled' : 'common.disabled') }),
  ]
  Modal.confirm({
    title: t('edge.apply'),
    content: impact.filter(Boolean).join(' '),
    onOk: async () => {
      const result = await publishDraft(c, base)
      failed.value = result === 'failed'
      if (result === 'ok') { message.success(t('edge.applied')); emit('close') }
      else if (result === 'invalid') message.warning(t('edge.invalidDraft'))
    },
  })
}
</script>

<style scoped>
.section { width: 100%; margin-bottom: 16px; }
fieldset { border: none; padding: 0; margin: 0; min-width: 0; }
.editor :deep(.row), .footer { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin: 8px 0; }
.editor :deep(.row > :is(.ant-select, .ant-input, .ant-input-number, span, strong)), .footer span { flex: 1 1 120px; min-width: 0; overflow-wrap: anywhere; }
.editor :deep(.group) { border: 1px solid var(--border-card); border-radius: var(--radius-cards); padding: 10px; }
.editor :deep(.note), .note { font-size: 12px; color: var(--color-slate); line-height: 1.6; }
.editor :deep(.grid) { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 0 14px; }
.editor :deep(.ant-form-item) { margin-bottom: 14px; }
.editor :deep(.ant-input-number) { width: 100%; }
.editor :deep(.ant-form-item-label) { white-space: normal; }
.editor :deep(.ant-alert) { margin-bottom: 12px; }
@media (max-width: 560px) { .editor :deep(.grid) { grid-template-columns: minmax(0, 1fr); } .footer span { flex-basis: 100%; } }
</style>
