<template>
  <div class="orp" @mousedown.stop>
    <!-- 一、资源搜索：应用 / 网站 / 主机（@ 后面的文字实时过滤） -->
    <template v-if="stage === 'search'">
      <div class="orp-head">
        <span class="orp-title"><span class="orp-at">@</span> 引用资源</span>
        <span class="orp-sub">应用 / 网站 / 主机</span>
      </div>
      <div ref="scrollBox" class="orp-scroll">
        <template v-if="data.apps.length">
          <div class="orp-group">应用</div>
          <button
            v-for="(r, i) in data.apps" :key="'a' + r.id"
            type="button" class="orp-item" :class="{ active: active === i }"
            @mouseenter="active = i" @click="pickRef(r)"
          >
            <AppstoreOutlined class="orp-ico app" />
            <span class="orp-name">{{ r.label }}</span>
            <span class="orp-hint">{{ r.hint }}</span>
          </button>
        </template>
        <template v-if="data.sites.length">
          <div class="orp-group">网站</div>
          <button
            v-for="(r, i) in data.sites" :key="'s' + r.id"
            type="button" class="orp-item" :class="{ active: active === appOffset + i }"
            @mouseenter="active = siteOffset + i" @click="pickRef(r)"
          >
            <GlobalOutlined class="orp-ico site" />
            <span class="orp-name">{{ r.label }}</span>
            <span class="orp-hint">{{ r.hint }}</span>
          </button>
        </template>
        <template v-if="data.hosts.length">
          <div class="orp-group">主机</div>
          <button
            v-for="(r, i) in data.hosts" :key="'h' + r.id"
            type="button" class="orp-item" :class="{ active: active === hostOffset + i }"
            @mouseenter="active = hostOffset + i" @click="pickRef(r)"
          >
            <CloudServerOutlined class="orp-ico host" />
            <span class="orp-name">{{ r.label }}</span>
            <span class="orp-hint">{{ r.hint }}</span>
            <span class="orp-dir-btn" title="选择该主机下的目录" @click.stop="enterDirPath(r.id)"><FolderOpenOutlined /></span>
          </button>
        </template>
        <button
          type="button" class="orp-item orp-action" :class="{ active: active === dirActionIndex }"
          @mouseenter="active = dirActionIndex" @click="enterDirHosts"
        >
          <FolderOpenOutlined class="orp-ico dir" />
          <span class="orp-name">主机目录…</span>
          <span class="orp-hint">选择主机后自动补全路径</span>
        </button>
        <div v-if="loading" class="orp-empty"><LoadingOutlined spin /> 搜索中…</div>
        <div v-else-if="!hasAny" class="orp-empty">没有匹配的资源，可直接输入 @ 继续搜索</div>
      </div>
    </template>

    <!-- 二、目录范围：先选主机 -->
    <template v-else-if="stage === 'dirhosts'">
      <div class="orp-head">
        <button type="button" class="orp-back" title="返回资源搜索" @click="backToSearch"><LeftOutlined /></button>
        <span class="orp-title">主机目录 · 选择主机</span>
      </div>
      <input
        ref="hostInput"
        v-model="hostQuery"
        class="orp-input"
        placeholder="筛选主机名 / 地址…"
        @keydown.esc.stop="emit('close')"
        @keydown.enter.prevent="selectActive"
        @keydown.up.prevent="moveActive(-1)"
        @keydown.down.prevent="moveActive(1)"
      />
      <div ref="scrollBox" class="orp-scroll">
        <button
          v-for="(h, i) in filteredHosts" :key="h.id" type="button" class="orp-item"
          :class="{ active: active === i }" @mouseenter="active = i" @click="enterDirPath(h.id)"
        >
          <CloudServerOutlined class="orp-ico host" />
          <span class="orp-name">{{ h.name }}</span>
          <span class="orp-hint">#{{ h.id }}</span>
        </button>
        <div v-if="!filteredHosts.length" class="orp-empty">没有匹配的主机</div>
      </div>
    </template>

    <!-- 三、目录路径：输入 /opt/a 自动补全（父目录 + 前缀匹配） -->
    <template v-else>
      <div class="orp-head">
        <button type="button" class="orp-back" title="重新选择主机" @click="enterDirHosts"><LeftOutlined /></button>
        <span class="orp-title">主机目录</span>
        <select v-model.number="dirHostID" class="orp-host">
          <option v-for="h in hosts" :key="h.id" :value="h.id">{{ h.name }}</option>
        </select>
      </div>
      <input
        ref="pathInput"
        v-model="dirPath"
        class="orp-input"
        placeholder="/opt/a → 自动匹配 /opt 下 a 开头的目录"
        @keydown.esc.stop="emit('close')"
        @keydown.enter.prevent="selectActive"
        @keydown.up.prevent="moveActive(-1)"
        @keydown.down.prevent="moveActive(1)"
      />
      <div ref="scrollBox" class="orp-scroll">
        <button
          v-if="dirData?.exact && dirData.path"
          type="button" class="orp-item exact" :class="{ active: active === 0 }"
          @mouseenter="active = 0" @click="pickPath(dirData.path)"
        >
          <FolderOpenOutlined class="orp-ico dir" />
          <span class="orp-name">引用当前目录</span>
          <span class="orp-hint">{{ dirData.path }}</span>
        </button>
        <button
          v-for="(e, i) in dirEntries" :key="e.path" type="button" class="orp-item"
          :class="{ active: active === dirEntryOffset + i }"
          @mouseenter="active = dirEntryOffset + i" @click="pickPath(e.path)"
        >
          <FolderOutlined class="orp-ico dir" />
          <span class="orp-name">{{ e.name }}/</span>
          <span class="orp-hint">{{ e.path }}</span>
        </button>
        <div v-if="dirLoading" class="orp-empty"><LoadingOutlined spin /> 读取目录…</div>
        <div v-else-if="dirError" class="orp-empty err">{{ dirError }}</div>
        <div v-else-if="!dirData?.exact && !dirEntries.length" class="orp-empty">
          没有以「{{ dirData?.prefix || dirPath }}」开头的目录；可继续输入完整路径
        </div>
        <div class="orp-note">目录补全：输入 <code>/opt/a</code> 会列出 <code>/opt</code> 下 a 开头的目录；输入以 <code>/</code> 结尾列出其子目录</div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { getQuiet } from '../../api'
