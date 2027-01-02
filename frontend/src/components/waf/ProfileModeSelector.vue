<template>
  <div class="mode-group" role="radiogroup" :aria-label="t('edge.mode')">
    <label
      v-for="item in cards"
      :key="item.value"
      class="mode-card"
      :class="[`tone-${item.tone}`, { checked: profile.mode === item.value, disabled }]"
    >
      <input
        v-model="profile.mode"
        class="mode-radio"
        type="radio"
        :name="groupName"
        :value="item.value"
        :disabled="disabled"
      />
      <span class="mode-status-dot" aria-hidden="true"></span>
      <span class="mode-body">
        <strong class="mode-name">{{ item.title }}</strong>
        <span class="mode-desc">{{ item.desc }}</span>
      </span>
    </label>
  </div>
</template>

<script setup lang="ts">
import { computed, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Profile } from '../edgeWaf'

const props = withDefaults(defineProps<{ profile: Profile; disabled?: boolean }>(), { disabled: false })
const { t } = useI18n()
const groupName = `edge-mode-${useId()}`

const cards = computed(() => [
  { value: 'off' as const, tone: 'off', title: t('edge.off'), desc: t('edge.modeOffDesc') },
  { value: 'observe' as const, tone: 'observe', title: t('edge.observe'), desc: t('edge.modeObserveDesc') },
  { value: 'block' as const, tone: 'block', title: t('edge.block'), desc: t('edge.modeBlockDesc') },
])
</script>

<style scoped>
.mode-group { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
.mode-card {
  position: relative; display: flex; align-items: flex-start; gap: 8px; min-width: 0;
  padding: 10px 12px; border: 1px solid var(--border-card); border-radius: var(--radius-cards);
  background: transparent; cursor: pointer;
  transition: border-color var(--motion-fast), background-color var(--motion-fast);
}
.mode-card:hover:not(.disabled) { border-color: var(--color-action-blue); }
.mode-card.checked { border-color: var(--color-action-blue); background: var(--bg-selected); }
.mode-card.disabled { opacity: 0.6; cursor: not-allowed; }
.mode-radio { position: absolute; width: 1px; height: 1px; margin: 0; opacity: 0; }
.mode-card:has(.mode-radio:focus-visible) { outline: 2px solid var(--color-action-blue); outline-offset: 2px; }
.mode-status-dot { flex-shrink: 0; width: 8px; height: 8px; margin-top: 5px; border-radius: 50%; background: #94a3b8; }
.mode-card.tone-observe .mode-status-dot { background: #f59e0b; }
.mode-card.tone-block .mode-status-dot { background: #ef4444; }
.mode-body { display: grid; gap: 3px; min-width: 0; }
.mode-name { font-size: 13px; font-weight: 600; line-height: 1.4; color: var(--color-ink); }
.mode-desc { font-size: 12px; line-height: 1.45; color: var(--color-slate); }
.mode-card.checked .mode-desc { color: var(--color-ink); }
@media (max-width: 575px) {
  .mode-group { grid-template-columns: minmax(0, 1fr); gap: 8px; }
  .mode-card { align-items: center; padding: 8px 10px; }
  .mode-status-dot { margin-top: 0; }
  .mode-body { display: flex; flex-wrap: wrap; align-items: baseline; gap: 4px 10px; }
}
</style>
