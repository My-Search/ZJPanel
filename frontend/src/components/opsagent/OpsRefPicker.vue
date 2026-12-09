<template>
  <div class="orp" @mousedown.stop>
    <!-- 一、资源搜索：应用 / 网站 / 主机（@ 后面的文字实时过滤） -->
    <template v-if="stage === 'search'">
      <div class="orp-head">
        <span class="orp-title"><span class="orp-at">@</span> {{ t('opsagentui.refPicker.title') }}</span>
        <span class="orp-sub">{{ t('opsagentui.refPicker.subtitle') }}</span>
      </div>
      <div ref="scrollBox" class="orp-scroll">
        <template v-if="data.apps.length">
          <div class="orp-group">{{ t('opsagentui.refPicker.groupApps') }}</div>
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
          <div class="orp-group">{{ t('opsagentui.refPicker.groupSites') }}</div>
          <button
            v-for="(r, i) in data.sites" :key="'s' + r.id"
            type="button" class="orp-item" :class="{ active: active === siteOffset + i }"
            @mouseenter="active = siteOffset + i" @click="pickRef(r)"
          >
            <GlobalOutlined class="orp-ico site" />
            <span class="orp-name">{{ r.label }}</span>
            <span class="orp-hint">{{ r.hint }}</span>
          </button>
        </template>
        <template v-if="data.hosts.length">
          <div class="orp-group">{{ t('opsagentui.refPicker.groupHosts') }}</div>
          <button
            v-for="(r, i) in data.hosts" :key="'h' + r.id"
            type="button" class="orp-item" :class="{ active: active === hostOffset + i }"
            @mouseenter="active = hostOffset + i" @click="pickRef(r)"
          >
            <CloudServerOutlined class="orp-ico host" />
            <span class="orp-name">{{ r.label }}</span>
            <span class="orp-hint">{{ r.hint }}</span>
            <span class="orp-dir-btn" :title="t('opsagentui.refPicker.browseHostFiles')" @click.stop="enterDirPath(r.id)"><FolderOpenOutlined /></span>
          </button>
        </template>
        <div v-if="loading" class="orp-empty"><LoadingOutlined spin /> {{ t('opsagentui.refPicker.searching') }}</div>
        <div v-else-if="!hasAny" class="orp-empty">{{ t('opsagentui.refPicker.noMatches') }}</div>
      </div>
    </template>

    <!-- 二、浏览主机：先选主机 -->
    <template v-else-if="stage === 'dirhosts'">
      <div class="orp-head">
        <button type="button" class="orp-back" :title="t('opsagentui.refPicker.backToSearch')" @click="backToSearch"><LeftOutlined /></button>
        <span class="orp-title">{{ t('opsagentui.refPicker.selectHostTitle') }}</span>
      </div>
      <input
        ref="hostInput"
        v-model="hostQuery"
        class="orp-input"
        :placeholder="t('opsagentui.refPicker.hostFilterPlaceholder')"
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
        <div v-if="!filteredHosts.length" class="orp-empty">{{ t('opsagentui.refPicker.noHosts') }}</div>
      </div>
    </template>

    <!-- 三、主机文件浏览器：逐层进入，勾选文件/文件夹，确认后引用 -->
    <template v-else>
      <div class="orp-head">
        <button type="button" class="orp-back" :title="t('opsagentui.refPicker.reselectHost')" @click="enterDirHosts"><LeftOutlined /></button>
        <span class="orp-title">{{ t('opsagentui.refPicker.browseTitle') }}</span>
        <select v-model.number="dirHostID" class="orp-host" @change="onHostChange">
          <option v-for="h in hosts" :key="h.id" :value="h.id">{{ h.name }}</option>
        </select>
        <LoadingOutlined v-if="dirLoading" class="orp-head-spin" spin />
      </div>
      <div class="orp-crumbs" :title="cwd">
        <template v-for="(c, i) in crumbs" :key="c.path">
          <button
            type="button" class="orp-crumb" :class="{ cur: i === crumbs.length - 1 }"
            :title="i === 0 ? rootLabel : c.path" @click="navigateTo(c.path)"
          >
            <HomeOutlined v-if="i === 0" />
            <span v-else class="orp-crumb-txt">{{ c.label }}</span>
          </button>
          <span v-if="i < crumbs.length - 1" class="orp-crumb-sep">{{ sep }}</span>
        </template>
      </div>
      <div v-if="roots.length > 1 || sep === '\\'" class="orp-roots">
        <button
          v-for="r in roots" :key="r" type="button" class="orp-root"
          :class="{ active: currentRoot === r }" @click="navigateTo(r)"
        >{{ r }}</button>
      </div>
      <input
        ref="pathInput"
        v-model="dirPath"
        class="orp-input"
        :placeholder="pathPlaceholder"
        @keydown.esc.stop="emit('close')"
        @keydown.enter.prevent="onPathEnter"
        @keydown.up.prevent="moveActive(-1)"
        @keydown.down.prevent="moveActive(1)"
      />
      <div ref="scrollBox" class="orp-scroll">
        <template v-for="(row, i) in rows" :key="rowKey(row)">
          <div
            v-if="row.type === 'parent'"
            class="orp-row parent" :class="{ active: active === i }"
            @mouseenter="active = i" @click="goParent"
          >
            <span class="orp-check blank"></span>
            <RollbackOutlined class="orp-ico dir" />
            <span class="orp-name">{{ t('opsagentui.refPicker.parentDir') }}</span>
            <span class="orp-hint">{{ parentPath }}</span>
          </div>
          <div
            v-else-if="row.type === 'exact'"
            class="orp-row clickable" :class="{ active: active === i, sel: isSelected(exactDirRef) }"
            @mouseenter="active = i" @click="toggleRef(exactDirRef)"
          >
            <span class="orp-check" :class="{ on: isSelected(exactDirRef) }"><CheckOutlined v-if="isSelected(exactDirRef)" /></span>
            <FolderOpenOutlined class="orp-ico dir" />
            <span class="orp-name">{{ t('opsagentui.refPicker.refCurrentDir') }}</span>
            <span class="orp-hint">{{ exactDirRef.path }}</span>
          </div>
          <div
            v-else-if="row.type === 'exact-file'"
            class="orp-row clickable" :class="{ active: active === i, sel: isSelected(exactFileRef) }"
            @mouseenter="active = i" @click="toggleRef(exactFileRef)"
          >
            <span class="orp-check" :class="{ on: isSelected(exactFileRef) }"><CheckOutlined v-if="isSelected(exactFileRef)" /></span>
            <FileOutlined class="orp-ico file" />
            <span class="orp-name">{{ t('opsagentui.refPicker.refThisFile') }}</span>
            <span class="orp-hint">{{ exactFileRef.path }} · {{ fmtBytes(dirData?.fileSize || 0) }}</span>
          </div>
          <div
            v-else-if="row.type === 'entry'"
            class="orp-row" :class="{ active: active === i, sel: isSelected(entryRef(row.entry)), navigable: row.entry.isDir }"
            @mouseenter="active = i"
            @click="onEntryRowClick(row.entry)"
          >
            <span
              class="orp-check" :class="{ on: isSelected(entryRef(row.entry)) }"
              :title="isSelected(entryRef(row.entry)) ? t('opsagentui.refPicker.uncheck') : t('opsagentui.refPicker.check')"
              @click.stop="toggleEntry(row.entry)"
            >
              <CheckOutlined v-if="isSelected(entryRef(row.entry))" />
            </span>
            <FolderOutlined v-if="row.entry.isDir" class="orp-ico dir" />
            <FileOutlined v-else class="orp-ico file" />
            <span class="orp-name">{{ row.entry.name }}<template v-if="row.entry.isDir">/</template></span>
            <span class="orp-hint">{{ row.entry.isDir ? t('opsagentui.refPicker.folder') : fmtBytes(row.entry.size || 0) }}</span>
            <button
              v-if="row.entry.isDir" type="button" class="orp-enter" :title="t('opsagentui.refPicker.enterFolder')"
              @click.stop="navigateTo(row.entry.path)" @dblclick.stop
            ><RightOutlined /></button>
          </div>
        </template>
        <div v-if="dirLoading && !rows.length" class="orp-empty"><LoadingOutlined spin /> {{ t('opsagentui.refPicker.loadingDir') }}</div>
        <div v-else-if="dirError" class="orp-empty err">{{ dirError }}</div>
        <div v-else-if="!rows.length" class="orp-empty">{{ t('opsagentui.refPicker.emptyDir') }}</div>
        <div class="orp-note">
          {{ t('opsagentui.refPicker.note') }}
        </div>
      </div>
      <div class="orp-foot">
        <span class="orp-sel-count" :title="selected.map(x => x.label).join('\n')">{{ t('opsagentui.refPicker.selectedCount', { count: selected.length }) }}</span>
        <button v-if="selected.length" type="button" class="orp-foot-link" @click="clearSelection">{{ t('opsagentui.refPicker.clear') }}</button>
        <span v-if="limitHint" class="orp-foot-hint">{{ limitHint }}</span>
        <span class="orp-spacer"></span>
        <button type="button" class="orp-foot-btn" @click="emit('close')">{{ t('common.cancel') }}</button>
        <button type="button" class="orp-foot-btn primary" :disabled="!selected.length" @click="confirmSelection">{{ t('opsagentui.refPicker.confirm') }}</button>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getQuiet, fmtBytes } from '../../api'
