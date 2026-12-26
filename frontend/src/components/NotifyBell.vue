<template>
  <a-popover
    v-model:open="popOpen"
    trigger="click"
    placement="bottomRight"
    :overlay-style="{ maxWidth: '420px' }"
    @open-change="onPopChange"
  >
    <template #content>
      <div ref="panelRef" class="nb-panel">
        <div class="nb-head">
          <b>{{ t('components.notify.title') }}</b>
          <a @click.prevent="doMarkAll" class="nb-link">{{ t('components.notify.markAllRead') }}</a>
          <a @click.prevent="openSettings" class="nb-link">{{ t('components.notify.settings') }}</a>
        </div>
        <!-- 未读 / 已读分 tab：各 tab 按需加载，互不牵连 -->
        <div class="nb-tabs" role="tablist">
          <button type="button" role="tab" class="nb-tab" :class="{ on: tab === 'unread' }" @click="switchTab('unread')">
            {{ t('components.notify.tabUnread') }}<span v-if="notify.unread" class="nb-tab-n">{{ notify.unread }}</span>
          </button>
          <button type="button" role="tab" class="nb-tab" :class="{ on: tab === 'read' }" @click="switchTab('read')">{{ t('components.notify.tabRead') }}</button>
        </div>
        <a-spin :spinning="loading">
          <div class="nb-list">
            <div v-if="!displayList.length" class="nb-empty">
              {{ tab === 'unread' ? t('components.notify.emptyUnread') : t('components.notify.emptyRead') }}
            </div>
            <div
              v-for="it in displayList"
              :key="it.id"
              class="nb-item"
              :class="{ unread: !it.readAt }"
              :title="t('components.notify.openDetail')"
              @click="openDetail(it)"
            >
              <span class="nb-dot" :class="it.level" :title="levelText(it.level)"></span>
              <div class="nb-main">
                <div class="nb-title">
                  <span class="nb-type">{{ it.type }}</span>
                  {{ it.title }}
                </div>
                <div v-if="it.body" class="nb-body">{{ it.body }}</div>
                <div class="nb-time">{{ fmtTime(it.createdAt) }} · {{ it.source }}</div>
              </div>
              <RightOutlined class="nb-item-arrow" />
            </div>
          </div>
        </a-spin>
      </div>
    </template>
    <span ref="bellWrap">
      <a-badge :count="notify.unread" :offset="[-2, 4]" size="small">
        <a-button type="text" class="bell-btn" :title="t('components.notify.title')">
          <BellOutlined />
        </a-button>
      </a-badge>
    </span>
  </a-popover>

  <!-- 通知详情：列表只预览两行，点击项查看完整正文（已读状态同步） -->
  <a-modal v-model:open="detailOpen" :title="t('components.notify.detailTitle')" :width="isMobile ? '94%' : 640" :footer="null">
    <div v-if="detailItem" class="nb-detail">
      <div class="nb-d-meta">
        <a-tag :color="levelColor(detailItem.level)">{{ levelText(detailItem.level) }}</a-tag>
        <a-tag>{{ detailItem.type }}</a-tag>
        <span class="nb-d-source">{{ detailItem.source }}</span>
        <span class="nb-d-time">{{ fmtFullTime(detailItem.createdAt) }}</span>
      </div>
      <h4 class="nb-d-title">{{ detailItem.title }}</h4>
      <pre class="nb-d-body">{{ detailItem.body || t('components.notify.noBody') }}</pre>
      <div class="nb-d-actions">
        <a-button size="small" @click="copyDetail"><CopyOutlined /> {{ t('components.notify.copyBody') }}</a-button>
      </div>
    </div>
  </a-modal>

  <!-- 通知设置：SMTP + 类型订阅 -->
  <a-drawer v-model:open="setOpen" :title="t('components.notify.settings')" :width="isMobile ? '92%' : 460" placement="right">
    <template v-if="st">
      <a-alert
        type="info"
        show-icon
        :message="t('components.notify.smtpHint')"
        style="margin-bottom: 14px"
      />
      <a-form layout="vertical" style="margin-bottom: 4px">
        <a-row :gutter="8">
          <a-col :span="16">
            <a-form-item :label="t('components.notify.smtpHost')">
              <a-input v-model:value="st.smtpHost" placeholder="smtp.gmail.com" />
            </a-form-item>
          </a-col>
          <a-col :span="8">
            <a-form-item :label="t('components.notify.port')">
              <a-input-number v-model:value="st.smtpPort" :min="1" :max="65535" style="width: 100%" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-row :gutter="8">
          <a-col :span="12">
            <a-form-item :label="t('components.notify.smtpUser')">
              <a-input v-model:value="st.smtpUser" :placeholder="t('components.notify.smtpUserPlaceholder')" />
            </a-form-item>
          </a-col>
          <a-col :span="12">
            <a-form-item :label="st.hasPass ? t('components.notify.smtpPassKeep') : t('components.notify.smtpPass')">
              <a-input-password v-model:value="passInput" :placeholder="st.hasPass ? '••••••' : ''" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-row :gutter="8">
          <a-col :span="12">
            <a-form-item :label="t('components.notify.fromAlias')">
              <a-input v-model:value="st.smtpFromAlias" placeholder="ZJPanel" />
            </a-form-item>
          </a-col>
          <a-col :span="12">
            <a-form-item :label="t('components.notify.fromEmail')">
              <a-input v-model:value="st.smtpFrom" :placeholder="t('components.notify.fromEmailPlaceholder')" />
            </a-form-item>
          </a-col>
        </a-row>
        <a-form-item :label="t('components.notify.rcpt')">
          <a-input v-model:value="st.rcpt" placeholder="me@example.com" />
        </a-form-item>
        <a-space>
          <a-button :loading="testing" @click="doTest">{{ t('components.notify.sendTest') }}</a-button>
          <a-button type="primary" :loading="saving" @click="doSave">{{ t('components.notify.saveSettings') }}</a-button>
        </a-space>
      </a-form>

      <a-divider style="margin: 16px 0 8px">{{ t('components.notify.subsDivider') }}</a-divider>
      <div class="sub-list">
        <div v-for="ty in st.types" :key="ty" class="sub-row">
          <span class="sub-type">{{ ty }}</span>
          <a-switch
            :checked="!!st.subs[ty]"
            size="small"
            @change="(v: any) => (st!.subs[ty] = !!v)"
          />
        </div>
      </div>
    </template>
  </a-drawer>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { BellOutlined, RightOutlined, CopyOutlined } from '@ant-design/icons-vue'
