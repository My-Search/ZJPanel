<template>
  <a-collapse v-model:activeKey="open" ghost class="eff-collapse">
    <a-collapse-panel key="effective">
      <template #header>
        <span class="eff-head">
          <span class="eff-title">{{ t('fw.effective') }}</span>
          <a-tag v-if="effective" :color="pending ? 'orange' : 'blue'">#{{ effective.revision }} · {{ t(pending ? 'hosts.firewall.revPending' : 'fw.kernel') }}</a-tag>
          <HelpTip :text="t('fw.effectiveHint')" />
        </span>
      </template>
      <a-empty v-if="!effective" :image="simpleImage" :description="t('fw.noSnapshot')" />
      <template v-else>
        <a-alert v-if="!effective.enabled" type="info" :message="t('fw.noGate')" />
        <template v-else>
          <div class="scroll">
            <table>
              <thead><tr>
                <th>{{ t('hosts.firewall.port') }}</th><th>{{ t('hosts.firewall.source') }}</th>
                <th>{{ t('fw.reason') }}</th><th>{{ t('fw.bound') }}</th><th>{{ t('fw.hits') }}<HelpTip :text="t('fw.hitHint')" /></th>
              </tr></thead>
              <tbody>
                <tr v-for="{ line, rule } in forwards" :key="line">
                  <td v-if="rule">
                    {{ rule.protocol.toUpperCase() }} {{ rule.port }}
                    <div>{{ [rule.family, rule.destination].filter(Boolean).join(' · ') }}</div>
                  </td>
                  <td v-else>pf_allow</td>
                  <td><div class="sources">{{ rule ? rule.source || t('hosts.firewall.allPublic') : line }}</div></td>
                  <td>{{ t('fw.forwardRule') }}</td>
                  <td>{{ rule ? listening(rule.protocol, rule.port) : '—' }}</td>
                  <td>—</td>
                </tr>
                <tr v-for="(r,i) in rows" :key="i">
                  <td>
                    {{ protoLabel(r.protocol) }} {{ r.portSpec || t('hosts.firewall.allPorts') }}
                    <div v-if="r.excluded.length">{{ t('fw.exceptTCP', { ports: r.excluded.join(', ') }) }}</div>
                  </td>
                  <td><div class="sources">{{ r.source }}</div></td>
                  <td>{{ r.reason }}</td>
                  <td>{{ listening(r.protocol, r.portSpec, r.excluded) }}</td>
                  <td>{{ r.hits ? `${r.hits.packets} / ${fmtBytes(r.hits.bytes)}` : '—' }}</td>
                </tr>
                <tr><td colspan="2">{{ t('fw.remaining') }}</td><td colspan="3">{{ t('hosts.firewall.defaultDeny') }}</td></tr>
              </tbody>
            </table>
          </div>
        </template>
        <details>
          <summary>{{ t('fw.forwardActual') }} · {{ chain?.length ?? '—' }}</summary>
          <pre>{{ chain?.join('\n') || t(chain ? 'hosts.firewall.portForwardNone' : 'hosts.firewall.unverified') }}</pre>
        </details>
      </template>
    </a-collapse-panel>
  </a-collapse>
</template>
<script setup lang="ts">
import { computed, ref } from 'vue'
import { Empty } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import HelpTip from '../../shared/ui/HelpTip.vue'
import { fmtBytes } from '../../utils/format'
import { effectiveRules, forwardAllow, matchesPort, protocols, protoLabel, type Access, type Bound, type Effective } from './policy'
const props = defineProps<{
  effective?: Effective | null; pending: boolean; bound: Bound; chain?: string[] | null; protectedPorts: number[]
}>()
const simpleImage = Empty.PRESENTED_IMAGE_SIMPLE
const open = ref<string[]>([])
const { t } = useI18n()
const forwards = computed(() => (props.chain || []).map(line => ({ line, rule: forwardAllow(line) })))
const rows = computed(() => {
  const e = props.effective
  if (!e?.enabled) return []
  const accessRow = (port: number, access: Access, reason: string) => ({
    protocol: 'tcp', portSpec: String(port), reason, hits: undefined, excluded: [],
    source: access.mode === 'internal' ? t('fw.internal') : access.sources || t('hosts.firewall.allPublic'),
  })
  const auto = (e.sshPorts || props.protectedPorts).filter(p => p !== e.panelPort)
    .map(port => accessRow(port, e.settings.ssh, e.sshPorts ? 'SSH' : t('hosts.firewall.protectedPorts')))
  if (e.panelPort) {
    const reason = e.sshPorts?.includes(e.panelPort) ? `SSH / ${t('fw.panel')}` : t('fw.panel')
    auto.push(accessRow(e.panelPort, e.settings.panel, reason))
  }
  return [...auto, ...effectiveRules(e).map(r => ({
    ...r, reason: [t('hosts.firewall.whitelist'), r.comment].filter(Boolean).join(' · '),
    source: r.sourceCidr || t('hosts.firewall.allPublic'),
  }))]
})
function listening(proto: string, spec: string, excluded: number[] = []) {
  const list = protocols(proto).map(p => {
    const sockets = props.bound[p]
    if (!sockets) return '—'
    const n = sockets.filter(port => matchesPort(spec, port) && (p !== 'tcp' || !excluded.includes(port))).length
    return spec.includes('-') || !spec ? String(n) : t(n ? 'fw.seen' : 'fw.unseen')
  })
  return list.join(' / ')
}
</script>
<style scoped>
.eff-collapse { margin-top: 12px; background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
.eff-collapse :deep(.ant-collapse-item) { border-bottom: 0; }
.eff-collapse :deep(.ant-collapse-header) { align-items: center !important; padding: 10px 12px !important; }
.eff-collapse :deep(.ant-collapse-content-box) { padding: 0 12px 12px !important; }
.eff-head { display: inline-flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.eff-title { font-weight: 500; color: var(--color-ink); }
.scroll { overflow-x: auto; max-height: 340px; }
table { width: 100%; min-width: 560px; font-size: 12px; border-collapse: collapse; text-align: left; }
th, td { padding: 7px; border-bottom: 1px solid var(--border-card); overflow-wrap: anywhere; }
th { color: var(--color-slate); }
.sources { max-height: 82px; max-width: 340px; overflow-y: auto; }
.note { color: var(--color-slate); font-size: 12px; margin-top: 8px; }
summary { cursor: pointer; margin-top: 8px; font-size: 13px; }
pre { white-space: pre-wrap; overflow-wrap: anywhere; font-size: 12px; }
</style>
