<template>
  <a-modal :open="open" :title="title || defaultTitle" :width="640" :footer="null" @cancel="close">
    <div v-if="roots.length > 1" class="fb-roots">
      <a-tag
        v-for="r in roots" :key="r" class="fb-root" :class="{ active: r === currentPath }"
        @click="browse(r)"
      >{{ r }}</a-tag>
    </div>
    <a-breadcrumb style="margin-bottom: 10px">
      <a-breadcrumb-item>
        <a @click="browse(rootLabel)">{{ rootLabel }}</a>
      </a-breadcrumb-item>
      <a-breadcrumb-item v-for="(seg, i) in segments" :key="i">
        <a @click="browse(seg.path)">{{ seg.name }}</a>
      </a-breadcrumb-item>
    </a-breadcrumb>
    <a-alert v-if="error" type="warning" show-icon :message="error" style="margin-bottom: 10px" />
    <a-spin :spinning="loading">
      <div class="fb-list" ref="listRef">
        <div v-if="!entries.length && !loading && !error" class="dim" style="padding: 16px; text-align: center">{{ t('components.fileBrowser.empty') }}</div>
        <div v-if="upTarget" class="fb-item" @click="browse(upTarget)">
          <ArrowUpOutlined />
          <span style="margin-left: 8px">{{ t('components.fileBrowser.parent') }}</span>
        </div>
        <div
          v-for="e in entries"
          :key="e.name"
          class="fb-item"
          :class="{ selected: !e.isDir && selected === e.name }"
          @click="onEntryClick(e)"
        >
          <FolderOutlined v-if="e.isDir" style="color: var(--color-corporate-blue)" />
          <FileOutlined v-else />
          <span style="margin-left: 8px">{{ e.name }}</span>
          <span v-if="e.isDir" class="dim fb-hint">{{ t('components.fileBrowser.enter') }}</span>
          <span v-else class="dim fb-meta">{{ fmtBytes(e.size) }} · {{ e.modTime }}</span>
        </div>
        <div v-if="truncated" class="dim" style="padding: 10px 12px; text-align: center">
          {{ t('components.fileBrowser.truncated', { n: entries.length }) }}
        </div>
      </div>
    </a-spin>
    <div style="margin-top: 12px; display: flex; gap: 8px">
      <a-input v-model:value="manualPath" :placeholder="manualPlaceholder" size="small" @press-enter="browse(manualPath)" />
      <a-button size="small" @click="browse(manualPath)">{{ t('components.fileBrowser.go') }}</a-button>
      <!-- 输入的是文件路径时「前往」只会报「无法读取目录」；直接回传输入值更符合预期 -->
      <a-button
        v-if="mode === 'any'" size="small" :disabled="!manualPath.trim()"
        :title="t('components.fileBrowser.useManualTip')" @click="useManualPath"
      >{{ t('components.fileBrowser.useManual') }}</a-button>
    </div>
    <div class="fb-foot">
      <span class="dim fb-current">{{ t('components.fileBrowser.current', { path: currentPath }) }}</span>
      <a-space>
        <a-button @click="close">{{ locate ? t('common.close') : t('common.cancel') }}</a-button>
        <!-- antd 的禁用按钮不派发鼠标事件，tooltip 需要外层 span 才能触发 -->
        <a-tooltip :title="confirmDisabledTip">
          <span style="display: inline-block">
            <a-button v-if="!locate" type="primary" :disabled="!!confirmDisabledTip" @click="confirmPick">{{ confirmLabel }}</a-button>
          </span>
        </a-tooltip>
      </a-space>
    </div>
  </a-modal>
</template>

<script setup lang="ts">
// FileBrowserModal 只读文件/目录选择弹窗。
// hostId 为空 → 浏览面板本机（GET /api/fs/browse）；hostId 非空 → 浏览该 Agent 主机
// （GET /api/hosts/:id/fs/browse，受 Agent fileRoots 约束）。
//
// mode：
//   file —— 只能选文件，未选中时「确定」禁用（避免点了没反应）；
//   any  —— 选中文件回传文件完整路径，未选文件时回传当前目录（目录传输/目标目录都用它）。
import { ref, computed, watch, nextTick } from 'vue'
import { useI18n } from 'vue-i18n'
import { getQuiet, fmtBytes } from '../api'
import { FolderOutlined, FileOutlined, ArrowUpOutlined } from '@ant-design/icons-vue'

const { t } = useI18n()

