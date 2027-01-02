<template>
  <div class="site-policy">
    <div class="site-toolbar">
      <div class="search-field">
        <label class="search-label" :for="searchId">{{ t('edge.searchSite') }}</label>
        <a-input :id="searchId" v-model:value="query" allow-clear size="small" class="site-search" :placeholder="t('edge.searchSite')" />
      </div>
      <a-checkbox v-model:checked="onlyCustom">{{ t('edge.onlyCustom') }}</a-checkbox>
      <span class="site-matched">{{ t('edge.siteMatched', { n: filtered.length, total: domainNames.length }) }}</span>
    </div>
    <div class="site-table">
      <div v-if="filtered.length" class="site-row site-head">
        <span>{{ t('edge.site') }}</span>
        <span>{{ t('edge.colSource') }}</span>
        <span>{{ t('edge.colMode') }}</span>
        <span class="col-op">{{ t('edge.colActions') }}</span>
      </div>
      <div v-for="d in filtered" :key="d.value" class="site-row" :class="{ active: selectedSite === d.value }">
        <a-tooltip :title="d.value" placement="top"><div class="site-domain">{{ d.label }}</div></a-tooltip>
        <div>
          <a-tag :color="isCustom(d.value) ? 'blue' : 'default'">{{ t(isCustom(d.value) ? 'edge.customPolicyTag' : 'edge.followGlobal') }}</a-tag>
        </div>
        <div><a-tag :color="modeColor(d.value)">{{ modeText(d.value) }}</a-tag></div>
        <div class="site-ops">
          <template v-if="!isCustom(d.value)">
            <a-button size="small" type="link" :aria-label="`${t('edge.customizeShort')} · ${d.value}`" @click="customize(d.value)">{{ t('edge.customizeShort') }}</a-button>
            <a-button size="small" type="link" class="muted-link" :aria-label="`${t('edge.viewShort')} · ${d.value}`" @click="emit('edit', d.value)">{{ t('edge.viewShort') }}</a-button>
          </template>
          <template v-else>
            <a-button size="small" type="link" :aria-label="`${t('edge.editShort')} · ${d.value}`" @click="emit('edit', d.value)">{{ t('edge.editShort') }}</a-button>
            <a-button size="small" type="link" :aria-label="`${t('edge.inheritShort')} · ${d.value}`" @click="inheritSitePolicy(config, d.value)">{{ t('edge.inheritShort') }}</a-button>
          </template>
        </div>
      </div>
      <a-empty v-if="!filtered.length" :description="t('common.empty')" :image-style="{ height: '48px' }" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import { effectiveSiteProfile, ensureSiteProfile, inheritSitePolicy, siteHasCustomPolicy, type Policy } from '../edgeWaf'

const props = defineProps<{ config: Policy; selectedSite?: string }>()
const emit = defineEmits<{ edit: [site: string] }>()
const { t } = useI18n()
const { domainNames } = useEdgeWaf()
const query = ref(''), onlyCustom = ref(false)
const searchId = `site-search-${useId()}`
const filtered = computed(() => {
  const needle = query.value.trim().toLowerCase()
  return domainNames.value.filter(d =>
    (!needle || d.value.toLowerCase().includes(needle)) &&
    (!onlyCustom.value || isCustom(d.value)),
  )
})

function isCustom(site: string) { return siteHasCustomPolicy(props.config, site) }
function modeOf(site: string) { return effectiveSiteProfile(props.config, site).mode }
function modeText(site: string) {
  const m = modeOf(site)
  return m === 'block' ? t('edge.block') : m === 'observe' ? t('edge.observe') : t('edge.off')
}
function modeColor(site: string) {
  const m = modeOf(site)
  return m === 'block' ? 'red' : m === 'observe' ? 'orange' : 'default'
}
function customize(site: string) {
  ensureSiteProfile(props.config, site)
  emit('edit', site)
}
</script>

<style scoped>
.site-policy { min-width: 0; }
.site-toolbar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-bottom: 8px; }
.search-field { display: flex; align-items: center; flex: 1 1 260px; min-width: 0; gap: 8px; }
.search-label { flex-shrink: 0; font-size: 12px; color: var(--color-ink); }
.site-search { flex: 1 1 160px; min-width: 0; }
.site-matched { margin-left: auto; font-size: 12px; color: var(--color-slate); white-space: nowrap; }
.site-table { display: grid; gap: 2px; max-height: 360px; overflow-y: auto; }
.site-row { display: grid; grid-template-columns: minmax(0, 1.6fr) auto auto minmax(120px, auto); align-items: center; gap: 8px 16px; padding: 9px 6px; border-bottom: 1px solid var(--border-card); font-size: 12px; }
.site-row:last-child { border-bottom: 0; }
.site-row.active { background: rgba(59, 130, 246, 0.08); border-radius: var(--radius-cards); }
.site-head { position: sticky; top: 0; z-index: 1; background: var(--waf-card-bg, var(--surface-card)); color: var(--color-slate); font-weight: 500; padding-top: 0; }
.site-domain { font-weight: 500; color: var(--color-ink); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.site-ops { display: flex; align-items: center; justify-content: flex-end; flex-wrap: wrap; gap: 2px; }
.site-ops :deep(.ant-btn) { padding-inline: 6px; }
.muted-link { color: var(--color-slate) !important; }
@media (max-width: 640px) {
  .site-row.site-head { display: none; }
  .site-row { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 8px; }
  .site-domain { flex: 1 1 120px; min-width: 0; }
  .site-row > div:not(.site-domain):not(.site-ops) { flex: 0 0 auto; }
  .site-ops { flex: 1 1 100%; justify-content: flex-start; }
}
</style>