import type { OpsRef } from '../../store/opsagent'
import {
  AppstoreOutlined, GlobalOutlined, CloudServerOutlined, FolderOpenOutlined, FolderOutlined,
  LoadingOutlined, LeftOutlined,
} from '@ant-design/icons-vue'

interface RefOption { kind: 'app' | 'site' | 'host'; id: number; label: string; hint?: string }
interface SearchResult { apps: RefOption[]; sites: RefOption[]; hosts: RefOption[] }
interface DirEntry { name: string; path: string; isDir: boolean }
interface DirListing {
  hostId: number; hostName: string; path: string; parent: string; prefix: string
  exact: boolean; entries: DirEntry[]
}

const props = defineProps<{
  query: string
  hosts: { id: number; name: string }[]
  defaultHostId?: number
}>()
const emit = defineEmits<{ pick: [ref: OpsRef]; close: []; search: [] }>()

const stage = ref<'search' | 'dirhosts' | 'dirpath'>('search')
const active = ref(0)
const loading = ref(false)
const data = ref<SearchResult>({ apps: [], sites: [], hosts: [] })
const scrollBox = ref<HTMLElement | null>(null)

const appOffset = computed(() => 0)
const siteOffset = computed(() => data.value.apps.length)
const hostOffset = computed(() => data.value.apps.length + data.value.sites.length)
const dirActionIndex = computed(() => hostOffset.value + data.value.hosts.length)
const hasAny = computed(() => !!(data.value.apps.length || data.value.sites.length || data.value.hosts.length))

// ---- 资源搜索（@ 后面的输入实时过滤；防抖 120ms） ----
let timer: number | undefined
let seq = 0
async function loadSearch(q: string) {
  loading.value = true
  const my = ++seq
  try {
    const r = await getQuiet<SearchResult>(`/api/opsagent/refs/search?q=${encodeURIComponent(q)}&limit=6`)
    if (my !== seq) return
    data.value = { apps: r.apps || [], sites: r.sites || [], hosts: r.hosts || [] }
    if (active.value >= dirActionIndex.value + 1) active.value = 0
  } catch {
    if (my === seq) data.value = { apps: [], sites: [], hosts: [] }
  } finally {
    if (my === seq) loading.value = false
  }
}
function scheduleSearch() {
  clearTimeout(timer)
  timer = window.setTimeout(() => loadSearch(props.query), 120)
}
watch(() => props.query, () => { active.value = 0; scheduleSearch() })
watch(stage, s => {
  if (s === 'search') { active.value = 0; scheduleSearch() }
})
onMounted(scheduleSearch)