import type { OpsRef } from '../../store/opsagent'
import {
  AppstoreOutlined, GlobalOutlined, CloudServerOutlined, FolderOpenOutlined, FolderOutlined, FileOutlined,
  LoadingOutlined, LeftOutlined, RightOutlined, CheckOutlined, RollbackOutlined, HomeOutlined,
} from '@ant-design/icons-vue'

interface RefOption { kind: 'app' | 'site' | 'host'; id: number; label: string; hint?: string }
interface SearchResult { apps: RefOption[]; sites: RefOption[]; hosts: RefOption[] }
interface DirEntry { name: string; path: string; isDir: boolean; size?: number }
interface DirListing {
  hostId: number; hostName: string; path: string; parent: string; prefix: string
  roots?: string[]; sep?: string; exact: boolean; isFile?: boolean; fileSize?: number
  truncated?: boolean; entries: DirEntry[]
}
type BrowseRow = { type: 'parent' } | { type: 'exact' } | { type: 'exact-file' } | { type: 'entry'; entry: DirEntry }

const { t } = useI18n()
const props = defineProps<{
  query: string
  hosts: { id: number; name: string }[]
  defaultHostId?: number
  maxSelect?: number
}>()
const emit = defineEmits<{ pick: [refs: OpsRef[]]; close: []; search: [] }>()