import { message } from 'ant-design-vue'
import { useNotify, type NotifyItem, type NotifySettings } from '../store/notify'
import { wsTopic } from '../api'
import { usePolling } from '../composables/usePolling'
import { fmtDateTime } from '../utils/format'

const { t } = useI18n()
const notify = useNotify()
const popOpen = ref(false)
const setOpen = ref(false)
const loading = ref(false)
const saving = ref(false)
const testing = ref(false)
const passInput = ref('')
const st = computed(() => notify.settings as NotifySettings | null)
const isMobile = ref(window.innerWidth < 768)

// 未读 / 已读分 tab：默认未读，各 tab 数据由 store 按需加载
type NotifyTab = 'unread' | 'read'
const tab = ref<NotifyTab>('unread')
const displayList = computed(() => (tab.value === 'unread' ? notify.unreadList : notify.readList))

// 加载指定 tab 数据；打开弹窗只拉未读，切到已读 tab 时才拉已读。
// quiet=true 用于 WS 推送触发的后台刷新：失败不弹全局提示（弹窗开着时下一轮 WS 帧/重开再拉）。
async function loadTab(target: NotifyTab, quiet = false) {
  loading.value = true
  try { await notify.fetchList(target, 30, quiet) } finally { loading.value = false }
}
async function switchTab(next: NotifyTab) {
  if (tab.value === next) return
  tab.value = next
  await loadTab(next)
}

const LEVEL_KEYS: Record<string, string> = {
  info: 'components.notify.level.info',
  warn: 'components.notify.level.warn',
  error: 'components.notify.level.error',
}
const levelText = (l: string) => (LEVEL_KEYS[l] ? t(LEVEL_KEYS[l]) : l)
const levelColor = (l: string) => ({ info: 'blue', warn: 'orange', error: 'red' }[l] || 'default')

const fmtFullTime = (v: string) => fmtDateTime(v)

