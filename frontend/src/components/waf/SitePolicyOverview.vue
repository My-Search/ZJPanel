<template>
  <div class="site-table">
    <div v-if="domainNames.length" class="site-row site-head">
      <span>{{ t('edge.site') }}</span>
      <span>{{ t('edge.colSource') }}</span>
      <span>{{ t('edge.colMode') }}</span>
      <span class="col-op">{{ t('edge.colActions') }}</span>
    </div>
    <div v-for="d in domainNames" :key="d.value" class="site-row" :class="{ active: selectedSite === d.value }">
      <div class="site-domain" :title="d.value">{{ d.label }}</div>
      <div>
        <a-tag :color="isCustom(d.value) ? 'blue' : 'default'">{{ t(isCustom(d.value) ? 'edge.customPolicyTag' : 'edge.followGlobal') }}</a-tag>
      </div>
      <div><a-tag :color="modeColor(d.value)">{{ modeText(d.value) }}</a-tag></div>
      <div class="site-ops">
        <template v-if="!isCustom(d.value)">
          <a-button size="small" type="link" @click="customize(d.value)">{{ t('edge.customizeShort') }}</a-button>
          <a-button size="small" type="link" class="muted-link" @click="emit('edit', d.value)">{{ t('edge.viewShort') }}</a-button>
        </template>
        <template v-else>
          <a-button size="small" type="link" @click="emit('edit', d.value)">{{ t('edge.editShort') }}</a-button>
          <a-button size="small" type="link" @click="inheritSitePolicy(config, d.value)">{{ t('edge.inheritShort') }}</a-button>
        </template>
      </div>
    </div>
    <a-empty v-if="!domainNames.length" :description="t('common.empty')" :image-style="{ height: '48px' }" />
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import { effectiveSiteProfile, ensureSiteProfile, inheritSitePolicy, siteHasCustomPolicy, type Policy } from '../edgeWaf'

const props = defineProps<{ config: Policy; selectedSite?: string }>()
const emit = defineEmits<{ edit: [site: string] }>()
const { t } = useI18n()
const { domainNames } = useEdgeWaf()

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
.site-table { display: grid; gap: 2px; }
.site-row { display: grid; grid-template-columns: minmax(0, 1.6fr) auto auto minmax(120px, auto); align-items: center; gap: 8px 16px; padding: 9px 6px; border-bottom: 1px solid var(--border-card); font-size: 12px; }
.site-row:last-child { border-bottom: 0; }
.site-row.active { background: rgba(59, 130, 246, 0.08); border-radius: var(--radius-cards); }
.site-head { color: var(--color-slate); font-weight: 500; padding-top: 0; }
.site-domain { font-weight: 500; color: var(--color-ink); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.site-ops { display: flex; align-items: center; justify-content: flex-end; flex-wrap: wrap; gap: 2px; }
.site-ops :deep(.ant-btn) { padding-inline: 6px; }
.muted-link { color: var(--color-slate) !important; }
@media (max-width: 640px) {
  .site-head { display: none; }
  .site-row { grid-template-columns: minmax(0, 1fr) auto; gap: 6px 10px; }
  .site-ops { grid-column: 1 / -1; justify-content: flex-start; }
}
</style>
