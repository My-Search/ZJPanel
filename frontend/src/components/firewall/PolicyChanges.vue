<template>
  <div class="changes">
    <div v-for="item in fields" :key="item[0]" class="field">
      <b>{{ item[0] }}</b>
      <span><del v-if="item[1] !== item[2]">{{ item[1] }} → </del>{{ item[2] }}</span>
    </div>
    <div v-if="removed.length || added.length" class="diff">
      <div v-for="item in removed" :key="'-' + item.index" class="minus">− {{ item.text }}</div>
      <div v-for="item in added" :key="'+' + item.index" class="plus">+ {{ item.text }}</div>
    </div>
    <div v-else class="muted">{{ t('fw.sameRules') }}</div>
    <details v-if="after.rules.length">
      <summary>{{ t('fw.allRules', { n: after.rules.length }) }}</summary>
      <div v-for="(r, i) in after.rules" :key="i">{{ describe(r) }}</div>
    </details>
  </div>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { protoLabel, subtractRules, type Access, type Bundle, type Rule } from './policy'

const props = defineProps<{ before: Bundle; after: Bundle }>()
const { t } = useI18n()
const access = (a: Access) => a.mode === 'sources' ? a.sources : t(a.mode === 'internal' ? 'fw.internal' : 'fw.autoAllow')
const fields = computed(() => {
  const a = props.before.policy, b = props.after.policy
  const state = (on: boolean) => t(on ? 'hosts.common.on' : 'hosts.common.off')
  const check = (site: number) => site ? `#${site}` : t('fw.noCheck')
  return [
    [t('hosts.firewall.title'), state(a.enabled), state(b.enabled)],
    ['SSH', access(a.settings.ssh), access(b.settings.ssh)],
    [t('fw.panel'), access(a.settings.panel), access(b.settings.panel)],
    [t('fw.manual'), state(a.settings.manualConfirm), state(b.settings.manualConfirm)],
    [t('fw.site'), check(a.settings.checkSiteId), check(b.settings.checkSiteId)],
    [t('hosts.firewall.confirmTimeout'), `${a.confirmTimeoutSec}s`, `${b.confirmTimeoutSec}s`],
  ]
})
const describe = (r: Rule) => [protoLabel(r.protocol), r.portSpec || t('hosts.firewall.allPorts'),
  r.sourceCidr || t('hosts.firewall.allPublic'), r.comment, !r.enabled && t('hosts.firewall.notEnabled')].filter(Boolean).join(' · ')
const lines = (a: Rule[], b: Rule[]) => subtractRules(a, b).map((r, index) => ({ text: describe(r), index }))
const removed = computed(() => lines(props.before.rules, props.after.rules))
const added = computed(() => lines(props.after.rules, props.before.rules))
</script>
<style scoped>
.changes { display: grid; gap: 6px; font-size: 13px; line-height: 1.6; overflow-wrap: anywhere; }
.field { display: grid; grid-template-columns: minmax(96px, 32%) 1fr; gap: 8px; }
del, .muted { color: var(--color-slate); }
.diff { padding: 8px 12px; border: 1px solid var(--border-card); border-radius: 8px; max-height: 220px; overflow: auto; }
.minus { color: #df5050; }
.plus { color: #199971; }
summary { cursor: pointer; }
</style>