// 当天只显示时分并冠以「今天」；跨天带月日，全部交给 fmtDateTime 按当前语言排版
const fmtTime = (v: string) => {
  if (!v) return '-'
  const d = new Date(v)
  const hm = fmtDateTime(d, { hour: '2-digit', minute: '2-digit', hour12: false })
  if (d.toDateString() === new Date().toDateString()) return t('components.notify.today', { time: hm })
  return fmtDateTime(d, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false })
}

async function onPopChange(open: boolean) {
  if (open) {
    tab.value = 'unread'  // 每次打开默认回到未读 tab
    await loadTab('unread') // 只拉未读，已读等切 tab 时再拉
  }
}
// 详情弹窗：点击列表项先标已读（未读 tab 会让该项从列表移除），再展示完整正文。
const detailOpen = ref(false)
const detailItem = ref<NotifyItem | null>(null)
const openDetail = (it: NotifyItem) => {
  if (!it.readAt) void notify.markRead([it.id])
  detailItem.value = it
  detailOpen.value = true
  popOpen.value = false
}
const doMarkAll = () => notify.markAll()

// 复制完整通知：剪贴板不可用时降级为 textarea + execCommand。
async function copyDetail() {
  const it = detailItem.value
  if (!it) return
  const text = [it.title, it.body].filter(Boolean).join('\n\n')
  try {
    await navigator.clipboard.writeText(text)
    message.success(t('common.copied'))
    return
  } catch { /* 走降级 */ }
  const ta = document.createElement('textarea')
  ta.value = text
  ta.style.position = 'fixed'
  ta.style.opacity = '0'
  document.body.appendChild(ta)
  ta.select()
  const ok = document.execCommand('copy')
  document.body.removeChild(ta)
  ok ? message.success(t('common.copied')) : message.warning(t('components.copyFailed'))
}

