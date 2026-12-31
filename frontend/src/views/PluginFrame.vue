<template>
  <a-card class="plugin-frame-card" :body-style="{ padding: 0 }">
    <iframe v-if="ready && frameSrc" ref="frame" :key="frameSrc" :src="frameSrc" :title="menu?.title || id"
      :sandbox="external ? 'allow-scripts' : undefined" @load="connect" />
    <a-empty v-else-if="ready" :description="t('plugins.unavailable')" />
  </a-card>
  <a-modal :open="!!hostPicker" :title="t('plugins.shareHost', { id })" :footer="null" @cancel="chooseHost(null)">
    <a-list :data-source="hosts">
      <template #renderItem="{ item }"><a-list-item><a-button type="link" @click="chooseHost(item)">{{ item.name }} · #{{ item.id }}</a-button></a-list-item></template>
    </a-list>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, onMounted, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { Modal, message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { get, getQuiet, http } from '../api'
import { currentLocale } from '../i18n'
import { useTheme } from '../store/theme'
import { pluginMenuAt, usePluginMenu, type PluginMenuItem } from '../store/pluginMenu'

const { t } = useI18n()
const router = useRouter()
const route = useRoute()
const menus = usePluginMenu()
const theme = useTheme()
const id = computed(() => String(route.params.id || ''))
const menu = computed(() => pluginMenuAt(menus.items, id.value, route.query.path))
const external = computed(() => menu.value?.external !== false)
const frame = ref<HTMLIFrameElement>()
const ver = ref('')
const ready = ref(false)
onMounted(async () => {
  await Promise.all([menus.load(true), getQuiet<{version: string}>('/api/update/current')
    .then(r => { ver.value = r.version || '' }).catch(() => {})])
  ready.value = true
})
const sub = computed(() => String(route.query.path || menu.value?.path || '/'))
// 路径只能落到当前插件内。查询参数不参与路径解析。
function safePath(path: unknown): path is string {
  return typeof path === 'string' && /^\/[\w./~-]*(?:\?[^#]*)?$/.test(path) && !path.split('?')[0]!.split('/').includes('..')
}
const frameSrc = computed(() => {
  if (!menu.value || !safePath(sub.value)) return ''
  const params = new URLSearchParams({ v: ver.value, lang: currentLocale() })
  if (external.value) {
    if (!menu.value.instance) return ''
    params.set('_instance', menu.value.instance)
  }
  const path = sub.value.split('?')[0]!
  const query = sub.value.slice(path.length + 1)
  return `/plugin-assets/${id.value}${path}?${params}${query ? '&' + query : ''}`
})

type Host = {id: number; name: string}
const hosts = ref<Host[]>([])
const hostPicker = ref<((host: Host | null) => void) | null>(null)
function chooseHost(host: Host | null) {
  hostPicker.value?.(host ? {id: host.id, name: host.name} : null)
  hostPicker.value = null
}
let port: MessagePort | undefined
let connectedFrame: HTMLIFrameElement | undefined
function disconnect() {
  port?.close()
  port = undefined
  chooseHost(null)
}
watch(frameSrc, disconnect)
onBeforeUnmount(disconnect)
watch(() => theme.isDark, dark => port?.postMessage({type: 'theme', value: dark ? 'dark' : 'light'}))

// 只向首次加载的沙箱交付专属端口，不接收任意窗口的 postMessage，不允许插件指定主机 API 地址。
function connect() {
  const el = frame.value
  if (!external.value || !el?.contentWindow || el === connectedFrame) return
  connectedFrame = el
  disconnect()
  const {port1, port2} = new MessageChannel()
  port = port1
  const pluginId = id.value
  const instance = menu.value?.instance
  const permissions = menu.value?.permissions || []
  port1.onmessage = async ({data}) => {
    if (port !== port1 || !Number.isSafeInteger(data?.id)) return
    const {id: seq, action, args} = data
    try {
      let value: unknown
      if (action === 'request' && safePath(args?.path) && ['GET','POST','PUT','PATCH','DELETE'].includes(args.method)) {
        const response = await http.request({
          url: `/api/plugin/${pluginId}${args.path}`, method: args.method, data: args.body,
          headers: { 'X-ZJPanel-Plugin-Instance': instance }, silent: true,
          // 插件自己的 401 只代表此次调用失败，不能让面板跳转登录页。
          validateStatus: () => true,
        })
        if (response.status === 409) void menus.load(true)
        if (response.status >= 400) throw new Error('request')
        value = response.data
      } else if (action === 'message') {
        message.info(`[${pluginId}] ${String(args).slice(0, 300)}`)
      } else if (action === 'confirm') {
        value = await new Promise<boolean>(resolve => Modal.confirm({title: pluginId, content: String(args).slice(0, 500), onOk: () => resolve(true), onCancel: () => resolve(false)}))
      } else if (action === 'navigate' && safePath(args)) {
        await router.push({path: `/plugin/${pluginId}`, query: {path: args}})
      } else if (action === 'host' && permissions.includes('host.select') && !hostPicker.value) {
        const list = await get<Host[]>('/api/hosts')
        if (port !== port1 || hostPicker.value) throw new Error('busy')
        const allowed = menu.value?.hostIds
        hosts.value = list.filter(h => !allowed || allowed.includes(h.id)).map(({id, name}) => ({id, name}))
        const selected = await new Promise<Host | null>(resolve => { hostPicker.value = resolve })
        value = selected
        if (selected) {
          // 用户选择期间也可能在另一标签页撤销授权、停用或升级插件。
          const latest = await getQuiet<PluginMenuItem[]>('/api/plugins/menu')
          if (port !== port1 || !latest.some(item => item.pluginId === pluginId &&
            item.instance === instance && item.permissions?.includes('host.select') &&
            (!item.hostIds || item.hostIds.includes(selected.id)))) throw new Error('stopped')
        }
      } else { throw new Error('permission') }
      port1.postMessage({id: seq, value})
    } catch { port1.postMessage({id: seq, error: t('plugins.sdkFailed')}) }
  }
  el.contentWindow.postMessage({type:'zjp.connect', locale:currentLocale(), theme:theme.isDark ? 'dark' : 'light', path:sub.value}, '*', [port2])
}
</script>

<style scoped>
.plugin-frame-card { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.plugin-frame-card :deep(.ant-card-body) { flex: 1; min-height: 0; display: flex; flex-direction: column; background: transparent; }
.plugin-frame-card :deep(iframe) { flex: 1; min-height: 0; width: 100%; border: 0; }
html[data-theme='dark'] .plugin-frame-card { background: #141414; }
</style>