const props = withDefaults(defineProps<{
  open: boolean
  mode?: 'file' | 'any'
  title?: string
  hostId?: number | null
  // locate：只读定位模式——打开后直接定位到 initialPath（文件高亮、目录展开），
  // 不提供「确定」按钮（真正的文件操作在终端文件管理里）。
  locate?: boolean
  initialPath?: string
}>(), {
  mode: 'file',
  hostId: null,
  locate: false,
  initialPath: '',
})
const emit = defineEmits<{
  (e: 'update:open', v: boolean): void
  (e: 'picked', path: string, isDir: boolean): void
}>()

const currentPath = ref('')
const roots = ref<string[]>([])
const sep = ref('/')
const entries = ref<any[]>([])
const truncated = ref(false)
const loading = ref(false)
const error = ref('')
const selected = ref('')
const manualPath = ref('')

const firstRoot = computed(() => roots.value[0] || (sep.value === '\\' ? 'C:\\' : '/'))
// 根面包屑代表「当前所在的可浏览起点」：fileRoots 场景下就是最近的那个根，
// 而不是列表里的第一个（可能根本不包含当前路径）。
const rootLabel = computed(() => {
  const p = String(currentPath.value || '')
  const hit = roots.value.filter(r => p === r || p.startsWith(r.replace(/[\\/]+$/, '') + sep.value))
  return hit.sort((a, b) => b.length - a.length)[0] || firstRoot.value
})
const manualPlaceholder = computed(() =>
  props.hostId ? t('components.fileBrowser.placeholderHost') : t('components.fileBrowser.placeholderLocal')
)
const defaultTitle = computed(() => props.locate
  ? t('components.fileBrowser.titleLocate')
  : (props.mode === 'file' ? t('components.fileBrowser.titleFile') : t('components.fileBrowser.titleAny')))

// 上级目录：越过可浏览起点（Windows 盘符 / Agent fileRoots）就不显示，
// 否则点上去只会得到一个「目录不在允许范围内」的错误。
const upTarget = computed(() => {
  const p = String(currentPath.value || '')
  const root = rootLabel.value
  if (!p || !root) return ''
  const rootClean = root.replace(/[\\/]+$/, '')
  if (p === root || p === rootClean) return ''
  const parentPath = p.replace(/[\\/]+$/, '').replace(/[\\/][^\\/]+$/, '')
  if (!parentPath || parentPath === sep.value) return ''
  // 直接上级就是起点时返回带分隔符的根（如 C:\），否则服务端会收到非绝对路径 "C:"
  if (parentPath === rootClean) return root
  if (!parentPath.startsWith(rootClean + sep.value)) return ''
  return parentPath
})

// 分段：按 / 与 \ 统一切分，盘符（C:\）由根面包屑承担，避免出现非绝对路径的 "C:" 段
const segments = computed(() => {
  const raw = String(currentPath.value || '')
  const winDrive = /^[A-Za-z]:/.test(raw)
  const parts = raw.split(/[\\/]+/).filter(Boolean)
  let acc = ''
  if (winDrive) acc = (parts.shift() || '') + sep.value
  const segs: { name: string; path: string }[] = []
  for (const name of parts) {
    acc = acc ? acc.replace(/[\\/]+$/, '') + sep.value + name : sep.value + name
    segs.push({ name, path: acc })
  }
  // Agent fileRoots 场景根可能是 /data/incoming 这类多级路径：根标签已代表它，
  // 其自身及更上层的段都要去掉，否则点它们会落到 fileRoots 之外被拒。
  return segs.filter(seg => !roots.value.some(r => seg.path === r || r.startsWith(seg.path + sep.value)))
})

const joinPath = (dir: string, name: string) => {
  if (!dir) return name
  if (dir.endsWith('/') || dir.endsWith('\\')) return dir + name
  return dir + sep.value + name
}

const browse = async (p?: string) => {
  const target = (p || '').trim()
  loading.value = true
  error.value = ''
  try {
    const url = props.hostId ? `/api/hosts/${props.hostId}/fs/browse` : '/api/fs/browse'
    const r = await getQuiet<any>(url, { path: target })
    currentPath.value = r.path || target
    sep.value = r.sep || (String(r.path || '').includes('\\') ? '\\' : '/')
    if (Array.isArray(r.roots) && r.roots.length) roots.value = r.roots
    entries.value = Array.isArray(r.entries) ? r.entries : []
    truncated.value = !!r.truncated
    selected.value = ''
    manualPath.value = currentPath.value
  } catch (e: any) {
    error.value = String(e?.response?.data?.error || e?.message || t('components.fileBrowser.readFailed'))
  } finally {
    loading.value = false
  }
}

