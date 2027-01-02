<template>
  <div class="def-box">
    <div class="def-bar">
      <div class="def-row">
        <strong>{{ t('defense.policyTitle') }}</strong>
        <StateTag :state="verified" />
        <HelpTip :text="t('defense.inheritance')" />
      </div>
      <div class="def-row">
        <a-radio-group v-if="!localOnly" v-model:value="scope" :disabled="busy" size="small">
          <a-radio-button value="host">{{ t('defense.scope.host') }}</a-radio-button>
          <a-radio-button v-if="group" value="group">{{ t('defense.scope.group') }} · {{ group }}</a-radio-button>
          <a-radio-button value="global">{{ t('defense.scope.global') }}</a-radio-button>
        </a-radio-group>
        <a-button size="small" :loading="loading" :disabled="saving" @click="load">{{ t('defense.reloadPolicy') }}</a-button>
        <a-button size="small" :disabled="!online || busy" @click="sync">{{ t('defense.sync') }}</a-button>
      </div>
    </div>
    <template v-if="view">
      <div class="policy-status">
        <span class="def-hint">{{ t('defense.expectedPolicy') }} · {{ view.source }} · v{{ view.effective.revision || 0 }} · {{ view.hash }}</span>
        <span class="def-hint">Agent · {{ health?.hash ? `v${health.revision} · ${health.hash}` : '—' }} {{ health?.error }}</span>
        <span v-if="view.effective.siteRoots?.length" class="def-hint">{{ t('defense.siteRoots') }} · {{ view.effective.siteRoots.join(', ') }}</span>
      </div>
    </template>
    <a-alert v-if="error" type="warning" show-icon :message="t('defense.fetchFailed')" />
    <template v-if="view && policy">
      <div class="def-bar policy-block">
        <strong>{{ view.scope }} · v{{ view.version }}</strong>
        <a-checkbox v-if="!localOnly && scope !== 'global'" v-model:checked="inherit">{{ t('defense.inherit') }}</a-checkbox>
      </div>
      <a-alert v-if="inherit && !view.inherit" type="warning" show-icon :message="t('defense.dropOverride')" />
      <template v-else>
        <div class="policy-grid policy-block" v-if="!localOnly">
          <label v-for="k in switches" :key="k">{{ t(`defense.switch.${k}`) }}<a-switch v-model:checked="policy[k]" :disabled="locked" /></label>
          <label>{{ t('hosts.defense.autoBan') }}<a-switch v-model:checked="policy.ssh.autoBan" :disabled="locked" /></label>
        </div>
        <div class="policy-block" v-if="!localOnly">
          <div class="sub-title">{{ t('hosts.defense.sshBruteForce') }}<HelpTip :text="t('defense.monitorHint')" /></div>
          <div class="policy-grid">
            <label>{{ t('defense.window') }}<a-input-number v-model:value="policy.ssh.windowSecs" :precision="0" :min="60" :max="86400" :disabled="locked" /></label>
            <label>{{ t('hosts.defense.failThreshold') }}<a-input-number v-model:value="policy.ssh.maxFails" :precision="0" :min="3" :max="1000" :disabled="locked" /></label>
            <label>{{ t('defense.duration') }}<a-input-number v-model:value="policy.ssh.banSeconds" :precision="0" :min="60" :max="604800" :disabled="locked" /></label>
          </div>
        </div>
        <div v-if="honeypotSupported" class="policy-block">
          <div class="sub-title">{{ t('defense.honeypot.title') }}<HelpTip :text="t('defense.honeypot.hint')" /></div>
          <div class="policy-grid">
            <label>{{ t('defense.honeypot.enable') }}<a-switch :checked="!!policy.honeypot?.enabled" :disabled="locked" @update:checked="setHoneypotEnabled" /></label>
          </div>
          <div v-if="policy.honeypot" class="policy-grid" style="margin-top: 10px">
            <label>{{ t('defense.honeypot.sshPort') }}<a-input-number v-model:value="policy.honeypot.sshPort" :precision="0" :min="1" :max="65535" :disabled="locked || !policy.honeypot.enabled || policy.honeypot.takeoverSsh" /></label>
            <label>{{ t('defense.honeypot.httpDecoy') }}<a-switch v-model:checked="policy.honeypot.httpDecoy" :disabled="locked || !policy.honeypot.enabled" /></label>
            <label v-if="policy.honeypot.httpDecoy">{{ t('defense.honeypot.httpPort') }}<a-input-number v-model:value="policy.honeypot.httpPort" :precision="0" :min="1024" :max="65535" :disabled="locked || !policy.honeypot.enabled" /></label>
            <label>{{ t('defense.honeypot.autoBan') }}<a-switch v-model:checked="policy.honeypot.autoBan" :disabled="locked || !policy.honeypot.enabled" /></label>
            <template v-if="policy.honeypot.autoBan">
              <label>{{ t('defense.honeypot.banThreshold') }}<a-input-number v-model:value="policy.honeypot.banThreshold" :precision="0" :min="1" :max="100" :disabled="locked || !policy.honeypot.enabled" /></label>
              <label>{{ t('defense.honeypot.banWindowSecs') }}<a-input-number v-model:value="policy.honeypot.banWindowSecs" :precision="0" :min="60" :max="86400" :disabled="locked || !policy.honeypot.enabled" /></label>
              <label>{{ t('defense.honeypot.banSeconds') }}<a-input-number v-model:value="policy.honeypot.banSeconds" :precision="0" :min="60" :max="604800" :disabled="locked || !policy.honeypot.enabled" /></label>
            </template>
            <label>{{ t('defense.honeypot.maxPerIp') }}<a-input-number v-model:value="policy.honeypot.maxPerIp" :precision="0" :min="1" :max="64" :disabled="locked || !policy.honeypot.enabled" /></label>
          </div>
          <div v-if="policy.honeypot" class="policy-grid" style="margin-top: 10px">
            <label>{{ t('defense.honeypot.takeoverSsh') }}<a-switch :checked="policy.honeypot.takeoverSsh" :disabled="locked || !policy.honeypot.enabled" @update:checked="setTakeover" /></label>
            <label>{{ t('defense.honeypot.unlockSeconds') }}<a-input-number v-model:value="policy.honeypot.unlockSeconds" :precision="0" :min="5" :max="3600" :disabled="locked || !policy.honeypot.enabled" /></label>
            <label>{{ t('defense.honeypot.chainTimeoutSecs') }}<a-input-number v-model:value="policy.honeypot.chainTimeoutSecs" :precision="0" :min="5" :max="3600" :disabled="locked || !policy.honeypot.enabled" /></label>
          </div>
          <div v-if="policy.honeypot?.takeoverSsh" class="policy-block">
            <div class="sub-title">{{ t('defense.honeypot.unlockChain') }}<HelpTip :text="t('defense.honeypot.unlockChainHint')" /></div>
            <div v-for="(_, i) in policy.honeypot.unlockChain" :key="i" class="def-row exception">
              <a-input-password v-model:value="policy.honeypot.unlockChain[i]" :disabled="locked || !policy.honeypot.enabled" :placeholder="t('defense.honeypot.unlockChainPh', { n: i + 1 })" />
              <a-button :disabled="locked || !policy.honeypot.enabled" @click="policy.honeypot.unlockChain.splice(i, 1)">{{ t('defense.remove') }}</a-button>
            </div>
            <a-button size="small" :disabled="locked || !policy.honeypot.enabled || policy.honeypot.unlockChain.length >= 16" @click="policy.honeypot.unlockChain.push('')">{{ t('defense.honeypot.addChain') }}</a-button>
          </div>
          <div v-if="policy.honeypot" class="def-hint" style="margin-top: 8px">{{ policy.honeypot.autoBan ? t('defense.honeypot.autoBanHint') : t('defense.honeypot.observeOnly') }}</div>
        </div>
        <a-collapse ghost class="policy-more">
          <a-collapse-panel key="advanced" :header="t('defense.advancedRules')">
            <div class="policy-fields">
              <label v-if="!localOnly">{{ t('defense.ladder') }}<a-input v-model:value="ladder" :disabled="locked" placeholder="21600, 86400, 604800" /></label>
              <label>{{ t('hosts.defense.whitelist') }}<a-select v-model:value="policy.whitelist" v-bind="tags" :disabled="locked" :placeholder="t('hosts.defense.whitelistPlaceholder')" /></label>
              <label v-if="!localOnly">{{ t('defense.trusted') }}<a-select v-model:value="policy.ssh.trusted" v-bind="tags" :disabled="locked" /></label>
              <label v-if="!localOnly">{{ t('defense.watch') }}<a-select v-model:value="policy.watch" v-bind="paths" :disabled="locked" /></label>
              <label v-if="!localOnly">{{ t('defense.webRoots') }}<a-select v-model:value="policy.webRoots" v-bind="paths" :disabled="locked" /></label>
            </div>
            <div class="sub-title">{{ t('defense.exceptions') }}</div>
            <div v-for="(ex, i) in policy.exceptions" :key="i" class="def-row exception">
              <a-input v-model:value="ex.ip" :disabled="locked" :placeholder="t('hosts.defense.whitelistPlaceholder')" />
              <a-input v-model:value="ex.until" :disabled="locked" placeholder="2030-01-01T12:00:00Z" />
              <a-button :disabled="locked" @click="policy.exceptions.splice(i, 1)">{{ t('defense.remove') }}</a-button>
            </div>
            <a-button size="small" :disabled="locked" @click="addException">{{ t('defense.addException') }}</a-button>
          </a-collapse-panel>
        </a-collapse>
      </template>
      <div class="def-bar policy-foot">
        <span class="def-row"><a-button type="primary" :loading="saving" :disabled="busy || (inherit && view.inherit)" @click="askSave(0)">{{ t('hosts.defense.saveAndPush') }}</a-button><HelpTip :text="t('defense.offlineHint')" /></span>
      </div>
    </template>
  </div>
  <section v-if="view?.history?.length" class="def-box">
    <div class="def-bar"><strong>{{ t('defense.versions') }}</strong></div>
    <div v-for="v in view.history" :key="v.id" class="def-line">
      <span>v{{ v.id }} · {{ v.inherit ? t('defense.inherit') : t('defense.override') }}</span>
      <span class="def-hint">{{ fmtDateTime(v.createdAt) }}</span>
      <a-button size="small" @click="preview = v.inherit ? t('defense.inherit') : JSON.stringify(v.value, null, 2)">{{ t('common.details') }}</a-button>
      <a-button size="small" :disabled="busy || view.version === v.id" @click="askSave(v.id)">{{ t('defense.rollback') }}</a-button>
    </div>
  </section>
  <a-modal :open="!!preview" :footer="null" :title="t('defense.versions')" @cancel="preview = ''"><pre class="def-evidence">{{ preview }}</pre></a-modal>
  <a-modal :open="!!change" :confirm-loading="saving" :title="t('defense.confirmPolicy')" @ok="save" @cancel="change = undefined">
    <p>{{ t('defense.scopeWarning', { scope: view?.scope }) }}</p>
    <strong v-if="change?.restore">{{ t('defense.rollback') }} · v{{ change.restore }}</strong>
    <strong v-else-if="change?.inherit">{{ t('defense.inherit') }}</strong>
    <pre v-else class="def-evidence">{{ JSON.stringify(change?.policy, null, 2) }}</pre>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { getQuiet, post, put } from '../../api'
