<template>
  <a-card size="small">
    <a-alert v-if="!available" type="warning" show-icon :message="t('apps.docker.unavailable')" style="margin-bottom: 12px" />
    <a-tabs v-model:activeKey="tab">
      <a-tab-pane key="containers" :tab="t('apps.containers.title')">
        <a-table :data-source="containers" :columns="containerCols" size="small" row-key="id" :pagination="false" :scroll="narrow ? { x: 900 } : { x: 900, y: 460 }">
          <template #bodyCell="{ column, record }">
            <template v-if="column.key === 'name'">{{ (record.name || '').replace('/', '') }}</template>
            <template v-else-if="column.key === 'state'">
              <a-tag :color="record.state === 'running' ? 'green' : 'red'">{{ record.status }}</a-tag>
            </template>
            <template v-else-if="column.key === 'ports'">
              <span v-for="p in portLabels(record.ports)" :key="p.key" class="dim">{{ p.label }}</span>
            </template>
            <template v-else-if="column.key === 'action'">
              <a-space>
                <a-button v-if="record.state !== 'running'" size="small" type="primary" ghost @click="act(record, 'start')">{{ t('apps.containers.start') }}</a-button>
                <a-button v-else size="small" @click="act(record, 'stop')">{{ t('apps.containers.stop') }}</a-button>
                <a-button size="small" @click="act(record, 'restart')">{{ t('apps.containers.restart') }}</a-button>
                <a-button size="small" @click="openLogs(record)">{{ t('apps.containers.logs') }}</a-button>
                <a-button size="small" @click="openExec(record)">{{ t('apps.containers.terminal') }}</a-button>
                <a-popconfirm :title="t('apps.docker.removeContainerConfirm')" @confirm="act(record, 'remove')">
                  <a-button size="small" danger>{{ t('common.delete') }}</a-button>
                </a-popconfirm>
              </a-space>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <a-tab-pane key="images" :tab="t('apps.docker.tabs.images')">
        <a-space class="pull-bar" style="margin-bottom: 12px">
          <a-input v-model:value="pullRef" :placeholder="t('apps.docker.pullPlaceholder')" style="width: 300px" />
          <a-button type="primary" @click="doPull">{{ t('apps.docker.pull') }}</a-button>
        </a-space>
        <a-table :data-source="images" :columns="imageCols" size="small" row-key="id" :pagination="false" :scroll="narrow ? { x: 720 } : { x: 720, y: 440 }">
          <template #bodyCell="{ column, record }">
            <template v-if="column.key === 'tags'">
              <a-tag v-for="t in record.tags.slice(0, 3)" :key="t">{{ t }}</a-tag>
            </template>
            <template v-else-if="column.key === 'size'">{{ fmtBytes(record.size) }}</template>
            <template v-else-if="column.key === 'action'">
              <a-popconfirm :title="t('apps.docker.removeImageConfirm')" @confirm="removeImage(record)">
                <a-button size="small" danger>{{ t('common.delete') }}</a-button>
              </a-popconfirm>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <a-tab-pane key="networks" :tab="t('apps.docker.tabs.networks')">
        <a-table :data-source="networks" :columns="netCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 700 }" />
      </a-tab-pane>

      <a-tab-pane key="volumes" :tab="t('apps.docker.tabs.volumes')">
        <a-table :data-source="volumes" :columns="volCols" size="small" row-key="name" :pagination="false" :scroll="{ x: 700 }" />
      </a-tab-pane>
    </a-tabs>

    <!-- 日志 -->
    <a-modal v-model:open="logsOpen" :title="t('apps.logs.title', { name: logsName })" :footer="null" :width="860">
      <pre ref="logsBox" class="docker-log">{{ logsText }}</pre>
    </a-modal>

    <!-- exec 终端 -->
    <a-modal v-model:open="execOpen" :title="t('apps.exec.title', { name: execName })" :footer="null" :width="860" @after-close="closeExec" @cancel="closeExec">
      <div ref="execBox" class="exec-box" :style="{ background: boxBg() }"></div>
      <StatusStrip :stats="execStats" :unavailable="execStatsUnavailable" container />
    </a-modal>

    <!-- 拉取进度 -->
    <a-modal v-model:open="pullOpen" :title="t('apps.docker.pullTitle', { ref: pullRef })" :footer="null" :width="720">
      <pre class="docker-log">{{ pullText }}</pre>
    </a-modal>
  </a-card>
</template>