function pickRef(r: RefOption) {
  emit('pick', { kind: r.kind, id: r.id, label: r.label })
}

// ---- 键盘导航（由 textarea 的 keydown 转发；本组件也处理内部输入框） ----
function navSize() {
  if (stage.value === 'search') return dirActionIndex.value + 1
  if (stage.value === 'dirhosts') return filteredHosts.value.length
  return (dirData.value?.exact ? 1 : 0) + dirEntries.value.length
}
function moveActive(delta: number) {
  const n = navSize()
  if (!n) return
  active.value = (active.value + delta + n) % n
  nextTick(scrollActive)
}
function selectActive() {
  if (stage.value === 'search') {
    if (active.value === dirActionIndex.value) { enterDirHosts(); return }
    const flat = [...data.value.apps, ...data.value.sites, ...data.value.hosts]
    const r = flat[active.value]
    if (r) pickRef(r)
    return
  }
  if (stage.value === 'dirhosts') {
    const h = filteredHosts.value[active.value]
    if (h) enterDirPath(h.id)
    return
  }
  const exact = !!dirData.value?.exact
  if (exact && active.value === 0) { pickPath(dirData.value!.path); return }
  const e = dirEntries.value[active.value - (exact ? 1 : 0)]
  if (e) pickPath(e.path)
}
function scrollActive() {
  const el = scrollBox.value?.querySelector('.orp-item.active') as HTMLElement | null
  el?.scrollIntoView({ block: 'nearest' })
}

// ---- 目录：主机选择 ----
const hostQuery = ref('')
const hostInput = ref<HTMLInputElement | null>(null)
const filteredHosts = computed(() => {
  const q = hostQuery.value.trim().toLowerCase()
  if (!q) return props.hosts
  return props.hosts.filter(h => h.name.toLowerCase().includes(q) || String(h.id) === q)
})
watch(hostQuery, () => { active.value = 0 })
function enterDirHosts() {
  stage.value = 'dirhosts'
  hostQuery.value = ''
  active.value = 0
  nextTick(() => hostInput.value?.focus())
}

// ---- 目录：路径补全 ----
const dirHostID = ref<number>(props.defaultHostId || props.hosts[0]?.id || 0)
const dirPath = ref('/opt/')
const dirData = ref<DirListing | null>(null)
const dirLoading = ref(false)
const dirError = ref('')
const pathInput = ref<HTMLInputElement | null>(null)
const dirEntries = computed(() => dirData.value?.entries || [])
const dirEntryOffset = computed(() => (dirData.value?.exact ? 1 : 0))

function enterDirPath(hostID?: number) {
  if (hostID) dirHostID.value = hostID
  if (!dirHostID.value) { enterDirHosts(); return }
  stage.value = 'dirpath'
  active.value = 0
  const h = props.hosts.find(x => x.id === dirHostID.value)
  if (h && (!dirPath.value || dirPath.value === '/')) dirPath.value = '/opt/'
  nextTick(() => { pathInput.value?.focus(); pathInput.value?.select() })
  void loadDirs()
}
function backToSearch() {
  stage.value = 'search'
  emit('search')
  nextTick(() => scrollBox.value?.scrollTo({ top: 0 }))
}
let dirTimer: number | undefined
let dirSeq = 0
async function loadDirs() {
  if (!dirHostID.value) return
  dirLoading.value = true
  dirError.value = ''
  const my = ++dirSeq
  try {
    const r = await getQuiet<DirListing>(`/api/opsagent/refs/dirs?hostId=${dirHostID.value}&path=${encodeURIComponent(dirPath.value)}`)
    if (my !== dirSeq) return
    dirData.value = r
    if (active.value >= navSize()) active.value = 0
  } catch (e: any) {
    if (my !== dirSeq) return
    dirData.value = null
    dirError.value = e?.response?.data?.error || '读取目录失败'
  } finally {
    if (my === dirSeq) dirLoading.value = false
  }
}
watch(dirPath, () => { active.value = 0; clearTimeout(dirTimer); dirTimer = window.setTimeout(loadDirs, 180) })
watch(dirHostID, () => { clearTimeout(dirTimer); dirTimer = window.setTimeout(loadDirs, 0) })

function pickPath(p: string) {
  // 主机名以服务端目录响应的规范名称为准（/api/hosts 的本地标记可能带重复后缀）
  const name = dirData.value?.hostName || props.hosts.find(x => x.id === dirHostID.value)?.name || '#' + dirHostID.value
  emit('pick', { kind: 'dir', hostId: dirHostID.value, path: p, label: `${name}:${p}` })
}