import { fmtDateTime } from '../../utils/format'
import type { Health, HoneypotPolicy, Policy, PolicyView } from './types'
import StateTag from './StateTag.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'

const props = defineProps<{ base: string; group: string; online: boolean; verified: string; health?: Health; honeypotSupported?: boolean; localOnly?: boolean }>()
const emit = defineEmits<{ changed: [] }>()
const { t } = useI18n()
const scope = ref('host')
const view = ref<PolicyView>()
const policy = ref<Policy>()
const inherit = ref(false)
const ladder = ref('')
const preview = ref('')
const change = ref<{ scope: string; scopeKey: string; version: number; restore: number; inherit: boolean; policy?: Policy }>()
const saving = ref(false)
const loading = ref(false)
const error = ref(false)
const busy = computed(() => saving.value || loading.value)
const locked = computed(() => busy.value || inherit.value)
const switches = ['enabled', 'loginAudit', 'files', 'processes', 'banPrivate'] as const
const defaultHoneypot = (): HoneypotPolicy => ({ enabled: true, sshPort: 2222, httpDecoy: true, httpPort: 18089, autoBan: false, banThreshold: 3, banWindowSecs: 600, banSeconds: 21600, maxPerIp: 10, takeoverSsh: false, unlockChain: [], chainTimeoutSecs: 180, unlockSeconds: 180 })
function setTakeover(v: boolean) {
  if (!policy.value?.honeypot) return
  policy.value.honeypot.takeoverSsh = v
  if (v) policy.value.honeypot.sshPort = 22
  else if (policy.value.honeypot.sshPort === 22) policy.value.honeypot.sshPort = 2222
}
function setHoneypotEnabled(v: boolean) {
  if (!policy.value) return
  const cur = policy.value.honeypot
  policy.value.honeypot = v ? { ...defaultHoneypot(), ...(cur || {}), enabled: true } : cur ? { ...cur, enabled: false } : { ...defaultHoneypot(), enabled: false }
}
const paths = { mode: 'tags', tokenSeparators: ['\n'], open: false } as const
const tags = { ...paths, tokenSeparators: [' ', ',', '\n'] }
async function load() {
  loading.value = true
  view.value = undefined
  policy.value = undefined
  try {
    const r = await getQuiet<PolicyView>(`${props.base}/policy`, { scope: scope.value })
    const p = structuredClone(r.template)
    p.exceptions ??= []
    for (const k of ['watch', 'webRoots', 'whitelist'] as const) p[k] ??= []
    if (p.honeypot) {
      p.honeypot = { ...defaultHoneypot(), ...p.honeypot }
      p.honeypot.unlockChain = Array.isArray(p.honeypot.unlockChain) ? p.honeypot.unlockChain : []
    }
    p.ssh.hours ??= []
    p.ssh.trusted ??= []
    ladder.value = (p.ssh.ladder || []).join(', ')
    inherit.value = r.inherit
    view.value = r
    policy.value = p
    error.value = false
  } catch { error.value = true } finally { loading.value = false }
}
watch(scope, load, { immediate: true })
function addException() {
  policy.value?.exceptions.push({ ip: '', until: new Date(Date.now() + 3600000).toISOString() })
}
function askSave(restore: number) {
  if (!view.value || !policy.value || busy.value) return
  let p: Policy | undefined
  if (!restore && !inherit.value) {
    p = JSON.parse(JSON.stringify(policy.value)) as Policy
    if (!props.localOnly) {
      p.ssh.ladder = ladder.value.trim() ? ladder.value.trim().split(/[,\s]+/).map(Number) : []
      const { windowSecs, maxFails, banSeconds, ladder: steps } = p.ssh
      if (!windowSecs || !maxFails || !banSeconds || steps.length > 8 || steps.some((v, i) => !Number.isInteger(v) || v < (steps[i - 1] ?? banSeconds) || v > 604800)) {
        message.warning(t('defense.invalidRules')); return
      }
    }
    if (p.exceptions.some(e => !e.ip.trim() || !/(Z|[+-]\d\d:\d\d)$/.test(e.until) || !Number.isFinite(Date.parse(e.until)))) {
      message.warning(t('defense.invalidException')); return
    }
    if (p.honeypot?.enabled) {
      const hp = p.honeypot
      if (hp.takeoverSsh) hp.sshPort = 22
      if (!Number.isInteger(hp.sshPort) || hp.sshPort < 1 || hp.sshPort > 65535 || (!hp.takeoverSsh && hp.sshPort === 22) ||
        (hp.httpDecoy && (!Number.isInteger(hp.httpPort) || hp.httpPort < 1024 || hp.httpPort > 65535 || hp.httpPort === hp.sshPort))) {
        message.warning(t('defense.honeypot.invalid')); return
      }
      if (hp.unlockChain.length > 16 || hp.unlockChain.some(v => !v || v.length > 128)) {
        message.warning(t('defense.honeypot.invalidChain')); return
      }
      if (hp.takeoverSsh && hp.unlockChain.length === 0) {
        message.warning(t('defense.honeypot.needChain')); return
      }
    }
  }
  change.value = { scope: scope.value, scopeKey: view.value.scope, version: view.value.version, restore, inherit: inherit.value, policy: p }
}
async function save() {
  if (!change.value || busy.value) return
  saving.value = true
  try {
    const r = await put<{ pushed: number }>(`${props.base}/policy`, change.value, { timeout: 120000 })
    message.info(t('defense.saved', { count: r.pushed }))
    change.value = undefined
    emit('changed')
    await load()
  } catch { /* 版本冲突时保留草稿，用户决定何时重新加载 */ } finally { saving.value = false }
}
async function sync() {
  if (!props.online || busy.value) return
  saving.value = true
  try {
    const r = await post<{ pushed: number }>(`${props.base}/sync`)
    message.info(t(r.pushed ? 'defense.sent' : 'defense.notSent'))
    emit('changed')
  } catch { /* 接口拦截器已提示 */ } finally { saving.value = false }
}
</script>

<style scoped>
.policy-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(245px, 100%), 1fr)); gap: 14px 24px; }
.policy-grid label { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.policy-block { margin: 14px 0; border-top: 1px solid var(--border-card); padding-top: 12px; }
.policy-status { display: grid; gap: 2px; }
.policy-foot { margin-top: 12px; }
.sub-title { margin: 12px 0 8px; font-weight: 500; }
.policy-more { margin-top: 4px; }
.policy-more :deep(.ant-collapse-header) { padding-inline: 0 !important; }
.policy-more :deep(.ant-collapse-content-box) { padding-inline: 0 !important; }
.policy-fields { margin: 6px 0 10px; }
.policy-fields label { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(250px, 100%), 1fr)); gap: 6px; align-items: center; margin: 10px 0; }
.policy-fields .ant-select { min-width: 0; }
.exception { margin: 6px 0; }
.exception .ant-input { flex: 1 1 215px; }
</style>
