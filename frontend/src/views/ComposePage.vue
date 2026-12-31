<template>
  <a-card :title="t('apps.composeList.title')" size="small">
    <template #extra>
      <a-button type="primary" @click="scan">{{ t('apps.composeList.scan') }}</a-button>
    </template>

    <a-table :data-source="projects" :columns="cols" size="small" row-key="dir" :pagination="false" :scroll="{ x: 900 }">
      <template #bodyCell="{ column, record }">
        <template v-if="column.key === 'services'">
          <a-tag v-for="s in record.services" :key="s.name" color="blue" style="margin-bottom: 4px">
            {{ s.name }}{{ s.ports?.length ? ' · ' + s.ports.join(', ') : '' }}
          </a-tag>
        </template>
        <template v-else-if="column.key === 'status'">
          <a-tag v-if="!record.exists" color="red">{{ t('apps.composeList.dirGone') }}</a-tag>
          <a-tag v-else-if="record.imported" color="green">{{ t('apps.composeList.imported', { n: record.siteId }) }}</a-tag>
          <a-tag v-else color="orange">{{ t('apps.composeList.notImported') }}</a-tag>
        </template>
        <template v-else-if="column.key === 'action'">
          <a-space>
            <a-button v-if="!record.imported && record.exists" size="small" type="primary" @click="openImport(record)">{{ t('apps.composeList.importAsSite') }}</a-button>
            <a-button size="small" :disabled="!record.exists" @click="action(record, 'up')">up</a-button>
            <a-button size="small" :disabled="!record.exists" @click="action(record, 'down')">down</a-button>
            <a-button size="small" :disabled="!record.exists" @click="action(record, 'restart')">restart</a-button>
            <a-button size="small" :disabled="!record.id" @click="refresh(record)">{{ t('apps.composeList.refreshParsing') }}</a-button>
          </a-space>
        </template>
      </template>
    </a-table>

    <a-modal v-model:open="importOpen" :title="t('apps.composeList.importAsSite')" @ok="doImport">
      <a-form layout="vertical">
        <a-form-item :label="t('apps.composeList.projectDir')"><a-input :value="importForm.dir" disabled /></a-form-item>
        <a-form-item :label="t('apps.fields.service')">
          <a-select v-model:value="importForm.service" :options="serviceOptions" :placeholder="t('apps.composeList.selectService')" />
        </a-form-item>
        <a-form-item :label="t('apps.composeList.portLabel')">
          <a-select v-model:value="importForm.port" :options="portOptions" :placeholder="t('apps.composeList.portPlaceholder')" />
        </a-form-item>
        <a-form-item :label="t('apps.fields.siteDomain')"><a-input v-model:value="importForm.domain" placeholder="app.example.com" /></a-form-item>
        <a-form-item label="HTTPS"><a-switch v-model:checked="importForm.ssl" /></a-form-item>
      </a-form>
    </a-modal>

    <a-modal v-model:open="outOpen" :title="outTitle" :footer="null" :width="720">
      <pre class="compose-log">{{ outContent || t('apps.job.noOutput') }}</pre>
    </a-modal>
  </a-card>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, getQuiet, post } from '../api'

const { t } = useI18n()
const projects = ref<any[]>([])
const importOpen = ref(false)
const importForm = ref<any>({})
const outOpen = ref(false)
const outTitle = ref('')
const outContent = ref('')

const cols = computed(() => [
  { title: t('apps.composeList.colProject'), dataIndex: 'name', key: 'name', width: 140 },
  { title: t('apps.fields.dir'), dataIndex: 'dir', key: 'dir' },
  { title: t('apps.composeList.servicesPorts'), key: 'services' },
  { title: t('common.status'), key: 'status', width: 130 },
  { title: t('common.actions'), key: 'action', width: 360 },
])

const serviceOptions = computed(() => (importForm.value.raw?.services || []).map((s: any) => ({ label: s.name, value: s.name })))
const portOptions = computed(() => {
  const ports: string[] = []
  for (const s of importForm.value.raw?.services || []) for (const p of s.ports || []) ports.push(p)
  return [...new Set(ports)].map(p => ({ label: p, value: p }))
})

const scan = async () => {
  projects.value = await get('/api/compose/scan')
  message.success(t('apps.composeList.scanned', { n: projects.value.length }))
}
const openImport = (r: any) => {
  importForm.value = { dir: r.dir, raw: r, service: r.services?.[0]?.name, port: r.services?.[0]?.ports?.[0]?.split(':')[0], domain: '', ssl: false }
  importOpen.value = true
}
const doImport = async () => {
  await post('/api/compose/import', {
    dir: importForm.value.dir, service: importForm.value.service,
    port: importForm.value.port, domain: importForm.value.domain, ssl: importForm.value.ssl,
  })
  message.success(t('apps.composeList.importedToast'))
  importOpen.value = false
  scan()
}
const action = async (r: any, act: string) => {
  outTitle.value = `${r.name} · ${act}`
  outOpen.value = true
  outContent.value = ''
  try {
    await post(`/api/compose/${r.id}/action`, { action: act })
  } catch {
    outOpen.value = false // 启动失败（拦截器已提示）
    return
  }
  // 操作已转为后台任务：轮询快照直至终态（实时流式视图在应用页）
  let since = 0
  for (;;) {
    // 1s 轮询兜底：后台自动请求，失败静默退出循环（不再弹全局 toast）
    let res: any
    try { res = await getQuiet(`/api/compose/${r.id}/job`, { since }) } catch { break }
    const job = res?.job
    if (!res?.found || !job) break
    for (const line of job.lines || []) outContent.value += line + '\n'
    since = job.total ?? since
    if (job.status && job.status !== 'running') {
      if (job.status === 'error') outContent.value += t('apps.job.errorLine', { error: job.error || t('common.unknown') })
      scan()
      break
    }
    await new Promise(resolve => setTimeout(resolve, 1000))
  }
}
const refresh = async (r: any) => {
  const res = await post<{ error?: string; message?: string }>(`/api/compose/${r.id}/refresh`, {})
  if (res.error) message.error(res.error)
  else message.success(res.message || t('apps.composeList.refreshed'))
  scan()
}

onMounted(scan)
</script>

<style scoped>
.compose-log { max-height: 400px; overflow: auto; padding: 12px; font-size: 12px; white-space: pre-wrap; border-radius: 8px; font-family: ui-monospace, Consolas, monospace; background: var(--surface-card); color: var(--color-ink); border: 1px solid var(--border-card); }
@media (max-width: 767px) {
  /* 窄屏输出窗口降低高度，弹窗正文自己滚动 */
  .compose-log { max-height: 52vh; font-size: 11px; }
}
</style>
