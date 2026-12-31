<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Terminal } from '@xterm/xterm'
import { message } from 'ant-design-vue'
import { appApi, type Container } from '../../api/resources'
import StatusStrip from '../../components/StatusStrip.vue'
import { usePolling } from '../../composables/usePolling'
import { useTermTheme } from '../../utils/termTheme'

const props = defineProps<{ mode: 'logs' | 'exec'; container: Container; active: boolean }>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()
const { ui, current, boxBg } = useTermTheme()
const log = ref('')
const box = ref<HTMLElement>()
const stats = ref<InstanceType<typeof StatusStrip>['$props']['stats']>(null)
const unavailable = ref(false)
const connected = ref(false)
let socket: WebSocket | undefined
let terminal: Terminal | undefined
let observer: ResizeObserver | undefined

// 终端会话独立于轮询，只在可见且已连接时请求资源采样。
usePolling(() => {
  if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ type: 'stats' }))
}, 3000, { enabled: () => props.active && connected.value })
watch(() => ui.isDark, () => { if (terminal) terminal.options.theme = current() })

onMounted(() => {
  if (props.mode !== 'logs') return
  socket = appApi.stream('logs', props.container.id)
  const decoder = new TextDecoder()
  socket.onmessage = ({ data }) => {
    log.value += typeof data === 'string' ? data : decoder.decode(data, { stream: true })
    if (log.value.length > 400000) log.value = log.value.slice(-300000)
  }
})

// 弹窗实际渲染后才加载 xterm；关闭弹窗时即使异步导入尚未完成，也不能再发起 exec。
watch(box, async element => {
  if (!element || props.mode !== 'exec') return
  try {
    const [{ Terminal }, { FitAddon }] = await Promise.all([import('@xterm/xterm'), import('@xterm/addon-fit')])
    if (box.value !== element) return
    const term = new Terminal({ fontSize: 13, cursorBlink: true, theme: current() })
    terminal = term
    const fit = new FitAddon()
    term.loadAddon(fit)
    term.open(element)
    observer = new ResizeObserver(() => fit.fit())
    observer.observe(element)
    fit.fit()
    const ws = appApi.stream('exec', props.container.id)
    socket = ws
    ws.onopen = () => {
      connected.value = true
      const encoder = new TextEncoder()
      term.onData(text => { if (ws.readyState === WebSocket.OPEN) ws.send(encoder.encode(text)) })
    }
    ws.onmessage = ({ data }) => {
      // 文本帧可能是控制消息，二进制 PTY 输出交给 xterm 的流式解码器。
      if (typeof data !== 'string') { term.write(new Uint8Array(data)); return }
      try {
        const msg = JSON.parse(data)
        if (msg?.type === 'stats') {
          unavailable.value = !msg.ok
          stats.value = msg.ok ? msg.stats : null
          return
        }
      } catch { /* 非 JSON 的文本帧也是终端输出 */ }
      term.write(data)
    }
    ws.onclose = () => {
      connected.value = false
      term.write(`\r\n\x1b[31m${t('apps.exec.sessionEnded')}\x1b[0m`)
    }
  } catch {
    if (box.value !== element) return
    message.error(t('errors.loadFailed'))
    emit('close')
  }
}, { flush: 'post' })

onBeforeUnmount(() => {
  observer?.disconnect()
  if (socket) {
    socket.onopen = socket.onmessage = socket.onclose = null
    socket.close()
  }
  terminal?.dispose()
})
</script>

<template>
  <a-modal :open="true" :title="t(mode === 'logs' ? 'apps.logs.title' : 'apps.exec.title', { name: container.name || container.id })" :width="860" :footer="null" @cancel="emit('close')">
    <pre v-if="mode === 'logs'" class="container-log">{{ log }}</pre>
    <template v-else>
      <div ref="box" class="exec-box" :style="{ background: boxBg() }" />
      <StatusStrip :stats="stats" :unavailable="unavailable" container />
    </template>
  </a-modal>
</template>

<style scoped>
.container-log { max-height: min(480px, 58vh); overflow: auto; padding: 12px; font: 12px/1.55 var(--font-mono); white-space: pre-wrap; overflow-wrap: anywhere; border-radius: var(--radius-inputs); color: var(--color-ink); border: 1px solid var(--border-card); }
.exec-box { height: min(420px, 58vh); }
</style>