const onEntryClick = (e: any) => {
  if (e.isDir) {
    browse(joinPath(currentPath.value, e.name))
  } else {
    selected.value = e.name
  }
}

const confirmLabel = computed(() => {
  if (props.mode === 'file') return t('common.ok')
  // 目录/文件皆可：选中了文件就用文件完整路径
  return selected.value ? t('components.fileBrowser.pickFile') : t('components.fileBrowser.pickDir')
})

// 未选文件时给按钮加禁用与提示，而不是静默 return（用户会以为点了没反应）
const confirmDisabledTip = computed(() => {
  if (props.mode !== 'file' || selected.value) return ''
  return t('components.fileBrowser.needFile')
})

const confirmPick = () => {
  if (props.mode === 'file') {
    if (!selected.value) return
    emit('picked', joinPath(currentPath.value, selected.value), false)
  } else if (selected.value) {
    emit('picked', joinPath(currentPath.value, selected.value), false)
  } else {
    emit('picked', currentPath.value, true)
  }
  close()
}

// 手动输入的路径可能是文件也可能是目录：交给调用方（Agent stat 判定）处理类型，
// 这里只把「看起来是目录」的输入当作目录，用于给父组件一个合理初值。
const useManualPath = () => {
  const p = manualPath.value.trim()
  if (!p) return
  const isDir = p.endsWith('/') || p.endsWith('\\')
  emit('picked', p, isDir)
  close()
}

const close = () => emit('update:open', false)

const listRef = ref<HTMLElement | null>(null)

/** 定位到指定路径：目录直接展开；文件则停在父目录并选中、滚动到可见 */
const locateTarget = async (raw: string) => {
  const clean = String(raw || '').trim().replace(/[\\/]+$/, '')
  if (!clean) { await browse(''); return }
  const idx = Math.max(clean.lastIndexOf('/'), clean.lastIndexOf('\\'))
  let parent = idx > 0 ? clean.slice(0, idx) : (clean.startsWith('/') ? '/' : clean.slice(0, 3))
  if (parent.length === 2 && parent[1] === ':') parent += '\\'
  const base = idx > 0 ? clean.slice(idx + 1) : clean
  await browse(parent)
  if (error.value) return
  const hit = entries.value.find((e: any) => e.name === base)
  if (hit?.isDir) { await browse(clean); return }
  if (hit) {
    selected.value = base
    manualPath.value = joinPath(parent, base)
    await nextTick()
    listRef.value?.querySelector('.fb-item.selected')?.scrollIntoView({ block: 'nearest' })
    return
  }
  // 父目录里没有同名条目：当作目录展开，让后端给出真实错误（权限/不存在等）
  await browse(clean)
}

// 每次打开：有初始路径就定位过去，否则从起点重新开始，避免上次的深层路径让用户迷失
watch(() => [props.open, props.initialPath] as const, ([v]) => {
  if (v) {
    error.value = ''
    selected.value = ''
    manualPath.value = ''
    entries.value = []
    truncated.value = false
    roots.value = []
    sep.value = '/'
    if (props.initialPath) void locateTarget(props.initialPath)
    else void browse('')
  }
})
</script>

<style scoped>
.fb-roots { display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 10px; }
.fb-root { cursor: pointer; user-select: none; }
.fb-root.active { border-color: var(--color-corporate-blue); color: var(--color-corporate-blue); }
.fb-list {
  max-height: 320px;
  overflow: auto;
  border: 1px solid var(--border-card);
  border-radius: 6px;
}
.fb-item {
  display: flex;
  align-items: center;
  padding: 7px 12px;
  cursor: pointer;
  border-bottom: 1px solid var(--border-card);
}
.fb-item:last-child {
  border-bottom: none;
}
.fb-item:hover {
  background: var(--surface-canvas);
}
.fb-item.selected {
  background: var(--bg-selected);
}
.fb-meta {
  margin-left: auto;
  font-size: 12px;
  padding-left: 12px;
  color: var(--color-slate);
}
.fb-hint {
  margin-left: auto;
  font-size: 12px;
  color: var(--color-slate);
  opacity: 0;
}
.fb-item:hover .fb-hint {
  opacity: 1;
}
.fb-foot {
  margin-top: 14px;
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
}
.fb-current {
  font-size: 12px;
  word-break: break-all;
  color: var(--color-slate);
}
</style>
