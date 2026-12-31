<template>
  <div class="docker-page">
    <a-alert v-if="info.phase === 'error' || info.phase === 'stale'" type="warning" show-icon :message="t('apps.docker.unavailable')" />
    <a-tabs v-model:activeKey="tab">
      <a-tab-pane key="containers" :tab="t('apps.containers.title')">
        <DataState v-if="containers.phase !== 'empty'" :phase="containers.phase" retry @retry="containers.refresh" />
        <ContainerTable v-if="containers.data" :rows="containers.data" :active="active && tab === 'containers'" allow-remove @changed="containers.reload" />
      </a-tab-pane>

      <a-tab-pane key="images" :tab="t('apps.docker.tabs.images')">
        <div class="pull-bar">
          <a-input v-model:value="pullRef" :placeholder="t('apps.docker.pullPlaceholder')" />
          <a-button type="primary" @click="doPull">{{ t('apps.docker.pull') }}</a-button>
        </div>
        <DataState v-if="images.phase !== 'empty'" :phase="images.phase" retry @retry="images.refresh" />
        <a-table v-if="images.data" :data-source="images.data" :columns="imageCols" size="small" row-key="id" :pagination="false">
          <template #bodyCell="{ column, record }">
            <template v-if="column.key === 'tags'">
              <a-tag v-for="tag in record.tags?.slice(0, 3)" :key="tag">{{ tag }}</a-tag>
              <span v-if="!record.tags?.length">{{ record.shortId || record.id }}</span>
            </template>
            <template v-else-if="column.key === 'size'">{{ fmtBytes(record.size) }}</template>
            <template v-else-if="column.key === 'created'">{{ fmtDateTime(record.created) }}</template>
            <template v-else-if="column.key === 'action'">
              <a-popconfirm :title="t('apps.docker.removeImageConfirm')" @confirm="removeImage(record)">
                <a-button size="small" danger>{{ t('common.delete') }}</a-button>
              </a-popconfirm>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <a-tab-pane key="networks" :tab="t('apps.docker.tabs.networks')">
        <DataState v-if="networks.phase !== 'empty'" :phase="networks.phase" retry @retry="networks.refresh" />
        <a-table v-if="networks.data" :data-source="networks.data" :columns="netCols" size="small" row-key="id" :pagination="false" />
      </a-tab-pane>

      <a-tab-pane key="volumes" :tab="t('apps.docker.tabs.volumes')">
        <DataState v-if="volumes.phase !== 'empty'" :phase="volumes.phase" retry @retry="volumes.refresh" />
        <a-table v-if="volumes.data" :data-source="volumes.data" :columns="volCols" size="small" row-key="name" :pagination="false" />
      </a-tab-pane>
    </a-tabs>

    <a-modal v-model:open="pullOpen" :title="t('apps.docker.pullTitle', { ref: pullRef })" :footer="null" :width="720">
      <pre class="docker-log">{{ pullText }}</pre>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { del } from '../api'
import { appApi, type DockerImage } from '../api/resources'
import { useResource } from '../composables/useResource'
import ContainerTable from '../features/apps/ContainerTable.vue'
import DataState from '../shared/ui/DataState.vue'
import { fmtBytes, fmtDateTime } from '../utils/format'

const props = defineProps<{ active: boolean }>()
const { t } = useI18n()
const tab = ref('containers')
// 内外两层 Tabs 都保留已访问的组件，只有正在查看的资源需要定时刷新。
const enabled = (key: string) => () => props.active && tab.value === key
const info = useResource(appApi.info, 10000, () => props.active)
const containers = useResource(() => appApi.containers(true), 10000, enabled('containers'))
const images = useResource(appApi.images, 10000, enabled('images'))
const networks = useResource(appApi.networks, 10000, enabled('networks'))
const volumes = useResource(appApi.volumes, 10000, enabled('volumes'))
const imageCols = computed(() => [
  { title: t('apps.docker.tags'), key: 'tags' },
  { title: t('apps.docker.size'), key: 'size' },
  { title: t('apps.docker.created'), key: 'created' },
  { title: t('common.actions'), key: 'action', width: 80 },
])
const netCols = computed(() => [
  { title: t('common.name'), dataIndex: 'name' },
  { title: t('apps.docker.driver'), dataIndex: 'driver' },
  { title: t('apps.docker.scope'), dataIndex: 'scope' },
  { title: 'ID', dataIndex: 'id' },
])
const volCols = computed(() => [
  { title: t('common.name'), dataIndex: 'name' },
  { title: t('apps.docker.driver'), dataIndex: 'driver' },
  { title: t('apps.docker.mountpoint'), dataIndex: 'mountpoint' },
])

const pullRef = ref('')
const pullOpen = ref(false)
const pullText = ref('')
function doPull() {
  const image = pullRef.value
  if (!image) return
  pullOpen.value = true
  pullText.value = ''
  const proto = location.protocol === 'https:' ? 'wss' : 'ws'
  const ws = new WebSocket(`${proto}://${location.host}/api/ws/docker/pull`)
  ws.onopen = () => ws.send(JSON.stringify({ ref: image }))
  ws.onmessage = ev => { pullText.value += ev.data + '\n' }
  ws.onclose = () => { if (props.active && tab.value === 'images') void images.reload() }
}

async function removeImage(image: DockerImage) {
  await del(`/api/docker/images/${encodeURIComponent(image.tags?.[0] || image.id)}`)
  message.success(t('apps.deleted'))
  await images.reload()
}
</script>

<style scoped>
.pull-bar { display: flex; align-items: center; gap: var(--row-gap); max-width: 400px; margin-bottom: 12px; }
.pull-bar .ant-input { min-width: 0; }
.docker-page :deep(.ant-table-cell) { overflow-wrap: anywhere; }
.docker-page :deep(.ant-table-cell .ant-tag) { white-space: normal; overflow-wrap: anywhere; }
.docker-log { max-height: min(480px, 58vh); overflow: auto; padding: 12px; font: 12px/1.55 var(--font-mono); white-space: pre-wrap; overflow-wrap: anywhere; border-radius: var(--radius-inputs); background: var(--surface-card); color: var(--color-ink); border: 1px solid var(--border-card); }
</style>
