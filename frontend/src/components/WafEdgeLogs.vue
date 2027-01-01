<template>
  <a-spin :spinning="busy">
    <a-result v-if="!view || !draft" status="info" :title="t('edge.unavailable')">
      <template #extra><a-button @click="load">{{ t('common.refresh') }}</a-button></template>
    </a-result>
    <a-card v-else size="small" :title="t('edge.events')">
      <template #extra>
        <a-radio-group v-model:value="eventFilter" size="small" button-style="solid">
          <a-radio-button value="all">{{ t('edge.eventAll') }}</a-radio-button>
          <a-radio-button value="reviews">{{ t('edge.reviewOnly') }}</a-radio-button>
        </a-radio-group>
      </template>
      <template v-if="props.active">
        <a-alert v-if="conflict || saveFailed" type="error" show-icon :message="t(conflict ? 'edge.stale' : 'edge.saveFailed')" />
        <a-alert v-else-if="saving || dirty" type="info" show-icon :message="t('edge.saving')" />
      </template>
      <WafEvents :domains="domains" :only-reviews="eventFilter === 'reviews'" @exception="addException" />
    </a-card>
  </a-spin>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useEdgeWaf } from '../composables/useEdgeWaf'
import WafEvents from './WafEvents.vue'

const { t } = useI18n()
const props = defineProps<{ active: boolean }>()
const { busy, view, draft, domains, load, ensureLoaded, addException, conflict, saving, saveFailed, dirty } = useEdgeWaf()
const eventFilter = ref<'all' | 'reviews'>('all')

watch(() => props.active, on => {
  if (on) void ensureLoaded()
}, { immediate: true })
</script>