const stage = ref<'search' | 'dirhosts' | 'dirpath'>('search')
const active = ref(0)
const loading = ref(false)
const data = ref<SearchResult>({ apps: [], sites: [], hosts: [] })
const scrollBox = ref<HTMLElement | null>(null)

const siteOffset = computed(() => data.value.apps.length)
const hostOffset = computed(() => data.value.apps.length + data.value.sites.length)
const flatCount = computed(() => data.value.apps.length + data.value.sites.length + data.value.hosts.length)
const hasAny = computed(() => flatCount.value > 0)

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
    if (active.value > flatCount.value) active.value = 0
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
watch(() => props.query, () => {
  if (stage.value !== 'search') return
  active.value = 0
  scheduleSearch()
})
watch(stage, s => {
  if (s === 'search') { active.value = 0; scheduleSearch() }
})
onMounted(scheduleSearch)

function pickRef(r: RefOption) {
  emit('pick', [{ kind: r.kind, id: r.id, label: r.label }])
}

// ---- 键盘导航（由 textarea 的 keydown 转发；本组件输入框也自行处理） ----
function navSize() {
  if (stage.value === 'search') return flatCount.value
  if (stage.value === 'dirhosts') return filteredHosts.value.length
  return rows.value.length
}
function moveActive(delta: number) {
  const n = navSize()
  if (!n) return
  active.value = (active.value + delta + n) % n
  nextTick(scrollActive)
}
function selectActive() {
  if (stage.value === 'search') {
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
  const row = rows.value[active.value]
  if (!row) return
  if (row.type === 'parent') { goParent(); return }
  if (row.type === 'exact') { toggleRef(exactDirRef.value); return }
  if (row.type === 'exact-file') { toggleRef(exactFileRef.value); return }
  if (row.entry.isDir) { navigateTo(row.entry.path); return }
  toggleEntry(row.entry)
}
// textarea 上的按键转发：返回 true 表示已消费（父组件负责 preventDefault/stopPropagation）。
// 浏览态下 Space 勾选、Ctrl/Cmd+Enter 确认；搜索态不拦截空格（输入会自然打断 @ 提及）。
function handleKey(e: KeyboardEvent): boolean {
  if (e.key === 'Escape' || e.isComposing || e.keyCode === 229) return false
  if (e.key === 'ArrowUp' || e.key === 'ArrowDown') {
    moveActive(e.key === 'ArrowDown' ? 1 : -1)
    return true
  }
  if ((e.key === 'Enter' || e.key === 'Tab') && !e.isComposing && e.keyCode !== 229) {
    if (stage.value === 'dirpath' && (e.ctrlKey || e.metaKey)) {
      confirmSelection()
      return true
    }
    selectActive()
    return true
  }
  if (e.key === ' ' && stage.value === 'dirpath') {
    toggleActive()
    return true
  }
  return false
}
function scrollActive() {
  const el = scrollBox.value?.querySelector('.orp-item.active, .orp-row.active') as HTMLElement | null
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

// ---- 目录：文件浏览器 ----
const dirHostID = ref<number>(props.defaultHostId || props.hosts[0]?.id || 0)
const dirPath = ref('')
const dirData = ref<DirListing | null>(null)
const dirLoading = ref(false)
const dirError = ref('')
const pathInput = ref<HTMLInputElement | null>(null)
const roots = ref<string[]>([])
const sep = ref('/')
const firstRoot = computed(() => roots.value[0] || (sep.value === '\\' ? 'C:\\' : '/'))
let dirTimer: number | undefined
let dirSeq = 0
let applyingPath = false // loadDirs 回填输入框时抑制 watch，避免同一路径重复请求

const stripTrail = (p: string) => p.replace(/[\\/]+$/, '')
const isDriveRoot = (p: string) => /^[A-Za-z]:$/.test(stripTrail(p))
const sameOrUnder = (p: string, root: string) => {
  const rc = stripTrail(root)
  if (!rc) return p.startsWith('/')
  return p === rc || p.startsWith(rc + sep.value)
}

// 浏览定位：exact 时当前路径就是目录；前缀补全/文件时用父目录做面包屑。
const cwd = computed(() => {
  const d = dirData.value
  if (!d) return dirPath.value.trim() || firstRoot.value
  if (d.isFile) return d.parent || firstRoot.value
  return d.exact ? (d.path || firstRoot.value) : (d.parent || firstRoot.value)
})
// 当前可浏览起点：fileRoots 场景取包含当前路径的最近根，否则就是盘符/根。
const currentRoot = computed(() => {
  const p = cwd.value || ''
  const hit = roots.value.filter(r => sameOrUnder(p, r))
  return hit.sort((a, b) => b.length - a.length)[0] || firstRoot.value
})
const rootLabel = computed(() => currentRoot.value || firstRoot.value)
const pathPlaceholder = computed(() => t('opsagentui.refPicker.pathPlaceholder', {
  example: sep.value === '\\' ? 'C:\\Users' : '/opt/a',
}))
// 上级目录：越过可浏览起点（Windows 盘符 / Agent fileRoots）就不显示。
const upTarget = computed(() => {
  const p = String(cwd.value || '')
  const root = currentRoot.value
  if (!p || !root) return ''
  const rc = stripTrail(root)
  if (p === root || p === rc) return ''
  const parent = stripTrail(p).replace(/[\\/][^\\/]+$/, '')
  if (!parent) return ''
  if (parent === sep.value) return rc ? '' : parent // Unix 根下的一级目录仍可回到 /
  if (parent === rc) return root
  if (rc && !parent.startsWith(rc + sep.value)) return ''
  return parent
})
const parentPath = computed(() => upTarget.value)
const crumbs = computed(() => {
  const raw = String(cwd.value || '')
  const out: { label: string; path: string }[] = [{ label: rootLabel.value, path: rootLabel.value }]
  const winDrive = /^[A-Za-z]:/.test(raw)
  const parts = raw.split(/[\\/]+/).filter(Boolean)
  let acc = ''
  if (winDrive) acc = (parts.shift() || '') + sep.value
  const rc = stripTrail(rootLabel.value)
  const fsRoot = !rc || isDriveRoot(rootLabel.value)
  for (const name of parts) {
    acc = acc ? stripTrail(acc) + sep.value + name : sep.value + name
    if (fsRoot) { out.push({ label: name, path: acc }); continue }
    if (acc === rc) continue // fileRoots 根自身已由首段代表
    if (acc.startsWith(rc + sep.value)) out.push({ label: name, path: acc })
  }
  return out
})
const rows = computed<BrowseRow[]>(() => {
  const d = dirData.value
  if (!d) return []
  const out: BrowseRow[] = []
  if (upTarget.value) out.push({ type: 'parent' })
  if (d.exact && d.path) out.push({ type: 'exact' })
  if (d.isFile && d.path) out.push({ type: 'exact-file' })
  for (const e of d.entries || []) out.push({ type: 'entry', entry: e })
  return out
})
const pathInputWatch = () => {
  if (applyingPath) { applyingPath = false; return }
  active.value = 0
  clearTimeout(dirTimer)
  dirTimer = window.setTimeout(loadDirs, 180)
}

const maxSelect = computed(() => props.maxSelect ?? 8)
const selected = ref<OpsRef[]>([])
const limitHint = ref('')

function hostName() {
  return dirData.value?.hostName || props.hosts.find(x => x.id === dirHostID.value)?.name || '#' + dirHostID.value
}
function pathRef(kind: 'dir' | 'file', p: string): OpsRef {
  return { kind, hostId: dirHostID.value, path: p, label: `${hostName()}:${p}` }
}
function entryRef(e: DirEntry): OpsRef {
  return pathRef(e.isDir ? 'dir' : 'file', e.path)
}
const exactDirRef = computed(() => pathRef('dir', dirData.value?.path || ''))
const exactFileRef = computed(() => pathRef('file', dirData.value?.path || ''))
function refKey(r: OpsRef) {
  return `${r.kind}:${r.hostId}:${r.path}`
}
function isSelected(r: OpsRef) {
  return selected.value.some(x => refKey(x) === refKey(r))
}
function toggleRef(r: OpsRef) {
  if (!r.path || !r.hostId) return
  const key = refKey(r)
  if (selected.value.some(x => refKey(x) === key)) {
    selected.value = selected.value.filter(x => refKey(x) !== key)
    limitHint.value = ''
    return
  }
  const max = maxSelect.value
  if (max <= 0 || selected.value.length >= max) {
    limitHint.value = t('opsagentui.refPicker.limitReached')
    return
  }
  limitHint.value = ''
  selected.value = [...selected.value, r]
}
function toggleEntry(e: DirEntry) {
  toggleRef(entryRef(e))
}
// 行点击不勾选（勾选只认复选框）：文件夹行=进入该目录，文件行不响应。
function onEntryRowClick(e: DirEntry) {
  if (e.isDir) navigateTo(e.path)
}
function toggleActive() {
  if (stage.value !== 'dirpath') return
  const row = rows.value[active.value]
  if (!row) return
  if (row.type === 'exact') { toggleRef(exactDirRef.value); return }
  if (row.type === 'exact-file') { toggleRef(exactFileRef.value); return }
  if (row.type === 'entry') toggleEntry(row.entry)
}
function clearSelection() {
  selected.value = []
  limitHint.value = ''
}
function confirmSelection() {
  if (!selected.value.length) return
  emit('pick', selected.value.slice())
}
function resetBrowse() {
  dirData.value = null
  dirError.value = ''
  roots.value = []
  sep.value = '/'
  if (dirPath.value !== '') {
    applyingPath = true
    dirPath.value = ''
  }
}
function onHostChange() {
  selected.value = []
  limitHint.value = ''
  active.value = 0
  resetBrowse()
  void loadDirs()
}
function rowKey(row: BrowseRow) {
  if (row.type === 'entry') return 'e:' + row.entry.path
  return row.type
}

function enterDirPath(hostID?: number) {
  if (hostID) dirHostID.value = hostID
  else if (!props.hosts.some(h => h.id === dirHostID.value)) {
    dirHostID.value = props.defaultHostId && props.hosts.some(h => h.id === props.defaultHostId)
      ? props.defaultHostId
      : (props.hosts[0]?.id || 0)
  }
  if (!dirHostID.value) { enterDirHosts(); return }
  stage.value = 'dirpath'
  active.value = 0
  resetBrowse()
  nextTick(() => { pathInput.value?.focus() })
  void loadDirs()
}
function backToSearch() {
  stage.value = 'search'
  emit('search')
  nextTick(() => scrollBox.value?.scrollTo({ top: 0 }))
}
function ensureDir(p: string): string {
  const trimmed = String(p || '').replace(/[\\/]+$/, '')
  return trimmed === '' ? sep.value : trimmed + sep.value
}
function navigateTo(p: string) {
  if (!p) return
  const dir = ensureDir(p)
  if (dirPath.value === dir) {
    void loadDirs()
  } else {
    dirPath.value = dir
  }
  nextTick(() => pathInput.value?.focus())
}
function goParent() {
  if (upTarget.value) navigateTo(upTarget.value)
}
// 路径框回车：先取一次最新目录（避免 180ms 防抖期间按回车用到旧列表），再执行当前行动作。
async function onPathEnter(e: KeyboardEvent) {
  if (e.ctrlKey || e.metaKey) { confirmSelection(); return }
  clearTimeout(dirTimer)
  await loadDirs()
  selectActive()
}
function defaultActiveIndex() {
  const rs = rows.value
  if (!rs.length) return 0
  // 完整路径（目录/文件）默认落在「引用当前目录/此文件」行：回车=勾选，不误进第一个子项；
  // 前缀补全则默认落在第一个候选，回车可直接进入。
  if (dirData.value?.exact || dirData.value?.isFile) {
    const exact = rs.findIndex(r => r.type === 'exact' || r.type === 'exact-file')
    if (exact >= 0) return exact
  }
  const entry = rs.findIndex(r => r.type === 'entry')
  if (entry >= 0) return entry
  return 0
}
async function loadDirs() {
  if (!dirHostID.value) return
  dirLoading.value = true
  dirError.value = ''
  const my = ++dirSeq
  const raw = dirPath.value.trim()
  try {
    const r = await getQuiet<DirListing>(
      `/api/opsagent/refs/dirs?hostId=${dirHostID.value}&path=${encodeURIComponent(raw)}&limit=300`,
    )
    if (my !== dirSeq) return
    dirData.value = r
    sep.value = r.sep || (String(r.path || '').includes('\\') ? '\\' : '/')
    if (Array.isArray(r.roots) && r.roots.length) roots.value = r.roots
    // 初始空路径从主机返回的起点（Windows 盘符 / Unix 根）回填输入框；用户正在输入前缀时不改写。
    if (raw === '' && dirPath.value === '' && r.path) {
      applyingPath = true
      dirPath.value = r.exact ? ensureDir(r.path) : r.path
    }
    active.value = defaultActiveIndex()
    nextTick(() => { scrollBox.value?.scrollTo({ top: 0 }); scrollActive() })
  } catch (e: any) {
    if (my !== dirSeq) return
    dirData.value = null
    dirError.value = e?.response?.data?.error || t('opsagentui.refPicker.readDirFailed')
  } finally {
    if (my === dirSeq) dirLoading.value = false
  }
}
watch(dirPath, pathInputWatch)

defineExpose({ moveActive, selectActive, handleKey })
</script>

<style scoped>
.orp {
  position: absolute; left: 0; right: 0; bottom: calc(100% + 6px); z-index: 30;
  display: flex; flex-direction: column; max-height: 400px;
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
.orp-head-spin { font-size: 12px; color: #1677ff; flex-shrink: 0; }
.orp-host {
  margin-left: auto; max-width: 180px; font-size: 11.5px; font-family: inherit;
  border: 1px solid var(--border-card, rgba(128,128,128,.25)); border-radius: 6px;
  background: transparent; color: var(--color-ink); padding: 2px 4px;
}
.orp-crumbs {
  display: flex; align-items: center; gap: 1px; padding: 6px 12px 0;
  overflow-x: auto; flex-shrink: 0; white-space: nowrap;
}
.orp-crumb {
  border: none; background: transparent; cursor: pointer; font-family: inherit;
  display: inline-flex; align-items: center; gap: 3px;
  font-size: 11.5px; color: var(--color-slate); padding: 2px 5px; border-radius: 5px;
  max-width: 130px; overflow: hidden; text-overflow: ellipsis; flex-shrink: 0;
}
.orp-crumb:hover { background: rgba(22,119,255,.1); color: #1677ff; }
.orp-crumb.cur { color: var(--color-ink); font-weight: 600; }
.orp-crumb-txt { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.orp-crumb-sep { color: var(--color-slate); opacity: .5; font-size: 10px; flex-shrink: 0; }
.orp-roots { display: flex; flex-wrap: wrap; gap: 6px; padding: 6px 12px 0; flex-shrink: 0; }
.orp-root {
  border: 1px solid var(--border-card, rgba(128,128,128,.28)); background: transparent;
  color: var(--color-ink); border-radius: 6px; padding: 1px 7px; font-size: 11px;
  font-family: ui-monospace, Consolas, monospace; cursor: pointer;
}
.orp-root:hover { border-color: #8b5cf6; color: #8b5cf6; }
.orp-root.active { border-color: #8b5cf6; color: #8b5cf6; background: rgba(139,92,246,.12); }
.orp-input {
  margin: 6px 12px 0; padding: 7px 10px; font-size: 12.5px; font-family: ui-monospace, Consolas, monospace;
  border: 1px solid var(--border-card, rgba(128,128,128,.28)); border-radius: 7px;
  background: transparent; color: var(--color-ink); outline: none; flex-shrink: 0;
}
.orp-input:focus { border-color: #1677ff; box-shadow: 0 0 0 2px rgba(22,119,255,.12); }
.orp-scroll { flex: 1 1 auto; min-height: 0; overflow-y: auto; padding: 5px 6px 7px; }
.orp-group { font-size: 10.5px; color: var(--color-slate); padding: 6px 8px 3px; }
.orp-item {
  width: 100%; display: flex; align-items: center; gap: 8px; text-align: left;
  border: none; background: transparent; border-radius: 7px; padding: 6px 8px;
  cursor: pointer; font-family: inherit; color: var(--color-ink); min-width: 0;
}
.orp-item.active { background: rgba(22,119,255,.1); }
.orp-row {
  width: 100%; display: flex; align-items: center; gap: 7px; text-align: left;
  border-radius: 7px; padding: 6px 8px; color: var(--color-ink);
  min-width: 0; user-select: none;
}
.orp-row.parent, .orp-row.navigable, .orp-row.clickable { cursor: pointer; }
.orp-row.active { background: rgba(22,119,255,.1); }
.orp-row.sel { background: rgba(22,119,255,.06); }
.orp-row.sel.active { background: rgba(22,119,255,.14); }
.orp-row.parent { color: var(--color-slate); }
.orp-check {
  flex-shrink: 0; width: 14px; height: 14px; border-radius: 4px; cursor: pointer;
  border: 1px solid var(--border-card, rgba(128,128,128,.4));
  display: inline-grid; place-items: center; font-size: 9px; color: #fff;
}
.orp-check:hover { border-color: #1677ff; }
.orp-check.on:hover { border-color: #1677ff; background: #0e63e0; }
.orp-check.on { background: #1677ff; border-color: #1677ff; }
.orp-check.blank { border: none; background: transparent; cursor: default; }
.orp-ico { flex-shrink: 0; font-size: 13px; color: var(--color-slate); }
.orp-ico.app { color: #1677ff; }
.orp-ico.site { color: #22c55e; }
.orp-ico.host { color: #f59e0b; }
.orp-ico.dir { color: #8b5cf6; }
.orp-ico.file { color: #0ea5e9; }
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
.orp-enter {
  flex-shrink: 0; width: 22px; height: 22px; border: none; border-radius: 5px; padding: 0;
  background: transparent; display: inline-grid; place-items: center; cursor: pointer;
  color: var(--color-slate); font-size: 11px;
}
.orp-enter:hover { background: rgba(139,92,246,.14); color: #8b5cf6; }
.orp-foot {
  display: flex; align-items: center; flex-wrap: wrap; gap: 6px 8px; padding: 8px 12px;
  border-top: 1px solid var(--border-card, rgba(128,128,128,.16));
  flex-shrink: 0; background: var(--surface-card, #fff);
}
.orp-sel-count { font-size: 11.5px; color: var(--color-ink); font-weight: 600; }
.orp-foot-link {
  border: none; background: transparent; color: #1677ff; cursor: pointer;
  font-size: 11px; padding: 2px 4px; font-family: inherit;
}
.orp-foot-hint { font-size: 10.5px; color: #ef4444; }
.orp-spacer { flex: 1; }
.orp-foot-btn {
  border: 1px solid var(--border-card, rgba(128,128,128,.28)); background: transparent;
  color: var(--color-ink); border-radius: 7px; padding: 4px 11px; font-size: 12px;
  cursor: pointer; font-family: inherit;
}
.orp-foot-btn:hover { border-color: #1677ff; color: #1677ff; }
.orp-foot-btn.primary { background: #1677ff; border-color: #1677ff; color: #fff; }
.orp-foot-btn.primary:hover { background: #0e63e0; color: #fff; }
.orp-foot-btn:disabled { opacity: .45; cursor: not-allowed; }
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
  .orp { max-height: 320px; }
  .orp-hint { display: none; }
  .orp-name { max-width: 80%; }
}
</style>