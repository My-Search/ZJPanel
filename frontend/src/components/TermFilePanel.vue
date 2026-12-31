<template>
  <div ref="panelRef" class="fm-panel">
    <template v-if="hostId">
      <!-- ============ 列表视图 ============ -->
      <div v-if="!editing" class="fm-list"
        @dragover.prevent="onDragOver" @dragleave.prevent="onDragLeave"
        @drop.prevent="onDrop">
        <!-- 拖拽遮罩 -->
        <Transition name="fm-drop-fade">
          <div v-if="dragOver" class="fm-drop-overlay">
            <div class="fm-drop-hint">
              <UploadOutlined style="font-size: 36px" />
              <span>{{ t('terminal.file.uploadRelease', { path }) }}</span>
            </div>
          </div>
        </Transition>
        <!-- 头部：地址栏（我在哪）+ 工具栏（我能做什么），两组动作各归其位 -->
        <header class="fm-head">
          <!-- 地址栏：整行路径，末端内嵌「输入路径跳转」入口 -->
          <div class="fm-path">
            <template v-if="!pathEditing">
              <a-breadcrumb class="fm-crumb" :separator="sep">
                <a-breadcrumb-item>
                  <a class="fm-crumb-link fm-crumb-root" :title="t('terminal.file.root')" @click="nav(rootNavTarget)">
                    <HomeOutlined /> {{ t('terminal.file.root') }}
                  </a>
                </a-breadcrumb-item>
                <a-breadcrumb-item v-for="seg in pathSegs" :key="seg.path">
                  <a class="fm-crumb-link" :class="{ 'fm-crumb-cur': seg.path === path }" :title="seg.path"
                    @click="nav(seg.path)">{{ seg.name }}</a>
                </a-breadcrumb-item>
              </a-breadcrumb>
              <button type="button" class="fm-path-edit" :title="t('terminal.file.pathEdit')" :aria-label="t('terminal.file.pathEdit')"
                @click="startPathEdit">
                <FormOutlined />
              </button>
            </template>
            <a-input v-else ref="pathInputRef" v-model:value="pathInput" class="fm-path-input" size="small"
              :placeholder="pathPlaceholder" @press-enter="submitPath" @blur="pathEditing = false">
              <template #suffix><span class="fm-dim">{{ t('terminal.file.pathEnter') }}</span></template>
            </a-input>
          </div>

          <!-- 工具栏：导航组 | 新建组，右侧补当前条目数 -->
          <div class="fm-bar">
            <div class="fm-tools">
              <button type="button" class="fm-tool" :disabled="!canGoUp" :title="t('terminal.file.up')" :aria-label="t('terminal.file.up')"
                @click="goUp">
                <ArrowUpOutlined />
              </button>
              <button type="button" class="fm-tool" :class="{ 'is-busy': loading }" :title="t('common.refresh')" :aria-label="t('common.refresh')"
                @click="load">
                <ReloadOutlined />
              </button>
              <button type="button" class="fm-tool" :class="{ 'is-on': showHidden }"
                :title="showHidden ? t('terminal.file.hideHidden') : t('terminal.file.showHidden')"
                :aria-label="showHidden ? t('terminal.file.hideHidden') : t('terminal.file.showHidden')" @click="showHidden = !showHidden">
                <EyeInvisibleOutlined v-if="showHidden" /><EyeOutlined v-else />
              </button>
            </div>
            <span class="fm-rule"></span>
            <div class="fm-tools">
              <button type="button" class="fm-tool" :title="t('terminal.file.newFile')" :aria-label="t('terminal.file.newFile')" @click="promptNew('file')">
                <FileAddOutlined />
              </button>
              <button type="button" class="fm-tool" :title="t('terminal.file.newDir')" :aria-label="t('terminal.file.newDir')" @click="promptNew('dir')">
                <FolderAddOutlined />
              </button>
              <!-- 原 a-upload 会在触发器外再套一层 role="button"，形成按钮套按钮；
                   改为隐藏 file input + 自有按钮触发，避免嵌套交互元素 -->
              <input ref="fileInputRef" type="file" multiple class="fm-file-input" @change="onPickFiles" />
              <button type="button" class="fm-tool" :title="t('terminal.file.uploadHere')" :aria-label="t('terminal.file.uploadHere')"
                @click="pickFiles">
                <UploadOutlined />
              </button>
            </div>
            <span class="fm-grow"></span>
            <span class="fm-count">{{ t('terminal.file.count', { n: visibleEntries.length }) }}</span>
          </div>
        </header>

        <!-- 读取失败：不留上一目录的条目冒充当前目录，直接说明原因并给出重试/返回上级 -->
        <div v-if="error" class="fm-error">
          <WarningOutlined class="fm-error-ic" />
          <div class="fm-error-body">
            <div class="fm-error-path">{{ path }}</div>
            <div class="fm-error-text">{{ error }}</div>
          </div>
          <a-button size="small" @click="load">{{ t('common.retry') }}</a-button>
          <a-button size="small" :disabled="!canGoUp" @click="goUp">{{ t('terminal.file.up') }}</a-button>
        </div>

        <div v-else class="fm-table">
          <a-table :data-source="visibleEntries" :columns="cols" size="small" row-key="name" :pagination="false"
            :loading="loading" :custom-row="rowOps" :row-class-name="rowClass" table-layout="fixed">
            <template #bodyCell="{ column, record }">
              <template v-if="column.key === 'name'">
                <span class="fm-name" :title="record.perm ? `${record.name} · ${record.perm}` : record.name">
                  <FolderOutlined v-if="record.isDir" class="fm-ic-dir" />
                  <FileOutlined v-else class="fm-ic-file" />
                  <span class="fm-name-main">
                    <span class="fm-name-text">{{ record.name }}</span>
                    <!-- 窄面板收起大小/时间两列，改为名称下方的小字，信息不丢且不会横向溢出 -->
                    <span v-if="compact" class="fm-meta"
                      :title="`${record.isDir ? '—' : fmtBytes(record.size)} · ${fmtModTime(record.modTime)}`">
                      {{ record.isDir ? '—' : fmtBytes(record.size) }} · {{ fmtModTime(record.modTime) }}
                    </span>
                  </span>
                </span>
              </template>
              <template v-else-if="column.key === 'size'">
                <span v-if="record.isDir" class="fm-dim">—</span>
                <template v-else>{{ fmtBytes(record.size) }}</template>
              </template>
              <template v-else-if="column.key === 'modTime'">
                <span :title="fmtModTime(record.modTime)">{{ fmtModClock(record.modTime) }}</span>
              </template>
              <template v-else-if="column.key === 'act'">
                <a-dropdown :trigger="['click']">
                  <a-button size="small" type="text" :aria-label="t('terminal.file.more')" :title="t('terminal.file.more')">
                    <MoreOutlined />
                  </a-button>
                  <template #overlay>
                    <a-menu @click="({ key }: any) => rowAction(key as string, record)">
                      <a-menu-item v-if="!record.isDir" key="download">{{ t('terminal.file.download') }}</a-menu-item>
                      <a-menu-item v-if="!record.isDir" key="edit">{{ t('common.edit') }}</a-menu-item>
                      <a-menu-item key="rename">{{ t('terminal.file.rename') }}</a-menu-item>
                      <a-menu-item key="chmod">{{ t('terminal.file.chmod') }}</a-menu-item>
                      <a-menu-item key="zip">{{ t('terminal.file.zip') }}</a-menu-item>
                      <a-menu-item key="targz">{{ t('terminal.file.targz') }}</a-menu-item>
                      <a-menu-item v-if="isArchive(record.name)" key="decompress">{{ t('terminal.file.decompress') }}</a-menu-item>
                      <a-menu-item key="delete" danger>{{ record.isDir ? t('terminal.file.deleteWithChildren') : t('common.delete') }}</a-menu-item>
                    </a-menu>
                  </template>
                </a-dropdown>
              </template>
            </template>
          </a-table>
        </div>
      </div>

      <!-- ============ 编辑器视图 ============ -->
      <div v-else class="fm-editor">
        <div class="fm-bar fm-editor-bar">
          <a-button size="small" @click="closeEditor"><ArrowLeftOutlined /></a-button>
          <span class="fm-editor-name" :title="editing.path">{{ editing.path }}</span>
          <span v-if="editing.binary" class="fm-warn">{{ t('terminal.file.binaryWarn') }}</span>
          <span v-else-if="editing.truncated" class="fm-warn">{{ t('terminal.file.truncatedWarn') }}</span>
          <a-tag v-else-if="dirty" color="orange">{{ t('terminal.file.unsaved') }}</a-tag>
          <span class="fm-grow"></span>
          <a-button size="small" type="primary" :disabled="editing.binary || !dirty" @click="save">{{ editing.binary ? t('terminal.file.notEditable') : t('common.save') }}</a-button>
        </div>
        <div class="fm-editor-box">
          <AceEditor v-model="editing.content" :mode="editMode" :readonly="editing.binary || editing.truncated" />
        </div>
      </div>
    </template>
    <div v-else class="fm-empty">
      <a-empty :description="t('terminal.file.empty')" />
    </div>

    <!-- 输入弹窗（新建/重命名/权限） -->
    <a-modal v-model:open="prompt.open" :title="prompt.title" @ok="prompt.onOk" :width="420">
      <a-input v-model:value="prompt.value" :placeholder="prompt.placeholder" @press-enter="prompt.onOk" />
      <div v-if="prompt.hint" class="fm-dim fm-hint">{{ prompt.hint }}</div>
    </a-modal>

    <!-- 确认弹窗（删除等） -->
    <a-modal v-model:open="confirm.open" :title="confirm.title" :ok-text="t('common.confirm')" ok-type="danger" @ok="confirm.onOk" :width="420">
      <div class="fm-hint">{{ confirm.body }}</div>
    </a-modal>

    <!-- 上传进度弹窗 -->
    <a-modal v-model:open="uploadProgress.open" :title="t('terminal.file.uploading')" :closable="false" :maskClosable="false"
      :footer="null" :width="420">
      <div class="fm-upload-progress">
        <a-progress :percent="uploadProgress.percent" :status="uploadProgress.failed ? 'exception' : 'active'" size="small" />
        <div class="fm-upload-detail">
          <span>{{ t('terminal.file.uploadCount', { current: uploadProgress.current, total: uploadProgress.total }) }}</span>
          <span v-if="uploadProgress.currentName" class="fm-dim fm-upload-name">{{ uploadProgress.currentName }}</span>
        </div>
        <div v-if="uploadProgress.failed" class="fm-upload-fail">
          {{ t('terminal.file.uploadFailed', { n: uploadProgress.failCount }) }}
        </div>
      </div>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { get, getQuiet, post, upload } from '../api'