const openSettings = async () => {
  popOpen.value = false
  setOpen.value = true
  passInput.value = ''
  await notify.loadSettings()
  // 默认值：Gmail SMTP / ZJPanel 别名（仅在未保存过配置时预填，保存后以用户数据为准）
  const s = notify.settings
  if (s) {
    if (!s.smtpHost && !s.hasPass) {
      s.smtpHost = 'smtp.gmail.com'
      s.smtpPort = s.smtpPort || 465
    }
    if (!s.smtpFromAlias) s.smtpFromAlias = 'ZJPanel'
  }
}
const doSave = async () => {
  if (!st.value) return
  saving.value = true
  try {
    await notify.saveSettings({
      smtpHost: st.value.smtpHost, smtpPort: st.value.smtpPort, smtpUser: st.value.smtpUser,
      smtpPass: passInput.value, smtpFrom: st.value.smtpFrom, smtpFromAlias: st.value.smtpFromAlias,
      rcpt: st.value.rcpt, subs: st.value.subs,
    })
    passInput.value = ''
    await notify.loadSettings()
    if (!notify.settings?.smtpFromAlias) notify.settings!.smtpFromAlias = 'ZJPanel'
    message.success(t('components.notify.saved'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  } finally {
    saving.value = false
  }
}
const doTest = async () => {
  testing.value = true
  try {
    const r = await notify.testMail()
    r.ok ? message.success(t('components.notify.mailSent')) : message.error(r.error || t('components.notify.mailFailed'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('components.notify.mailFailed'))
  } finally {
    testing.value = false
  }
}

// 实时：WS 推送新通知 → 刷新未读；弹窗开着时顺带刷新列表（布局层常驻连接）
let stopWs: (() => void) | null = null
stopWs = wsTopic('notify', () => {
  notify.fetchUnread()
  // 弹窗开着时刷新当前 tab；未读 tab 才需要即时刷新（已读不会因推送变化）
  if (popOpen.value && tab.value === 'unread') loadTab('unread', true)
})
// 点击铃铛与通知面板以外区域 → 收起通知列表
const bellWrap = ref<HTMLElement | null>(null)
const panelRef = ref<HTMLElement | null>(null)
const onDocDown = (e: MouseEvent) => {
  const t = e.target as Node | null
  if (!popOpen.value || !t) return
  if (bellWrap.value?.contains(t) || panelRef.value?.contains(t)) return
  popOpen.value = false
}
window.addEventListener('mousedown', onDocDown)
// 兜底轮询（标签页隐藏时暂停，恢复时立即补一次）
usePolling(() => notify.fetchUnread(), 60000, { immediate: false })
const onResize = () => { isMobile.value = window.innerWidth < 768 }
window.addEventListener('resize', onResize)
onUnmounted(() => { stopWs?.(); window.removeEventListener('resize', onResize); window.removeEventListener('mousedown', onDocDown) })
</script>

<style scoped>
.nb-panel { width: 380px; max-width: calc(100vw - 32px); }
.nb-head { display: flex; align-items: center; gap: 12px; padding-bottom: 8px; border-bottom: 1px solid rgba(128,128,128,.2); }
.nb-head b { margin-right: auto; font-size: 13.5px; }
.nb-link { font-size: 12px; }
.nb-tabs { display: flex; gap: 4px; margin-top: 8px; border-bottom: 1px solid rgba(128,128,128,.2); }
.nb-tab { flex: 1; padding: 6px 0; border: none; background: transparent; cursor: pointer; font-size: 12.5px;
  color: var(--color-slate); border-bottom: 2px solid transparent; transition: color var(--motion-fast), border-color var(--motion-fast); }
.nb-tab:hover { color: var(--color-ink); }
.nb-tab.on { color: var(--color-corporate-blue); border-bottom-color: var(--color-corporate-blue); font-weight: 600; }
.nb-tab-n { display: inline-block; min-width: 16px; margin-left: 4px; padding: 0 4px; border-radius: 8px;
  background: var(--color-corporate-blue); color: #fff; font-size: 10px; line-height: 16px; text-align: center; }
.nb-list { max-height: 380px; overflow: auto; margin-top: 4px; }
.nb-empty { text-align: center; color: var(--color-slate); padding: 28px 0; font-size: 12.5px; }
.nb-item { display: flex; gap: 8px; padding: 8px 4px; border-bottom: 1px solid rgba(128,128,128,.12); cursor: pointer; }
.nb-item:last-child { border-bottom: none; }
.nb-item:hover { background: rgba(128,128,128,.08); }
.nb-item.unread .nb-title { font-weight: 600; }
.nb-dot { width: 8px; height: 8px; border-radius: 50%; margin-top: 6px; flex-shrink: 0; background: #999; }
.nb-dot.info { background: #3b82f6; }
.nb-dot.warn { background: #f59e0b; }
.nb-dot.error { background: #ef4444; }
.nb-main { flex: 1; min-width: 0; }
.nb-title { font-size: 13px; word-break: break-all; }
.nb-type { font-size: 11px; color: var(--color-slate); background: rgba(128,128,128,.15); border-radius: 4px; padding: 0 5px; margin-right: 6px; }
.nb-body { font-size: 12px; color: var(--color-slate); margin-top: 2px; word-break: break-all; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
.nb-time { font-size: 11px; color: #aaa; margin-top: 2px; }
.nb-item-arrow { align-self: center; flex-shrink: 0; color: var(--color-slate); opacity: .35; font-size: 11px; }
.nb-item:hover .nb-item-arrow { opacity: .9; }
/* 通知详情弹窗：完整正文按原样换行，长内容在弹窗内滚动 */
.nb-detail { display: flex; flex-direction: column; gap: 10px; }
.nb-d-meta { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.nb-d-source { font-size: 12px; color: var(--color-slate); }
.nb-d-time { margin-left: auto; font-size: 12px; color: var(--color-slate); }
.nb-d-title { margin: 0; font-size: 15px; line-height: 1.5; word-break: break-word; }
.nb-d-body {
  margin: 0; padding: 12px 14px; max-height: 56vh; overflow: auto;
  white-space: pre-wrap; word-break: break-word; font-family: inherit;
  font-size: 13px; line-height: 1.7; color: var(--color-ink);
  background: rgba(128,128,128,.08); border: 1px solid rgba(128,128,128,.18); border-radius: 8px;
}
.nb-d-actions { display: flex; justify-content: flex-end; }
.bell-btn { padding: 0 8px; font-size: 15px; }
.sub-list { border: 1px solid rgba(128,128,128,.2); border-radius: 8px; padding: 4px 12px; max-height: 300px; overflow: auto; }
.sub-row { display: flex; align-items: center; justify-content: space-between; padding: 7px 0; border-bottom: 1px solid rgba(128,128,128,.12); }
.sub-row:last-child { border-bottom: none; }
.sub-type { font-family: ui-monospace, Consolas, monospace; font-size: 12.5px; }
</style>