defineExpose({ moveActive, selectActive })
</script>

<style scoped>
.orp {
  position: absolute; left: 0; right: 0; bottom: calc(100% + 6px); z-index: 30;
  display: flex; flex-direction: column; max-height: 340px;
  border: 1px solid var(--border-card, rgba(128,128,128,.28)); border-radius: 12px;
  background: var(--surface-card, #fff); box-shadow: 0 12px 32px rgba(0,0,0,.18);
  overflow: hidden;
}
.orp-head {
  display: flex; align-items: center; gap: 8px; padding: 9px 12px 7px;
  border-bottom: 1px solid var(--border-card, rgba(128,128,128,.16)); flex-shrink: 0;
}
.orp-title { display: inline-flex; align-items: center; gap: 5px; font-size: 12.5px; font-weight: 600; color: var(--color-ink); }
.orp-at { color: #1677ff; font-weight: 700; font-size: 14px; line-height: 1; }
.orp-sub { font-size: 11px; color: var(--color-slate); }
.orp-back {
  border: none; background: transparent; cursor: pointer; color: var(--color-slate);
  width: 22px; height: 22px; border-radius: 5px; display: inline-grid; place-items: center; padding: 0;
}
.orp-back:hover { background: rgba(128,128,128,.14); color: #1677ff; }
.orp-host {
  margin-left: auto; max-width: 180px; font-size: 11.5px; font-family: inherit;
  border: 1px solid var(--border-card, rgba(128,128,128,.25)); border-radius: 6px;
  background: transparent; color: var(--color-ink); padding: 2px 4px;
}
.orp-input {
  margin: 8px 12px 0; padding: 7px 10px; font-size: 12.5px; font-family: ui-monospace, Consolas, monospace;
  border: 1px solid var(--border-card, rgba(128,128,128,.28)); border-radius: 7px;
  background: transparent; color: var(--color-ink); outline: none; flex-shrink: 0;
}
.orp-input:focus { border-color: #1677ff; box-shadow: 0 0 0 2px rgba(22,119,255,.12); }
.orp-scroll { overflow-y: auto; padding: 5px 6px 7px; }
.orp-group { font-size: 10.5px; color: var(--color-slate); padding: 6px 8px 3px; }
.orp-item {
  width: 100%; display: flex; align-items: center; gap: 8px; text-align: left;
  border: none; background: transparent; border-radius: 7px; padding: 6px 8px;
  cursor: pointer; font-family: inherit; color: var(--color-ink); min-width: 0;
}
.orp-item.active { background: rgba(22,119,255,.1); }
.orp-ico { flex-shrink: 0; font-size: 13px; color: var(--color-slate); }
.orp-ico.app { color: #1677ff; }
.orp-ico.site { color: #22c55e; }
.orp-ico.host { color: #f59e0b; }
.orp-ico.dir { color: #8b5cf6; }
.orp-name { font-size: 12.5px; flex-shrink: 0; max-width: 44%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.orp-hint {
  flex: 1; min-width: 0; font-size: 11px; color: var(--color-slate);
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-align: right;
}
.orp-dir-btn {
  flex-shrink: 0; width: 22px; height: 22px; border-radius: 5px;
  display: inline-grid; place-items: center; color: #8b5cf6; font-size: 12px;
}
.orp-dir-btn:hover { background: rgba(139,92,246,.16); }
.orp-item.exact .orp-name { color: #1677ff; }
.orp-action { border-top: 1px dashed var(--border-card, rgba(128,128,128,.2)); border-radius: 0; margin-top: 4px; }
.orp-empty {
  display: flex; align-items: center; justify-content: center; gap: 6px;
  padding: 16px 8px; font-size: 12px; color: var(--color-slate);
}
.orp-empty.err { color: #ef4444; }
.orp-note {
  padding: 8px 8px 4px; font-size: 10.5px; line-height: 1.5; color: var(--color-slate);
  border-top: 1px dashed var(--border-card, rgba(128,128,128,.16)); margin-top: 4px;
}
.orp-note code { background: rgba(128,128,128,.14); padding: 0 3px; border-radius: 3px; }
@media (max-width: 720px) {
  .orp { max-height: 300px; }
  .orp-hint { display: none; }
  .orp-name { max-width: 80%; }
}
</style>