import { fmtBytes, fmtDateTime, fmtShortClock } from '../utils/format'
import { cleanPath } from '../utils/posixPath'
import {
  ArrowUpOutlined, ReloadOutlined, EyeOutlined, EyeInvisibleOutlined, FileAddOutlined,
  FolderAddOutlined, UploadOutlined, FolderOutlined, FileOutlined, MoreOutlined,
  ArrowLeftOutlined, FormOutlined, HomeOutlined, WarningOutlined,
} from '@ant-design/icons-vue'
import AceEditor from './AceEditor.vue'

interface FEntry { name: string; path?: string; size: number; perm: string; mode: string; modTime: string; isDir: boolean }

const props = defineProps<{ hostId: number | null; initialPath?: string; initialSeq?: number; initialHostId?: number | null }>()
const { t } = useI18n()

const panelRef = ref<HTMLElement | null>(null)
// 面板可用宽度：文件面板可拖宽（最窄 320px），窄窗口下还会整栏覆盖，
// 列布局必须跟着实际宽度走，否则固定列宽会把最右侧「操作」列挤出可视区。
const panelW = ref(999) // 初次测量前按宽布局渲染，避免闪一下
const compact = computed(() => panelW.value < 380)
let panelRo: ResizeObserver | null = null
const measure = () => { if (panelRef.value) panelW.value = panelRef.value.clientWidth }
onMounted(() => {
  measure()
  panelRo = new ResizeObserver(measure)
  if (panelRef.value) panelRo.observe(panelRef.value)
})
onUnmounted(() => { panelRo?.disconnect(); panelRo = null })

