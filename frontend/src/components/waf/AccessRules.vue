<template>
  <a-collapse ghost class="groups-collapse">
    <a-collapse-panel key="groups" :header="`${t('edge.ipGroup')} (${groups.length})`">
      <div class="row">
        <a-input v-model:value="groupName" :maxlength="48" :placeholder="t('edge.nameHint')" />
        <a-button :disabled="!canAdd" @click="config.groups[groupName] = []; groupName = ''">{{ t('common.add') }}</a-button>
      </div>
      <div v-for="(_, key) in config.groups" :key="key" class="group">
        <div class="row"><strong>{{ key }}</strong>
          <a-button size="small" type="text" danger :disabled="usedGroups.has(key)" @click="delete config.groups[key]">{{ t('common.remove') }}</a-button>
        </div>
        <a-select v-model:value="config.groups[key]" mode="tags" :open="false" style="width:100%" :token-separators="[',',' ','\n']" placeholder="IP / CIDR" />
      </div>
    </a-collapse-panel>
  </a-collapse>
  <div class="rule-head">
    <span class="rule-summary">{{ t('edge.enabledRuleSummary', { enabled: enabledCount, total: config.rules.length }) }} · {{ t('edge.access') }} {{ config.rules.length }}</span>
    <a-space class="rule-actions">
      <a-button :loading="analyzing" @click="analyze">{{ t('edge.analyze') }}</a-button>
      <a-button class="add-access-rule" @click="addRule">{{ t('common.add') }}</a-button>
    </a-space>
  </div>
  <a-alert v-if="analyzed" :type="conflicts.length ? 'warning' : 'success'" show-icon closable @close="analyzed = false"
    :message="conflicts.length ? t('edge.conflictsFound', { n: conflicts.length }) : t('edge.noConflict')">
    <template v-if="conflicts.length" #description>
      <ul class="conflicts">
        <li v-for="(c, i) in conflicts" :key="i">{{ c.first }} → {{ c.second }}<span v-if="c.samePriority"> · {{ t('edge.samePriority') }}</span></li>
      </ul>
    </template>
  </a-alert>
  <a-collapse v-if="config.rules.length" v-model:activeKey="expanded" :open-animation="noMotion" class="rules-collapse" accordion>
    <a-collapse-panel v-for="(r, i) in config.rules" :key="String(i)" :header="`${r.priority} · ${r.name || t('edge.ruleName')} · ${t('edge.' + r.action)}`">
      <template #extra>
        <span @click.stop>
          <a-switch v-model:checked="r.disabled" :checked-value="false" :un-checked-value="true" size="small" :aria-label="r.name || t('edge.ruleName')" />
        </span>
      </template>
      <RuleEditor :rule="r" :index="i" :groups="groups" @remove="remove(i)" />
    </a-collapse-panel>
  </a-collapse>
</template>
<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { post } from '../../api'
import { accessRule, type Policy } from '../edgeWaf'
import RuleEditor from './RuleEditor.vue'
const { config } = defineProps<{ config: Policy }>()
const { t } = useI18n()
// 规则编辑展开后直接输入，禁用高度补间动画避免展开过程中目标位移。
const noMotion = {}
const expanded = ref<string>(), groupName = ref('')
const analyzing = ref(false), analyzed = ref(false)
const conflicts = ref<{ first: string; second: string; samePriority: boolean }[]>([])
const groups = computed(() => Object.keys(config.groups).map(value => ({ value, label: value })))
const enabledCount = computed(() => config.rules.filter(r => !r.disabled).length)
const usedGroups = computed(() => {
  const all = [...config.rules, ...(config.packs || []).flatMap(p => p.rules)]
  return new Set(all.map(r => r.ipGroup).filter(Boolean))
})
const canAdd = computed(() => /^[a-zA-Z0-9_-]{1,48}$/.test(groupName.value) && !(groupName.value in config.groups))
function addRule() {
  config.rules.push(accessRule())
  expanded.value = String(config.rules.length - 1)
}
function remove(i: number) {
  config.rules.splice(i, 1)
  expanded.value = undefined
}
async function analyze() {
  analyzing.value = true
  try {
    conflicts.value = await post('/api/waf/edge/analyze', config)
    analyzed.value = true
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('edge.saveFailed'))
  } finally {
    analyzing.value = false
  }
}
</script>
<style scoped>
.conflicts { margin: 0; padding-left: 18px; }
.rule-head { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin: 4px 0 10px; }
.rule-summary { font-size: 12px; color: var(--color-slate); white-space: nowrap; }
.rule-actions { margin-left: auto; }
.groups-collapse :deep(.ant-collapse-item) { border-bottom: 1px solid var(--border-card); }
.groups-collapse :deep(.ant-collapse-header) { padding: 8px 4px !important; font-size: 13px !important; color: var(--color-slate) !important; }
.groups-collapse :deep(.ant-collapse-content-box) { padding: 4px 0 10px !important; }
.rules-collapse :deep(.ant-collapse-item) { border-bottom: 1px solid var(--border-card); }
.rules-collapse :deep(.ant-collapse-header) { padding: 9px 4px !important; font-size: 13px !important; align-items: center !important; }
.rules-collapse :deep(.ant-collapse-content-box) { padding: 8px 0 10px !important; }
</style>
