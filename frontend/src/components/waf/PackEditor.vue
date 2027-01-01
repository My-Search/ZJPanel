<template>
  <p class="note">{{ t('edge.packHint') }}</p>
  <div class="row">
    <a-space wrap>
      <a-button @click="addPack">{{ t('edge.packNew') }}</a-button>
      <a-button :disabled="!packs.length" @click="exportAll">{{ t('edge.packExportAll') }}</a-button>
      <a-button @click="fileInput?.click()">{{ t('edge.packImport') }}</a-button>
      <span class="dim">{{ t('edge.packCount', { n: packs.length }) }}</span>
    </a-space>
    <input ref="fileInput" type="file" accept=".json,application/json" class="hidden" @change="importFile" />
  </div>
  <a-collapse v-if="packs.length" v-model:activeKey="expanded">
    <a-collapse-panel v-for="(pack, i) in packs" :key="`${i}`" :header="`${pack.name || t('edge.packName')} @ ${pack.version} · ${t('edge.packRules', { n: pack.rules.length })}`">
      <template #extra>
        <span @click.stop>
          <a-switch :checked="!pack.disabled" size="small" :aria-label="pack.name" @change="(v: boolean) => pack.disabled = v ? undefined : true" />
        </span>
      </template>
      <div class="grid">
        <a-form-item :label="t('edge.packName')"><a-input v-model:value="pack.name" :maxlength="48" :placeholder="t('edge.nameHint')" /></a-form-item>
        <a-form-item :label="t('edge.packVersion')"><span class="version">v{{ pack.version }}</span></a-form-item>
      </div>
      <div class="row">
        <a-space wrap>
          <a-button type="primary" :loading="saving === i" :disabled="!pack.name || !pack.rules.length" @click="publishPack(pack)">{{ t('edge.packSaveVersion') }}</a-button>
          <a-button :disabled="!pack.name" @click="exportPack(pack)">{{ t('edge.packExport') }}</a-button>
          <a-button :disabled="!pack.name" :loading="loadingHistory === pack.name" @click="openHistory(pack)">{{ t('edge.packHistory') }}</a-button>
          <a-popconfirm :title="t('edge.packRemoveConfirm')" @confirm="packs.splice(i, 1); expanded = []">
            <a-button danger type="text">{{ t('common.remove') }}</a-button>
          </a-popconfirm>
        </a-space>
      </div>
      <a-alert v-if="histories[pack.name]" class="history" type="info" show-icon closable @close="histories[pack.name] = []"
        :message="histories[pack.name].length ? t('edge.packHistoryHint') : t('edge.packHistoryEmpty')">
        <template v-if="histories[pack.name].length" #description>
          <a-space wrap>
            <a-button v-for="v in histories[pack.name]" :key="v" size="small" :loading="rollback === pack.name + '@' + v" @click="rollbackPack(pack, v)">v{{ v }} · {{ t('edge.packRollback') }}</a-button>
          </a-space>
        </template>
      </a-alert>
      <div class="row"><strong>{{ t('edge.packRules', { n: pack.rules.length }) }}</strong><a-button @click="addRule(pack)">{{ t('edge.packAddRule') }}</a-button></div>
      <a-collapse v-if="pack.rules.length" ghost>
        <a-collapse-panel v-for="(r, j) in pack.rules" :key="`${j}`" :header="`${r.priority} · ${r.name || t('edge.ruleName')} · ${t('edge.' + r.action)}`">
          <RuleEditor :rule="r" :index="j" :groups="groups" @remove="pack.rules.splice(j, 1)" />
        </a-collapse-panel>
      </a-collapse>
    </a-collapse-panel>
  </a-collapse>
</template>
<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, post } from '../../api'
import { accessRule, download, edgeURL, type Policy, type RulePack } from '../edgeWaf'
import RuleEditor from './RuleEditor.vue'
const { config } = defineProps<{ config: Policy }>()
const { t } = useI18n()
const packs = computed(() => config.packs ?? [])
const expanded = ref<string[]>([])
const saving = ref<number>(), loadingHistory = ref(''), rollback = ref('')
const histories = reactive<Record<string, number[]>>({})
const fileInput = ref<HTMLInputElement>()
const groups = computed(() => Object.keys(config.groups).map(value => ({ value, label: value })))
function ensure() {
  config.packs ??= []
}
function addPack() {
  ensure()
  expanded.value = [...expanded.value, String(packs.value.length)]
  config.packs!.push({ name: '', version: 1, rules: [accessRule({ name: 'rule-1', action: 'log', prefix: '/' })] })
}
function addRule(pack: RulePack) {
  pack.rules.push(accessRule({ priority: 100 + pack.rules.length }))
}
function exportPack(pack: RulePack) {
  download(pack, `${pack.name}-v${pack.version}`)
}
function exportAll() {
  download(packs.value, 'rule-packs')
}
async function publishPack(pack: RulePack) {
  const index = packs.value.indexOf(pack)
  saving.value = index
  try {
    const saved = await post<RulePack>(`${edgeURL}/packs`, { name: pack.name, rules: pack.rules })
    Object.assign(pack, { version: saved.version })
    message.success(t('edge.packSaved', { name: pack.name, version: saved.version }))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('edge.saveFailed'))
  } finally {
    saving.value = undefined
  }
}
async function importFile(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  if (file.size > 4 << 20) return message.error(t('edge.packFileTooLarge'))
  try {
    const parsed = JSON.parse(await file.text())
    const items: RulePack[] = Array.isArray(parsed) ? parsed : [parsed]
    if (!items.length || items.some(p => !p || typeof p.name !== 'string' || !Number.isInteger(p.version) || !Array.isArray(p.rules))) {
      throw new Error('invalid')
    }
    ensure()
    for (const item of items) {
      const saved = await post<RulePack>(`${edgeURL}/packs/import`, item)
      const existing = config.packs!.find(p => p.name === saved.name)
      if (existing) Object.assign(existing, saved)
      else config.packs!.push(saved)
    }
    message.success(t('edge.packImported', { n: items.length }))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('edge.packImportFailed'))
  }
}
async function openHistory(pack: RulePack) {
  loadingHistory.value = pack.name
  try {
    histories[pack.name] = await get<number[]>(`${edgeURL}/packs/${encodeURIComponent(pack.name)}`)
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('edge.saveFailed'))
  } finally {
    loadingHistory.value = ''
  }
}
async function rollbackPack(pack: RulePack, version: number) {
  rollback.value = pack.name + '@' + version
  try {
    const old = await get<RulePack>(`${edgeURL}/packs/${encodeURIComponent(pack.name)}/${version}`)
    const saved = await post<RulePack>(`${edgeURL}/packs`, { name: pack.name, rules: old.rules })
    Object.assign(pack, { version: saved.version, rules: saved.rules })
    histories[pack.name] = []
    message.success(t('edge.packRolledBack', { name: pack.name, version: saved.version, from: version }))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('edge.saveFailed'))
  } finally {
    rollback.value = ''
  }
}
</script>
<style scoped>
.hidden { display: none; }
.history { margin: 8px 0; }
.version { font-weight: 600; }
</style>