const path = ref('')
const sep = ref('/')
const roots = ref<string[]>(['/'])
const curParent = ref('')
const entries = ref<FEntry[]>([])
// 外部跳转（Agent 消息入口）指定要定位的条目：进入所在目录后高亮并滚动到可见
const highlight = ref('')
const loading = ref(false)
const error = ref('')
const showHidden = ref(false)
const pathEditing = ref(false)
const pathInput = ref('')
const pathInputRef = ref()
const editing = ref<{ path: string; content: string; original: string; binary: boolean; truncated: boolean } | null>(null)

const prompt = ref<{ open: boolean; title: string; placeholder: string; hint: string; value: string; onOk: () => void }>(
  { open: false, title: '', placeholder: '', hint: '', value: '', onOk: () => {} })
const confirm = ref<{ open: boolean; title: string; body: string; onOk: () => void }>(
  { open: false, title: '', body: '', onOk: () => {} })

const api = (p: string) => `/api/sftp/hosts/${props.hostId}${p}`

// ---- 跨平台路径工具（sep 由后端按目标机平台下发；posixPath.ts 仅保留 Unix 语义） ----
const isWinStr = (p: string) => sep.value === '\\' || /^[a-zA-Z]:[\\/]/.test(p || '') || (p || '').includes('\\')
const cleanLocal = (raw: unknown) => {
  const s = String(raw ?? '').replace(/[\u200b-\u200f\u2060\ufeff]/g, '').trim()
  if (isWinStr(s)) {
    const parts = s.replace(/\//g, '\\').split('\\').map(x => x.trim()).filter(Boolean)
    if (!parts.length) return ''
    return /^[a-zA-Z]:$/.test(parts[0]) ? parts.join('\\').replace(/^([a-zA-Z]:)$/, '$1\\') : parts.join('\\')
  }
  return cleanPath(s)
}
const collapseLocal = (p: string) => cleanLocal(p) || ''
const parentLocal = (p: string) => {
  const s = collapseLocal(p)
  if (s.includes('\\')) {
    const idx = s.lastIndexOf('\\')
    if (idx < 0) return ''
    if (idx === 2 && /^[a-zA-Z]:/.test(s)) return s.slice(0, 3) // C:\foo → C:\
    return s.slice(0, idx)
  }
  const idx = s.lastIndexOf('/')
  return idx <= 0 ? '/' : s.slice(0, idx)
}
const joinLocal = (dir: string, name: string) => {
  const d = String(dir || '')
  if (!d) return name
  if (sep.value !== '\\') return d === '/' ? '/' + name : d.replace(/\/+$/, '') + '/' + name
  const norm = d.replace(/\//g, '\\')
  return (norm.endsWith('\\') ? norm : norm + '\\') + name
}
const baseNameLocal = (p: string) => collapseLocal(p).split(/[\\/]/).filter(Boolean).pop() || ''
const rootNavTarget = computed(() => (roots.value.length > 1 ? '' : (roots.value[0] || '/')))
const canGoUp = computed(() => (sep.value === '\\' ? path.value !== '' : path.value !== '/'))
const pathPlaceholder = computed(() => (sep.value === '\\' ? 'C:\\Windows\\notepad.exe' : '/etc/nginx/nginx.conf'))

const pathSegs = computed(() => {
  const segs: { name: string; path: string }[] = []
  const cur = path.value
  if (!cur || cur === '/') return segs
  if (sep.value !== '\\') {
    let acc = ''
    for (const s of cur.split('/').filter(Boolean)) {
      acc += '/' + s
      segs.push({ name: s, path: acc })
    }
    return segs
  }
  const parts = cur.replace(/\//g, '\\').split('\\').filter(Boolean)
  if (!parts.length) return segs
  let acc = /^[a-zA-Z]:$/.test(parts[0]) ? parts[0] + '\\' : '\\' + parts[0]
  segs.push({ name: parts[0], path: acc })
  for (const s of parts.slice(1)) {
    acc = acc.endsWith('\\') ? acc + s : acc + '\\' + s
    segs.push({ name: s, path: acc })
  }
  return segs
})

/** 从 axios 错误里取一句能说清问题的文案（后端已本地化）。 */
const errText = (e: any, fallback: string) => String(e?.response?.data?.error || e?.message || fallback)

const startPathEdit = async () => { pathInput.value = path.value; pathEditing.value = true; await nextTick(); pathInputRef.value?.focus() }

// ---- 列表 ----
// 目录恒排前，其次按所点列排序
const cmpDir = (a: FEntry, b: FEntry) => (b.isDir ? 1 : 0) - (a.isDir ? 1 : 0)
const cols = computed(() => {
  const name = {
    title: t('common.name'), key: 'name',
    sorter: (a: FEntry, b: FEntry) => cmpDir(a, b) || a.name.localeCompare(b.name),
  }
  // 窄面板只留「名称（大小/时间并入名称行）+ 操作」，永不横向溢出
  if (compact.value) return [name, { key: 'act', width: 44 } as const]
  return [
    name,
    { title: t('terminal.file.size'), key: 'size', width: 76, align: 'right' as const, sorter: (a: FEntry, b: FEntry) => cmpDir(a, b) || a.size - b.size },
    { title: t('terminal.file.modified'), key: 'modTime', width: 100, align: 'right' as const, sorter: (a: FEntry, b: FEntry) => cmpDir(a, b) || a.modTime.localeCompare(b.modTime) },
    { key: 'act', width: 44 },
  ]
})

const visibleEntries = computed(() =>
  showHidden.value ? entries.value : entries.value.filter(e => !e.name.startsWith('.')))

// 每次请求带递增序号：慢网络下快速连点/定位与刷新并发时，
// 迟到的旧响应绝不能覆盖新目录——否则面包屑与列表会各说各话。
let loadSeq = 0
const load = async () => {
  const hid = props.hostId
  if (!hid) return
  const target = path.value
  const seq = ++loadSeq
  loading.value = true
  try {
    const query = target === '' && rootsOnlyPending ? { roots: 1 } : { path: target }
    rootsOnlyPending = false
    const r = await getQuiet<{ entries: FEntry[]; path?: string; parent?: string; roots?: string[]; sep?: string }>(api('/list'), query)
    if (seq !== loadSeq) return
    entries.value = r.entries || []
    if (r.sep) sep.value = r.sep
    if (Array.isArray(r.roots) && r.roots.length) roots.value = r.roots
    curParent.value = typeof r.parent === 'string' ? r.parent : ''
    if (typeof r.path === 'string') path.value = r.path
    error.value = ''
    // 刷新后目标条目已被删/改名：保留高亮会误导，直接清掉
    if (highlight.value && !entries.value.some(e => e.name === highlight.value)) highlight.value = ''
  } catch (e: any) {
    if (seq !== loadSeq) return
    // 关键：失败时不留上一目录的条目冒充当前目录
    entries.value = []
    highlight.value = ''
    error.value = errText(e, t('terminal.file.loadFailed'))
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

let rootsOnlyPending = false

const nav = (p: string) => {
  rootsOnlyPending = false
  if (isWinStr(p)) sep.value = '\\'
  path.value = collapseLocal(p)
  highlight.value = ''
  pathEditing.value = false
  error.value = ''
  void load()
}

// goUp 回上级：Windows 盘符根再向上进入盘符起点列表（后端 path=""），其余用后端返回的 parent。
const goUp = () => {
  if (sep.value === '\\' && curParent.value === '') {
    rootsOnlyPending = true
    path.value = ''
    void load()
    return
  }
  nav(curParent.value || parentLocal(path.value))
}

// 地址栏输入：文件路径也按「定位」处理（停在父目录并高亮），与消息里的路径行为一致
const submitPath = () => {
  pathEditing.value = false
  const v = pathInput.value.trim()
  if (v) void locate(v)
}

// ---- 外部路径定位（Agent 消息里的路径 → 终端文件管理） ----
// 先 stat 目标：目录直接进入，文件停在父目录并高亮；不存在/无权限时退回父目录并说明原因。
// 旧实现靠列父目录猜类型：符号链接目录会被当成文件，父目录不可读时还会把文件当目录打开。
const locate = async (raw: string) => {
  if (!props.hostId) return
  const clean = cleanLocal(raw)
  const seq = ++loadSeq
  if (!clean || clean === '/') { nav(clean || ''); return }
  loading.value = true
  error.value = ''
  try {
    const r = await getQuiet<{ stat: FEntry }>(api('/stat'), { path: clean })
    if (seq !== loadSeq) return
    loading.value = false
    if (r.stat?.isDir) { nav(clean); return }
    // 文件：进入所在目录并高亮该条目
    path.value = parentLocal(clean)
    highlight.value = baseNameLocal(clean)
    pathEditing.value = false
    await load()
    if (!error.value && !highlight.value) {
      message.warning(t('terminal.file.locateMiss', { path: clean }))
      return
    }
    await nextTick()
    panelRef.value?.querySelector('.fm-row-hit')?.scrollIntoView({ block: 'center', behavior: 'smooth' })
  } catch (e: any) {
    if (seq !== loadSeq) return
    loading.value = false
    // 目标打不开：面包屑不再停在打不开的路径上，退回父目录并把真实原因说清楚
    const parent = parentLocal(clean)
    if (parent !== clean) nav(parent)
    message.warning(t('terminal.file.locateFailed', { path: clean, error: errText(e, t('terminal.file.loadFailed')) }))
  }
}

const rowClass = (rec: FEntry) => (rec.name === highlight.value ? 'fm-row-hit' : '')

// 初始定位只对指定主机生效：之后用户手动切到其它主机标签时从默认起点开始，不用旧路径误导
const applyInitial = () => {
  if (!props.hostId) return
  sep.value = '/'
  roots.value = ['/']
  curParent.value = ''
  rootsOnlyPending = false
  const rawInit = (props.initialPath || '').trim()
  const p = rawInit ? cleanLocal(rawInit) : ''
  if (!p || (props.initialHostId && props.initialHostId !== props.hostId)) { nav(''); return }
  void locate(p)
}

watch(() => props.hostId, () => { editing.value = null; applyInitial() }, { immediate: true })
// 已在本主机时再次从外部定位：序号变化即重新定位（同一路径可重复点）
watch(() => props.initialSeq, () => {
  if (!props.hostId) return
  if (props.initialPath && (!props.initialHostId || props.initialHostId === props.hostId)) void locate(props.initialPath)
})

// rowOps: 双击进入目录 / 打开文件
const rowOps = (rec: FEntry) => ({
  onDblclick: () => { rec.isDir ? nav(joinLocal(path.value, rec.path || rec.name)) : openEditor(rec) },
})

const openEditor = async (rec: FEntry) => {
  try {
    const r = await get<{ read: { binary: boolean; content: string; size: number; truncated: boolean } }>(
      api('/read'), { path: joinLocal(path.value, rec.name) })
    const rd = r.read
    editing.value = {
      path: joinLocal(path.value, rec.name),
      content: rd.binary ? '' : rd.content,
      original: rd.binary ? '' : rd.content,
      binary: rd.binary, truncated: rd.truncated,
    }
    if (rd.binary) message.warning(t('terminal.file.binaryEditTip'))
  } catch { /* toast 由拦截器处理 */ }
}
const dirty = computed(() => !!editing.value && editing.value.content !== editing.value.original)
const editMode = computed(() => {
  const n = editing.value?.path.toLowerCase() || ''
  if (n.endsWith('.conf')) return 'nginx'
  if (/\.(sh|bash|zsh)$/.test(n)) return 'sh'
  if (/\.(yml|yaml)$/.test(n)) return 'yaml'
  if (/\.(html|htm|vue)$/.test(n)) return 'html'
  if (n.endsWith('.json')) return 'json'
  if (/\.(py|pyw)$/.test(n)) return 'python'
  if (/\.(ini|env|cfg|toml|service|cnf)$/.test(n)) return 'ini'
  if (/\.(md|markdown)$/.test(n)) return 'markdown'
  return 'text'
})
const save = async () => {
  if (!editing.value) return
  try {
    await post(api('/write'), { path: editing.value.path, content: editing.value.content })
    editing.value.original = editing.value.content
    message.success(t('terminal.file.savedRemote'))
  } catch { /* toast 由拦截器处理 */ }
}
const closeEditor = () => { editing.value = null }

// ---- 行操作 ----
const rowAction = (key: string, rec: FEntry) => {
  const full = joinLocal(path.value, rec.name)
  switch (key) {
    case 'download': {
      const a = document.createElement('a')
      a.href = api('/download') + `?path=` + encodeURIComponent(full)
      a.download = rec.name
      a.click()
      break
    }
    case 'edit': openEditor(rec); break
    case 'rename':
      prompt.value = {
        open: true, title: t('terminal.file.rename'), placeholder: rec.name, hint: full, value: rec.name,
        onOk: async () => {
          const np = joinLocal(path.value, prompt.value.value)
          if (np === full) return
          await post(api('/rename'), { from: full, to: np })
          prompt.value.open = false
          load()
        },
      }
      break
    case 'chmod':
      prompt.value = {
        open: true, title: t('terminal.file.chmod'), placeholder: rec.perm, hint: t('terminal.file.chmodHint', { path: full }), value: rec.perm,
        onOk: async () => {
          await post(api('/chmod'), { path: full, mode: prompt.value.value })
          prompt.value.open = false
          load()
        },
      }
      break
    case 'zip':
    case 'targz': {
      const dest = key === 'zip' ? full + '.zip' : full + '.tar.gz'
      message.loading({ content: t('terminal.file.compressing'), key: 'cmprs' })
      post(api('/compress'), { paths: [full], format: key, dest })
        .then(() => { message.success({ content: t('terminal.file.compressDone', { name: baseNameLocal(dest) }), key: 'cmprs' }); load() })
        .catch(() => message.error({ content: t('terminal.file.compressFailed'), key: 'cmprs' }))
      break
    }
    case 'decompress':
      message.loading({ content: t('terminal.file.decompressing'), key: 'cmprs' })
      post(api('/decompress'), { path: full, destDir: path.value })
        .then(() => { message.success({ content: t('terminal.file.decompressDone'), key: 'cmprs' }); load() })
        .catch(() => message.error({ content: t('terminal.file.decompressFailed'), key: 'cmprs' }))
      break
    case 'delete':
      confirm.value = {
        open: true, title: t('terminal.file.deleteTitle'),
        body: t('terminal.file.deleteBody', { name: rec.name, dirHint: rec.isDir ? t('terminal.file.deleteDirHint') : '' }),
        onOk: async () => {
          await post(api('/delete'), { paths: [full] })
          confirm.value.open = false
          load()
        },
      }
      break
  }
}
const isArchive = (n: string) => /\.(zip|tar\.gz|tgz)$/i.test(n)

// ---- 新建 ----
const promptNew = (kind: 'file' | 'dir') => {
  prompt.value = {
    open: true, title: kind === 'file' ? t('terminal.file.newFile') : t('terminal.file.newDir'),
    placeholder: kind === 'file' ? t('terminal.file.namePh') : t('terminal.file.dirNamePh'),
    hint: t('terminal.file.newLocation', { path: path.value }), value: '',
    onOk: async () => {
      const name = prompt.value.value.trim()
      if (!name) return
      const full = joinLocal(path.value, name)
      if (kind === 'file') {
        await post(api('/touch'), { path: full })
        prompt.value.open = false
        openEditor({ name, isDir: false } as FEntry)
        load()
      } else {
        await post(api('/mkdir'), { path: full })
        prompt.value.open = false
        load()
      }
    },
  }
}

// ---- 上传 ----
const fileInputRef = ref<HTMLInputElement | null>(null)
const pickFiles = () => fileInputRef.value?.click()
const onPickFiles = async (ev: Event) => {
  const input = ev.target as HTMLInputElement
  const files = Array.from(input.files || [])
  input.value = '' // 清空，保证下次能再次选中同一文件
  if (!files.length) return
  await uploadFiles(files.map(f => ({ file: f, relativePath: f.name })))
}

// ---- 上传进度 ----
const uploadProgress = ref({
  open: false, percent: 0, current: 0, total: 0,
  currentName: '', failed: false, failCount: 0,
})

/** 统一上传入口：接收 { file, relativePath } 数组，逐个上传并显示进度弹窗 */
const uploadFiles = async (items: { file: File; relativePath: string }[]) => {
  if (!items.length) return
  const prog = uploadProgress.value
  prog.open = true
  prog.total = items.length
  prog.current = 0
  prog.percent = 0
  prog.failed = false
  prog.failCount = 0
  prog.currentName = ''
  for (const item of items) {
    prog.current++
    prog.currentName = item.relativePath
    prog.percent = Math.round((prog.current - 1) / prog.total * 100)
    try {
      await upload(api('/upload') + `?path=` + encodeURIComponent(joinLocal(path.value, item.relativePath)), item.file)
    } catch {
      prog.failCount++
      prog.failed = true
    }
  }
  prog.percent = 100
  prog.currentName = ''
  // 短暂停留后关闭弹窗
  setTimeout(() => { prog.open = false }, prog.failed ? 1500 : 500)
  if (!prog.failed) {
    message.success(t('terminal.file.uploadOk', { n: prog.total }))
  } else {
    message.warning(t('terminal.file.uploadPartial', { ok: prog.total - prog.failCount, fail: prog.failCount }))
  }
  load()
}

// ---- 拖拽上传 ----
const dragOver = ref(false)
let dragLeaveTimer = 0

const onDragOver = (ev: DragEvent) => {
  clearTimeout(dragLeaveTimer)
  // 只在有文件拖入时激活（忽略纯文本拖拽等）
  if (ev.dataTransfer?.types.includes('Files')) {
    dragOver.value = true
  }
}
const onDragLeave = () => {
  // 子元素切换会连续触发 leave/enter，用短延迟防闪烁
  clearTimeout(dragLeaveTimer)
  dragLeaveTimer = window.setTimeout(() => { dragOver.value = false }, 80)
}
const onDrop = async (ev: DragEvent) => {
  clearTimeout(dragLeaveTimer)
  dragOver.value = false
  if (!ev.dataTransfer) return

  // 优先用 webkitGetAsEntry（支持文件夹递归遍历）
  const items = Array.from(ev.dataTransfer.items || [])
  const hasEntry = items.length > 0 && typeof items[0].webkitGetAsEntry === 'function'

  if (hasEntry) {
    const entryList: FileSystemEntry[] = []
    for (const item of items) {
      const entry = item.webkitGetAsEntry()
      if (entry) entryList.push(entry)
    }
    const collected = await collectEntries(entryList, '')
    if (collected.length) await uploadFiles(collected)
  } else {
    // 回退：只能拿到扁平文件（不支持文件夹）
    const files = Array.from(ev.dataTransfer.files || [])
    if (files.length) await uploadFiles(files.map(f => ({ file: f, relativePath: f.name })))
  }
}

/** 递归遍历 FileSystemEntry 树，收集全部文件及其相对路径 */
const collectEntries = async (
  entries: FileSystemEntry[], prefix: string,
): Promise<{ file: File; relativePath: string }[]> => {
  const result: { file: File; relativePath: string }[] = []
  for (const entry of entries) {
    const relPath = prefix ? prefix + '/' + entry.name : entry.name
    if (entry.isFile) {
      const file = await new Promise<File>((resolve, reject) =>
        (entry as FileSystemFileEntry).file(resolve, reject))
      result.push({ file, relativePath: relPath })
    } else if (entry.isDirectory) {
      const dirReader = (entry as FileSystemDirectoryEntry).createReader()
      const children = await readAllEntries(dirReader)
      const sub = await collectEntries(children, relPath)
      result.push(...sub)
    }
  }
  return result
}

/** readEntries 每次最多返回 100 条，需循环读取直至空 */
const readAllEntries = (reader: FileSystemDirectoryReader): Promise<FileSystemEntry[]> => {
  return new Promise((resolve, reject) => {
    const all: FileSystemEntry[] = []
    const readBatch = () => {
      reader.readEntries((batch) => {
        if (batch.length === 0) { resolve(all); return }
        all.push(...batch)
        readBatch()
      }, reject)
    }
    readBatch()
  })
}

// ---- 格式化 ----
// 远端 modTime 理论上可解析；异常字符串原样返回，避免显示 Invalid Date
const fmtModTime = (s: string) => (isNaN(new Date(s).getTime()) ? s : fmtDateTime(s))
// 列内用紧凑时钟（月-日 时:分），完整时间放 title：
// 完整格式约需 130px，会把最右侧操作列挤出可视区
const fmtModClock = (s: string) => (isNaN(new Date(s).getTime()) ? s : fmtShortClock(s))
// 供内嵌终端工具栏直接触发上传：打开当前目录的文件选择器
defineExpose({ pickFiles })
</script>

<style scoped>
.fm-panel { height: 100%; display: flex; flex-direction: column; overflow: hidden; font-size: 13px; min-width: 0; }
.fm-list, .fm-editor { flex: 1; min-height: 0; display: flex; flex-direction: column; position: relative; }

/* ---------- 头部：地址栏 + 工具栏 ---------- */
.fm-head { flex: none; padding-bottom: 10px; border-bottom: 1px solid var(--border-card); }

/* 目录读取失败：说清哪个路径、为什么，并给出重试/返回上级，不拿旧列表冒充 */
.fm-error {
  margin-top: 12px; padding: 10px 12px; display: flex; align-items: center; gap: 10px;
  border: 1px solid rgba(250, 140, 22, .45); border-radius: 8px; background: rgba(250, 140, 22, .08);
}
.fm-error-ic { flex: none; color: var(--color-warning, #fa8c16); font-size: 16px; }
.fm-error-body { flex: 1; min-width: 0; }
.fm-error-path { font-size: 12px; font-weight: 600; word-break: break-all; }
.fm-error-text { margin-top: 2px; font-size: 12px; color: var(--color-slate); word-break: break-all; }

/* 地址栏：像输入框的一行路径；「输入路径跳转」收进框内末端，不与路径争夺横向空间 */
.fm-path {
  display: flex; align-items: center; gap: 6px;
  height: 30px; margin-bottom: 8px; padding: 0 4px 0 10px;
  border: 1px solid var(--border-input); border-radius: var(--radius-inputs);
  background: var(--surface-card);
  transition: border-color var(--motion-fast), box-shadow var(--motion-fast);
}
.fm-path:focus-within { border-color: var(--color-action-blue); box-shadow: var(--focus-ring); }
.fm-crumb { flex: 1; min-width: 0; overflow-x: auto; white-space: nowrap; }
.fm-crumb :deep(.ant-breadcrumb) { font-size: 12px; }
.fm-crumb :deep(.ant-breadcrumb-separator) { color: var(--color-slate); opacity: .5; }
.fm-crumb :deep(.ant-breadcrumb-link a) { color: var(--color-slate); cursor: pointer; }
.fm-crumb :deep(.ant-breadcrumb-link a:hover) { color: var(--color-corporate-blue); }
/* 当前目录加重，其余为可点层级 */
.fm-crumb :deep(.ant-breadcrumb-link a.fm-crumb-cur) { color: var(--color-ink); font-weight: 600; }
.fm-crumb :deep(.ant-breadcrumb-link a.fm-crumb-cur:hover) { color: var(--color-corporate-blue); }
.fm-crumb :deep(.ant-breadcrumb-link a.fm-crumb-root) { display: inline-flex; align-items: center; gap: 5px; }
.fm-path-edit {
  flex: none; width: 24px; height: 24px; padding: 0; border: 0; border-radius: 6px;
  display: inline-flex; align-items: center; justify-content: center;
  background: transparent; color: var(--color-slate); cursor: pointer;
  transition: background var(--motion-fast), color var(--motion-fast);
}
.fm-path-edit:hover { background: rgba(128, 128, 128, .14); color: var(--color-ink); }
.fm-path-input { flex: 1; min-width: 0; }
.fm-path-input :deep(.ant-input) { height: 26px; padding: 0 4px; border: 0; background: transparent; box-shadow: none; }
.fm-path-input :deep(.ant-input:focus) { box-shadow: none; }

/* 工具栏：导航组与新建组之间一条竖线分组，动作权重一致 */
.fm-bar { display: flex; align-items: center; gap: 8px; }
.fm-tools { display: flex; align-items: center; gap: 2px; }
.fm-rule { flex: none; width: 1px; height: 16px; background: var(--border-input); }
.fm-grow { flex: 1; }
.fm-count { flex: none; color: var(--color-slate); font-size: 12px; font-variant-numeric: tabular-nums; }
.fm-file-input { display: none; }
/* 26px 方块图标按钮：图标是主视觉，去掉边框只留悬停底色，避免一排小药丸 */
.fm-tool {
  width: 26px; height: 26px; padding: 0; border: 0; border-radius: 6px;
  display: inline-flex; align-items: center; justify-content: center;
  background: transparent; color: var(--color-slate); font-size: 15px; cursor: pointer;
  transition: background var(--motion-fast), color var(--motion-fast);
}
.fm-tool:hover:not(:disabled) { background: rgba(128, 128, 128, .14); color: var(--color-ink); }
.fm-tool:active:not(:disabled) { background: rgba(128, 128, 128, .22); }
.fm-tool:disabled { opacity: .35; cursor: not-allowed; }
.fm-tool.is-on { background: var(--bg-selected); color: var(--color-corporate-blue); }
.fm-tool.is-on:hover { background: var(--bg-selected); color: var(--color-corporate-blue); }
.fm-tool.is-busy :deep(.anticon) { animation: fm-spin 1s linear infinite; }
@keyframes fm-spin { to { transform: rotate(360deg); } }

.fm-table { flex: 1; min-height: 0; overflow: auto; }
/* 面板最窄可到 320px：表格只给一个很小的下限宽度，宽度不足由列布局切换承担
   （见 compact），避免横向滚动把最右侧「操作」列挡在可视区外 */
.fm-table :deep(.ant-table-content > table) { min-width: 260px; }
/* 固定布局下长文件名不再挤压大小/时间列；整行 pointer，双击进入 */
.fm-table :deep(.ant-table-tbody > tr.ant-table-row) { cursor: pointer; }
.fm-table :deep(.ant-table-tbody > tr > td),
.fm-table :deep(.ant-table-thead > tr > th) { white-space: nowrap; }
/* 操作列只有一个 ⋯ 按钮：收紧内边距，保证窄面板下按钮不被单元格挤掉 */
.fm-table :deep(.ant-table-tbody > tr > td:last-child),
.fm-table :deep(.ant-table-thead > tr > th:last-child) { padding-left: 4px; padding-right: 4px; }
.fm-table :deep(.ant-table-tbody > tr:hover > td) { background: rgba(128, 128, 128, .13); }
/* 外部路径定位命中行：高亮 + 一次闪动，告诉用户“就是这一行” */
.fm-table :deep(.ant-table-tbody > tr.fm-row-hit > td) { background: rgba(22, 119, 255, .16) !important; }
.fm-table :deep(.ant-table-tbody > tr.fm-row-hit .fm-name-text) { color: var(--color-action-blue, #1677ff); font-weight: 600; }
.fm-table :deep(.ant-table-tbody > tr.fm-row-hit) { animation: fmRowHit 1.1s ease; }
@keyframes fmRowHit { 0% { box-shadow: inset 0 0 0 2px rgba(22, 119, 255, .55); } 100% { box-shadow: inset 0 0 0 0 rgba(22, 119, 255, 0); } }
.fm-name { display: flex; align-items: center; gap: 6px; max-width: 100%; min-width: 0; }
.fm-name-main { display: flex; flex-direction: column; min-width: 0; line-height: 1.35; }
.fm-name-text { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
/* 窄面板下并入名称行的大小/时间小字：整行仍单行截断，不撑破列宽 */
.fm-meta { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--color-slate); font-size: 11px; font-variant-numeric: tabular-nums; }
.fm-ic-dir { flex: none; color: var(--color-warning, #faad14); }
.fm-ic-file { flex: none; color: var(--color-slate); }
.fm-editor-bar { gap: 8px; display: flex; align-items: center; }
.fm-editor-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-weight: 600; }
.fm-warn { color: var(--color-warning, #fa8c16); font-size: 12px; }
.fm-editor-box { flex: 1; min-height: 0; border: 1px solid rgba(128,128,128,.25); border-radius: 6px; overflow: hidden; }
.fm-empty { flex: 1; display: flex; align-items: center; justify-content: center; }
.fm-dim { color: var(--color-slate); font-size: 12px; }
.fm-hint { color: var(--color-slate); font-size: 12px; margin-top: 8px; word-break: break-all; }

/* ---------- 拖拽上传遮罩 ---------- */
.fm-drop-overlay {
  position: absolute; inset: 0; z-index: 20;
  display: flex; align-items: center; justify-content: center;
  background: rgba(var(--color-action-blue-rgb, 24, 144, 255), .08);
  border: 2px dashed var(--color-action-blue, #1890ff);
  border-radius: 8px; pointer-events: none;
}
.fm-drop-hint {
  display: flex; flex-direction: column; align-items: center; gap: 8px;
  color: var(--color-action-blue, #1890ff); font-size: 14px; font-weight: 500;
}
.fm-drop-fade-enter-active, .fm-drop-fade-leave-active { transition: opacity .15s ease; }
.fm-drop-fade-enter-from, .fm-drop-fade-leave-to { opacity: 0; }

/* ---------- 上传进度弹窗 ---------- */
.fm-upload-progress { padding: 4px 0; }
.fm-upload-detail { display: flex; align-items: center; gap: 10px; margin-top: 6px; font-size: 13px; }
.fm-upload-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.fm-upload-fail { margin-top: 6px; color: var(--color-error, #ff4d4f); font-size: 12px; }
</style>
