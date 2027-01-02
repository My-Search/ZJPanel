<template>
  <a-form layout="vertical" class="profile-core-form" :disabled="disabled">
    <a-form-item class="mode-form-item">
      <template #label>{{ t('edge.mode') }}<HelpTip :text="t('edge.modeRelationHint')" :width="360" /></template>
      <ProfileModeSelector :profile="profile" :disabled="disabled" />
    </a-form-item>
    <div class="form-grid cols-3">
      <a-form-item :label="t('edge.bodyLimitMode')">
        <a-select v-model:value="bodyLimitMode" :options="options(['off', 'observe', 'block'])" />
      </a-form-item>
      <a-form-item :label="t('edge.timeoutMode')">
        <a-select v-model:value="timeoutMode" :options="options(['off', 'observe', 'block'])" />
      </a-form-item>
      <a-form-item>
        <template #label>{{ t('edge.bodyLimit') }}<HelpTip :text="t('edge.bodyLimitHint')" :width="360" /></template>
        <a-input-number v-model:value="profile.bodyKB" :min="1" :max="16384" :precision="0" />
      </a-form-item>
      <a-form-item>
        <template #label>{{ t('edge.parseMode') }}<HelpTip :text="t('edge.parseHint')" :width="360" /></template>
        <a-select v-model:value="profile.parseMode" :options="options(['off', 'observe', 'block'])" />
      </a-form-item>
      <a-form-item>
        <template #label>{{ t('edge.inspection') }}<HelpTip :text="t('edge.inspectionHint')" :width="360" /></template>
        <a-select v-model:value="profile.inspection" :options="options(['off', 'observe', 'block'])" />
      </a-form-item>
    </div>

    <div class="cc-block">
      <div class="block-head">
        <span class="block-title">{{ t('edge.cc') }}<HelpTip :text="t('edge.rateHint')" :width="360" /></span>
        <a-tag :color="ccOn ? 'green' : 'default'">{{ ccOn ? t('waf.pipeline.on') : t('waf.pipeline.off') }}</a-tag>
      </div>
      <div class="form-grid cols-3">
        <a-form-item :label="t('edge.rate')"><a-input-number v-model:value="profile.rate" :min="0" :max="100000" /></a-form-item>
        <a-form-item :label="t('edge.burst')"><a-input-number v-model:value="profile.burst" :min="0" :max="100000" /></a-form-item>
        <a-form-item :label="t('edge.onLimit')">
          <a-select v-model:value="profile.onLimit" :options="options(['log', 'limit', 'challenge', 'captcha', 'ban'])" />
        </a-form-item>
      </div>
    </div>
  </a-form>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import type { DispositionMode, Profile } from '../edgeWaf'
import HelpTip from '../../shared/ui/HelpTip.vue'
import ProfileModeSelector from './ProfileModeSelector.vue'

const props = withDefaults(defineProps<{ profile: Profile; disabled?: boolean }>(), { disabled: false })
const { t } = useI18n()
const { options } = useEdgeWaf()

const bodyLimitMode = computed({
  get: () => props.profile.bodyLimitMode || 'off',
  set: (value: DispositionMode) => { props.profile.bodyLimitMode = value },
})
// 超时处置与 failOpen 必须保持一致：选择拦截就等于关闭失败放行。
const timeoutMode = computed({
  get: () => props.profile.timeoutMode || 'off',
  set: (value: DispositionMode) => {
    props.profile.timeoutMode = value
    props.profile.failOpen = value !== 'block'
  },
})
const ccOn = computed(() => {
  const p = props.profile
  return ((p.rate || p.scopeRate || p.maxPerIP || p.maxConcurrent) || 0) > 0
})
</script>

<style scoped>
.profile-core-form { display: grid; gap: 0; }
.form-grid { display: grid; gap: 0 14px; }
.form-grid.cols-3 { grid-template-columns: repeat(3, minmax(0, 1fr)); }
.profile-core-form :deep(.ant-input-number), .profile-core-form :deep(.ant-select) { width: 100%; }
.profile-core-form :deep(.ant-form-item) { margin-bottom: 12px; }
.profile-core-form :deep(.ant-form-item-label) { white-space: normal; }
.cc-block { border-top: 1px solid var(--border-card); margin-top: 2px; padding-top: 12px; }
.block-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; min-height: 24px; margin-bottom: 8px; }
.block-title { display: inline-flex; align-items: center; gap: 2px; font-size: 13px; font-weight: 600; color: var(--color-ink); }
@media (max-width: 991px) {
  .form-grid.cols-3 { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@media (max-width: 575px) {
  .form-grid.cols-3 { grid-template-columns: minmax(0, 1fr); }
}
</style>