<script setup lang="ts">
import { onActivated, onDeactivated, onMounted, onUnmounted, computed, ref, nextTick, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { getQuiet, post, del, fmtBytes } from '../api'
import { usePolling } from '../composables/usePolling'
import { fmtDateTime } from '../utils/format'
import { useTermTheme } from '../utils/termTheme'
import { wsMessageToText } from '../utils/wsMessage'
import { dockerPortLabels as portLabels } from '../utils/dockerPorts'
import StatusStrip from '../components/StatusStrip.vue'

const { t } = useI18n()
const { ui, current: termTheme, boxBg } = useTermTheme()
const available = ref(true)
const tab = ref('containers')
const containers = ref<any[]>([])
const images = ref<any[]>([])
const networks = ref<any[]>([])
const volumes = ref<any[]>([])
const pullRef = ref('')
const pullOpen = ref(false)
const pullText = ref('')

const logsOpen = ref(false)
const logsName = ref('')
const logsText = ref('')
let logsWs: WebSocket | null = null

const execOpen = ref(false)
const execName = ref('')
const execBox = ref<HTMLElement | null>(null)
const execStats = ref<any>(null)
const execStatsUnavailable = ref(false)
let execWs: WebSocket | null = null
let execTerm: any = null
let execFit: any = null
let execStatsTimer: any = null

const containerCols = computed(() => [
  { title: t('common.name'), key: 'name', width: 180 },
  { title: t('apps.fields.image'), dataIndex: 'image', key: 'image' },
  { title: t('common.status'), key: 'state', width: 150 },
  { title: t('apps.fields.ports'), key: 'ports' },
  { title: t('common.actions'), key: 'action', width: 330 },
])
const imageCols = computed(() => [
  { title: t('apps.docker.tags'), key: 'tags' },
  { title: t('apps.docker.size'), key: 'size', width: 100 },
  { title: t('apps.docker.created'), dataIndex: 'created', key: 'created', width: 180, customRender: (o: any) => fmtDateTime(o.value) },
  { title: t('common.actions'), key: 'action', width: 80 },
])
const netCols = computed(() => [
  { title: t('common.name'), dataIndex: 'name', key: 'name', width: 180 },
  { title: t('apps.docker.driver'), dataIndex: 'driver', key: 'driver', width: 120 },
  { title: t('apps.docker.scope'), dataIndex: 'scope', key: 'scope', width: 100 },
  { title: 'ID', dataIndex: 'id', key: 'id' },
])
const volCols = computed(() => [
  { title: t('common.name'), dataIndex: 'name', key: 'name', width: 260 },
  { title: t('apps.docker.driver'), dataIndex: 'driver', key: 'driver', width: 120 },
  { title: t('apps.docker.mountpoint'), dataIndex: 'mountpoint', key: 'mountpoint' },
])

// 并发去重：首次切到「Docker 全局」时，onMounted 与 keep-alive 的 onActivated（轮询 resume）
// 会各触发一次 load，不合并就会把 5 个接口各打两遍。
let loadPromise: Promise<void> | null = null
const load = () => {
  if (loadPromise) return loadPromise
  loadPromise = (async () => {
    // info 与四类资源互不依赖：一次并发拉取，首屏耗时 ≈ 最慢一路。
    // 列表走 quiet：Docker 不可用时 10s 轮询每轮都会失败，用 get 会连弹多条错误 toast
    // （原先串行在 info 失败处提前返回，只提示一条）。可用性仍由 info 单独判定。
    const [infoRes, ctrRes, imgRes, netRes, volRes] = await Promise.allSettled([
      getQuiet('/api/docker/info'),
      getQuiet('/api/docker/containers'),
      getQuiet('/api/docker/images'),
      getQuiet('/api/docker/networks'),
      getQuiet('/api/docker/volumes'),
    ])
    available.value = infoRes.status === 'fulfilled' && !!infoRes.value
    if (ctrRes.status === 'fulfilled') containers.value = (ctrRes.value as any[]) || []
    if (imgRes.status === 'fulfilled') images.value = (imgRes.value as any[]) || []
    if (netRes.status === 'fulfilled') networks.value = (netRes.value as any[]) || []
    if (volRes.status === 'fulfilled') volumes.value = (volRes.value as any[]) || []
  })().finally(() => { loadPromise = null })
  return loadPromise
}

const actionDone = (action: string) => {
  const labels: Record<string, string> = {
    start: t('apps.containers.started'),
    stop: t('apps.containers.stopped'),
    restart: t('apps.containers.restarted'),
    remove: t('apps.deleted'),
  }
  return labels[action] || action
}
const act = async (r: any, action: string) => {
  await post(`/api/docker/containers/${r.id}/action`, { action })
  message.success(actionDone(action))
  load()
}

const openLogs = (r: any) => {
  logsName.value = r.name || r.id
  logsText.value = ''
  logsOpen.value = true
  const proto = location.protocol === 'https:' ? 'wss' : 'ws'
  logsWs = new WebSocket(`${proto}://${location.host}/api/ws/docker/logs/${r.id}`)
  logsWs.onmessage = (ev) => {
    wsMessageToText(ev.data).then(txt => {
      logsText.value += txt
      nextTick(() => { if (logsText.value.length > 400000) logsText.value = logsText.value.slice(-300000) })
    })
  }
  logsWs.onclose = () => { logsWs = null }
}

const openExec = async (r: any) => {
  execName.value = r.name || r.id
  execOpen.value = true
  execStats.value = null
  execStatsUnavailable.value = false
  await nextTick()
  const xterm = await import('@xterm/xterm')
  const fitAddon = await import('@xterm/addon-fit')
  execTerm = new xterm.Terminal({ fontSize: 13, cursorBlink: true, theme: termTheme() })
  execFit = new fitAddon.FitAddon()
  execTerm.loadAddon(execFit)
  execTerm.open(execBox.value!)
  execFit.fit()
  const proto = location.protocol === 'https:' ? 'wss' : 'ws'
  execWs = new WebSocket(`${proto}://${location.host}/api/ws/docker/exec/${r.id}`)
  execWs.onopen = () => {
    execTerm.onData((d: string) => execWs?.send(new TextEncoder().encode(d)))
    // 资源条：连上后立即采一帧建立基线，之后每 3s 请求一次
    pullExecStats()
    execStatsTimer = setInterval(pullExecStats, 3000)
  }
  execWs.onmessage = (ev) => {
    // 文本帧是控制消息（stats 等），二进制帧才是 PTY 输出
    if (typeof ev.data === 'string') {
      try {
        const msg = JSON.parse(ev.data)
        if (msg.type === 'stats') {
          execStatsUnavailable.value = !msg.ok
          execStats.value = msg.ok ? msg.stats : null
          return
        }
      } catch { /* 非 JSON 文本按终端输出处理 */ }
      execTerm?.write(ev.data)
      return
    }
    wsMessageToText(ev.data).then(txt => execTerm?.write(txt))
  }
  execWs.onclose = () => {
    if (execStatsTimer) { clearInterval(execStatsTimer); execStatsTimer = null }
    execTerm?.write('\r\n\x1b[31m' + t('apps.exec.sessionEnded') + '\x1b[0m')
  }
  setTimeout(() => execFit?.fit(), 200)
}
// pullExecStats 请求一帧容器资源占用（后端按需现采，无请求即不采样）；后台标签页不发，避免无意义采样
const pullExecStats = () => {
  if (document.hidden) return
  if (execWs && execWs.readyState === 1) execWs.send(JSON.stringify({ type: 'stats' }))
}
watch(() => ui.isDark, () => { if (execTerm) execTerm.options.theme = termTheme() })
const closeExec = () => {
  if (execStatsTimer) { clearInterval(execStatsTimer); execStatsTimer = null }
  execStats.value = null
  execStatsUnavailable.value = false
  execWs?.close(); execWs = null
  execTerm?.dispose(); execTerm = null
}

const doPull = async () => {
  if (!pullRef.value) return
  pullOpen.value = true
  pullText.value = ''
  const proto = location.protocol === 'https:' ? 'wss' : 'ws'
  const ws = new WebSocket(`${proto}://${location.host}/api/ws/docker/pull`)
  ws.onopen = () => ws.send(JSON.stringify({ ref: pullRef.value }))
  ws.onmessage = (ev) => { pullText.value += ev.data + '\n' }
  ws.onclose = () => { load() }
}

const removeImage = async (r: any) => {
  await del(`/api/docker/images/${encodeURIComponent(r.tags?.[0] || r.id)}`)
  message.success(t('apps.deleted'))
  load()
}

onMounted(() => { narrow.value = window.matchMedia('(max-width: 767px)').matches; load() })

// 轮询门控三条件：Docker 标签激活（antd Tabs 的 v-show 切换不触发 activated/deactivated，
// 由父级传 active prop，watch 驱动启停）+ 路由级 keep-alive 激活（切其它页面时传播触发，
// 仅设标记，恢复动作交给 usePolling 内部钩子避免重复 resume 双请求）+ 标签页可见（内部处理）。
const props = defineProps<{ active?: boolean }>()
let routeActive = true
const narrow = ref(false)
onActivated(() => { routeActive = true })
onDeactivated(() => { routeActive = false })
const poll = usePolling(load, 10000, { immediate: false, enabled: () => routeActive && props.active !== false })
watch(() => props.active, (v) => { v !== false ? poll.resume() : poll.stop() })
onUnmounted(() => { poll.stop(); logsWs?.close(); closeExec() })
</script>

<style scoped>
.dim { color: var(--color-slate); font-size: 12px; margin-right: 6px; }
.exec-box { height: 420px; }
.docker-log { max-height: 480px; overflow: auto; padding: 12px; font-size: 12px; white-space: pre-wrap; border-radius: 8px; font-family: ui-monospace, Consolas, monospace; background: var(--surface-card); color: var(--color-ink); border: 1px solid var(--border-card); }
@media (max-width: 767px) {
  /* 日志与容器终端在窄屏按视口取高，避免弹窗被顶出屏幕 */
  .exec-box { height: 58vh; }
  .docker-log { max-height: 58vh; font-size: 11px; }
  /* 镜像拉取输入框独占一行，按钮不再被挤到屏幕外 */
  .pull-bar { display: flex; flex-wrap: wrap; gap: 8px; }
}
</style>
