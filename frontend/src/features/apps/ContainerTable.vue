<script setup lang="ts">
import { computed, ref, shallowRef } from 'vue'
import { useI18n } from 'vue-i18n'
import { message, Modal } from 'ant-design-vue'
import { appApi, type Container, type ContainerAction } from '../../api/resources'
import ResourceTable from '../../shared/ui/ResourceTable.vue'
import RowActions from '../../shared/ui/RowActions.vue'
import StatusBadge from '../../shared/ui/StatusBadge.vue'
import { dockerPortLabels } from '../../utils/dockerPorts'
import ContainerSession from './ContainerSession.vue'

const props = defineProps<{ rows: Container[]; active: boolean; empty?: string; allowRemove?: boolean }>()
const emit = defineEmits<{ changed: [] }>()
const { t } = useI18n()
const columns = computed(() => [
  { key: 'name', title: t('common.name') },
  { key: 'state', title: t('common.status') },
  { key: 'ports', title: t('apps.fields.ports') },
])
const session = shallowRef<{ mode: 'logs' | 'exec'; container: Container }>()
const pending = ref(new Set<string>())
const done = {
  start: 'apps.containers.started', stop: 'apps.containers.stopped',
  restart: 'apps.containers.restarted', remove: 'apps.deleted',
}
async function act(id: string, action: ContainerAction) {
  if (pending.value.has(id)) return
  pending.value.add(id)
  try {
    // Docker 命令失败也会返回 HTTP 200，必须按业务结果提示。
    const result = await appApi.action(id, action)
    if (!result?.ok) { message.error(result?.error || t('errors.operationFailed')); return }
    message.success(t(done[action]))
    emit('changed')
  } catch { /* 请求错误已由拦截器提示 */ }
  finally { pending.value.delete(id) }
}
function confirmRemove({ id, name }: Container) {
  if (!props.allowRemove) return
  Modal.confirm({
    title: t('apps.docker.removeContainerConfirm'), content: name || id,
    okText: t('common.delete'), okType: 'danger', cancelText: t('common.cancel'),
    onOk: () => act(id, 'remove'),
  })
}
</script>

<template>
  <ResourceTable :title="t('apps.containers.title')" :columns="columns" :rows="rows" :empty="empty">
    <template #name="{ row }">
      {{ row.name?.replace(/^\//, '') || row.id }}
      <div class="image" :title="t('apps.fields.image')">{{ row.image }}</div>
    </template>
    <template #state="{ row }">
      <StatusBadge :tone="row.state === 'running' ? 'ok' : 'critical'">{{ row.status || row.state }}</StatusBadge>
    </template>
    <template #ports="{ row }">
      <div v-for="port in dockerPortLabels(row.ports)" :key="port.key" class="port">{{ port.label }}</div>
      <span v-if="!row.ports?.length">—</span>
    </template>
    <template #actions="{ row }">
      <RowActions class="container-actions">
        <a-button size="small" @click="session = { mode: 'logs', container: row }">{{ t('apps.containers.logs') }}</a-button>
        <a-button size="small" @click="session = { mode: 'exec', container: row }">{{ t('apps.containers.terminal') }}</a-button>
        <template #more>
          <a-menu-item v-if="row.state === 'running'" key="stop" :disabled="pending.has(row.id)" @click="act(row.id, 'stop')">{{ t('apps.containers.stop') }}</a-menu-item>
          <a-menu-item v-else key="start" :disabled="pending.has(row.id)" @click="act(row.id, 'start')">{{ t('apps.containers.start') }}</a-menu-item>
          <a-menu-item key="restart" :disabled="pending.has(row.id)" @click="act(row.id, 'restart')">{{ t('apps.containers.restart') }}</a-menu-item>
          <a-menu-divider v-if="allowRemove" />
          <a-menu-item v-if="allowRemove" key="remove" danger :disabled="pending.has(row.id)" @click="confirmRemove(row)">{{ t('common.delete') }}</a-menu-item>
        </template>
      </RowActions>
    </template>
  </ResourceTable>
  <ContainerSession v-if="session" v-bind="session" :active="active" @close="session = undefined" />
</template>

<style scoped>
.image, .port { color: var(--color-slate); font-size: 12px; font-weight: 400; }
.port { font-family: var(--font-mono); }
:deep(.status-badge) { white-space: normal; overflow-wrap: anywhere; }
</style>
