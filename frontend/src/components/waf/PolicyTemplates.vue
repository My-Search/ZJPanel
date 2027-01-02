<template>
  <a-card size="small" class="spread-card template-library-card">
    <template #title>
      <span class="title-with-help">{{ t('edge.templateLibraryTitle') }}<HelpTip :text="t('edge.templateLibrary')" :width="380" /></span>
    </template>
    <template #extra>
      <a-tag>{{ t('edge.templateCount', { n: templateCount }) }}</a-tag>
    </template>
    <ProfileSettings v-if="draft" v-model:name="selectedTemplate" :config="draft" @use-default="confirmGlobal" />
  </a-card>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Modal } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../../composables/useEdgeWaf'
import ProfileSettings from './ProfileSettings.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'

const { t } = useI18n()
const { draft } = useEdgeWaf()
const selectedTemplate = ref(draft.value?.default || '')
const templateCount = computed(() => Object.keys(draft.value?.profiles || {}).length)

watch(() => draft.value?.default, (name) => {
  if (name) selectedTemplate.value = name
}, { immediate: true })

function confirmGlobal(name: string) {
  const c = draft.value
  const profile = c?.profiles[name]
  if (!c || !profile) return
  Modal.confirm({
    title: t('edge.useDefault'),
    content: [
      t('edge.profileSwitch', { from: c.default, to: name }),
      t('edge.sensitiveChange', { inspection: t('edge.' + profile.inspection), timeout: t('edge.' + (profile.timeoutMode || 'off')) }),
    ].join(' '),
    onOk: () => {
      if (draft.value?.profiles[name]) draft.value.default = name
      selectedTemplate.value = name
    },
  })
}
</script>

<style scoped>
.template-library-card { min-width: 0; }
.template-library-card :deep(.ant-card-body) { padding-top: 12px; }
.title-with-help { display: inline-flex; align-items: center; gap: 2px; }
.template-library-card :deep(.ant-card-extra .ant-tag) { margin-inline-end: 0; font-size: 11px; }
</style>
