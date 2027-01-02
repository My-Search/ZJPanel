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
                  <span class="nb-type" :title="it.type">{{ typeLabel(it.type) }}</span>
                  {{ it.title }}
                </div>
                <div v-if="it.body" class="nb-body">{{ it.body }}</div>
                <div class="nb-time">{{ fmtTime(it.createdAt) }} · {{ sourceLabel(it.source, it.type) }}</div>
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
        <a-tag :title="detailItem.type">{{ typeLabel(detailItem.type) }}</a-tag>
        <span class="nb-d-source">{{ sourceLabel(detailItem.source, detailItem.type) }}</span>
        <span class="nb-d-time">{{ fmtFullTime(detailItem.createdAt) }}</span>
      </div>
      <h4 class="nb-d-title">{{ detailItem.title }}</h4>
      <pre class="nb-d-body">{{ detailItem.body || t('components.notify.noBody') }}</pre>
      <div class="nb-d-actions">
        <a-button size="small" @click="copyDetail"><CopyOutlined /> {{ t('components.notify.copyBody') }}</a-button>
      </div>
    </div>
  </a-modal>

  <!-- 通知设置：渠道配置 + 按渠道的类型订阅 -->
  <a-drawer v-model:open="setOpen" root-class-name="notify-settings-drawer" :title="t('components.notify.settings')" :width="isMobile ? '94%' : 680" placement="right">
    <template v-if="st">
      <div class="nb-note">{{ t('components.notify.smtpHint') }}</div>

      <section class="nb-sec">
        <h4 class="nb-sec-head">
          <span class="nb-sec-no">1</span>
          <span>{{ t('components.notify.channelConfig') }}</span>
          <HelpTip :text="t('components.notify.channelConfigHint')" :width="360" />
        </h4>
        <a-tabs v-model:activeKey="setTab">
          <a-tab-pane key="email" :tab="t('components.notify.channel.email')">
            <a-form layout="vertical" autocomplete="off">
              <a-row :gutter="12">
                <a-col :xs="24" :sm="12">
                  <a-form-item>
                    <template #label>{{ t('components.notify.smtpHost') }}<HelpTip :text="t('components.notify.smtpHostHint')" /></template>
                    <a-input v-model:value="st.smtpHost" name="zjpanel-notify-host" autocomplete="off" placeholder="smtp.gmail.com" />
                  </a-form-item>
                </a-col>
                <a-col :xs="24" :sm="12">
                  <a-form-item>
                    <template #label>{{ t('components.notify.port') }}<HelpTip :text="t('components.notify.portHint')" /></template>
                    <a-input-number v-model:value="st.smtpPort" name="zjpanel-notify-port" autocomplete="off" :min="1" :max="65535" style="width: 100%" />
                  </a-form-item>
                </a-col>
              </a-row>
              <a-row :gutter="12">
                <a-col :xs="24" :sm="12">
                  <a-form-item>
                    <template #label>{{ t('components.notify.smtpUser') }}<HelpTip :text="t('components.notify.smtpUserHint')" /></template>
                    <a-input v-model:value="st.smtpUser" name="zjpanel-notify-user" autocomplete="off" :placeholder="t('components.notify.smtpUserPlaceholder')" />
                  </a-form-item>
                </a-col>
                <a-col :xs="24" :sm="12">
                  <a-form-item>
                    <template #label>{{ st.hasPass ? t('components.notify.smtpPassKeep') : t('components.notify.smtpPass') }}<HelpTip :text="t('components.notify.smtpPassHint')" /></template>
                    <a-input-password v-model:value="passInput" name="zjpanel-notify-pass" autocomplete="new-password" :placeholder="st.hasPass ? '••••••' : ''" />
                  </a-form-item>
                </a-col>
              </a-row>
              <a-row :gutter="12">
                <a-col :xs="24" :sm="12">
                  <a-form-item>
                    <template #label>{{ t('components.notify.fromAlias') }}<HelpTip :text="t('components.notify.fromAliasHint')" /></template>
                    <a-input v-model:value="st.smtpFromAlias" name="zjpanel-notify-alias" autocomplete="off" placeholder="ZJPanel" />
                  </a-form-item>
                </a-col>
                <a-col :xs="24" :sm="12">
                  <a-form-item>
                    <template #label>{{ t('components.notify.fromEmail') }}<HelpTip :text="t('components.notify.fromEmailHint')" /></template>
                    <a-input v-model:value="st.smtpFrom" name="zjpanel-notify-from" autocomplete="off" :placeholder="t('components.notify.fromEmailPlaceholder')" />
                  </a-form-item>
                </a-col>
              </a-row>
              <a-form-item>
                <template #label>{{ t('components.notify.rcpt') }}<HelpTip :text="t('components.notify.rcptHint')" /></template>
                <a-input v-model:value="st.rcpt" name="zjpanel-notify-rcpt" autocomplete="off" placeholder="me@example.com" />
              </a-form-item>
              <div class="test-btn-row">
                <a-button :loading="testing === 'email'" @click="doTest('email')">{{ t('components.notify.sendTest') }}</a-button>
                <span class="test-hint">{{ t('components.notify.testHint') }}</span>
              </div>
            </a-form>
          </a-tab-pane>
          <a-tab-pane key="wecom" :tab="t('components.notify.channel.wecom')">
            <a-form layout="vertical" autocomplete="off">
              <a-form-item>
                <template #label>{{ t('components.notify.webhookUrl') }}<HelpTip :text="t('components.notify.wecomHint')" /></template>
                <a-input-password v-model:value="chanForm.wecomWebhook" name="zjpanel-notify-wecom" autocomplete="new-password" :placeholder="st?.hasWeComWebhook ? t('components.notify.keepExisting') : 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...'" />
                <div v-if="st?.hasWeComWebhook" class="clear-row">
                  <a-checkbox v-model:checked="chanClear.wecom">{{ t('components.notify.clearSaved') }}</a-checkbox>
                </div>
              </a-form-item>
              <div class="test-btn-row">
                <a-button :loading="testing === 'wecom'" :disabled="!st?.hasWeComWebhook" @click="doTest('wecom')">{{ t('components.notify.sendTest') }}</a-button>
                <span class="test-hint">{{ t('components.notify.testHint') }}</span>
              </div>
            </a-form>
          </a-tab-pane>
          <a-tab-pane key="dingtalk" :tab="t('components.notify.channel.dingtalk')">
            <a-form layout="vertical" autocomplete="off">
              <a-form-item>
                <template #label>{{ t('components.notify.webhookUrl') }}<HelpTip :text="t('components.notify.dingTalkHint')" /></template>
                <a-input-password v-model:value="chanForm.dingTalkWebhook" name="zjpanel-notify-ding-webhook" autocomplete="new-password" :placeholder="st?.hasDingTalkWebhook ? t('components.notify.keepExisting') : 'https://oapi.dingtalk.com/robot/send?access_token=...'" />
                <div v-if="st?.hasDingTalkWebhook" class="clear-row">
                  <a-checkbox v-model:checked="chanClear.dingTalkWebhook">{{ t('components.notify.clearSaved') }}</a-checkbox>
                </div>
              </a-form-item>
              <a-form-item>
                <template #label>{{ t('components.notify.secretOptional') }}<HelpTip :text="t('components.notify.secretHint')" /></template>
                <a-input-password v-model:value="chanForm.dingTalkSecret" name="zjpanel-notify-ding-secret" autocomplete="new-password" :placeholder="st?.hasDingTalkSecret ? t('components.notify.keepExisting') : t('components.notify.secretPlaceholder')" />
                <div v-if="st?.hasDingTalkSecret" class="clear-row">
                  <a-checkbox v-model:checked="chanClear.dingTalkSecret">{{ t('components.notify.clearSaved') }}</a-checkbox>
                </div>
              </a-form-item>
              <div class="test-btn-row">
                <a-button :loading="testing === 'dingtalk'" :disabled="!st?.hasDingTalkWebhook" @click="doTest('dingtalk')">{{ t('components.notify.sendTest') }}</a-button>
                <span class="test-hint">{{ t('components.notify.testHint') }}</span>
              </div>
            </a-form>
          </a-tab-pane>
          <a-tab-pane key="feishu" :tab="t('components.notify.channel.feishu')">
            <a-form layout="vertical" autocomplete="off">
              <a-form-item>
                <template #label>{{ t('components.notify.webhookUrl') }}<HelpTip :text="t('components.notify.feishuHint')" /></template>
                <a-input-password v-model:value="chanForm.feishuWebhook" name="zjpanel-notify-feishu-webhook" autocomplete="new-password" :placeholder="st?.hasFeishuWebhook ? t('components.notify.keepExisting') : 'https://open.feishu.cn/open-apis/bot/v2/hook/...'" />
                <div v-if="st?.hasFeishuWebhook" class="clear-row">
                  <a-checkbox v-model:checked="chanClear.feishuWebhook">{{ t('components.notify.clearSaved') }}</a-checkbox>
                </div>
              </a-form-item>
              <a-form-item>
                <template #label>{{ t('components.notify.secretOptional') }}<HelpTip :text="t('components.notify.secretHint')" /></template>
                <a-input-password v-model:value="chanForm.feishuSecret" name="zjpanel-notify-feishu-secret" autocomplete="new-password" :placeholder="st?.hasFeishuSecret ? t('components.notify.keepExisting') : t('components.notify.secretPlaceholder')" />
                <div v-if="st?.hasFeishuSecret" class="clear-row">
                  <a-checkbox v-model:checked="chanClear.feishuSecret">{{ t('components.notify.clearSaved') }}</a-checkbox>
                </div>
              </a-form-item>
              <div class="test-btn-row">
                <a-button :loading="testing === 'feishu'" :disabled="!st?.hasFeishuWebhook" @click="doTest('feishu')">{{ t('components.notify.sendTest') }}</a-button>
                <span class="test-hint">{{ t('components.notify.testHint') }}</span>
              </div>
            </a-form>
          </a-tab-pane>
          <a-tab-pane key="webhook" :tab="t('components.notify.channel.webhook')">
            <div class="wh-toolbar">
              <a-button size="small" type="primary" ghost @click="addWebhookTarget">+ {{ t('components.notify.addWebhook') }}</a-button>
              <HelpTip :text="t('components.notify.webhookMultiHint')" :width="360" />
            </div>
            <div v-if="!webhookDrafts.length" class="wh-empty">{{ t('components.notify.webhookEmpty') }}</div>
            <div class="wh-list">
              <div v-for="(target, idx) in webhookDrafts" :key="target.key" class="wh-target">
                <div class="wh-target-head">
                  <span class="wh-target-title">{{ target.name.trim() || t('components.notify.webhookTargetNo', { n: idx + 1 }) }}</span>
                  <div class="wh-target-ops">
                    <a-switch v-model:checked="target.enabled" size="small" :aria-label="t('components.notify.webhookEnabled')" />
                    <a-button type="link" danger size="small" @click="removeWebhookTarget(idx)">{{ t('components.notify.removeWebhook') }}</a-button>
                  </div>
                </div>
                <a-form layout="vertical" autocomplete="off">
                  <a-form-item>
                    <template #label>{{ t('components.notify.webhookName') }}</template>
                    <a-input v-model:value="target.name" :name="'zjpanel-wh-name-' + idx" autocomplete="off" :placeholder="t('components.notify.webhookNamePlaceholder')" />
                  </a-form-item>
                  <a-form-item>
                    <template #label>{{ t('components.notify.webhookUrl') }}<HelpTip :text="t('components.notify.webhookMultiHint')" /></template>
                    <a-input-password v-model:value="target.url" :name="'zjpanel-wh-url-' + idx" autocomplete="new-password" :placeholder="webhookUrlPlaceholder(target)" />
                  </a-form-item>
                  <a-form-item class="wh-last-item">
                    <template #label>{{ t('components.notify.secretOptional') }}<HelpTip :text="t('components.notify.secretHintCustom')" /></template>
                    <a-input-password v-model:value="target.secret" :name="'zjpanel-wh-secret-' + idx" autocomplete="new-password" :placeholder="target.hasSecret ? t('components.notify.keepExisting') : t('components.notify.secretPlaceholderCustom')" />
                    <div v-if="target.hasSecret" class="clear-row">
                      <a-checkbox v-model:checked="target.clearSecret">{{ t('components.notify.clearSaved') }}</a-checkbox>
                    </div>
                  </a-form-item>
                </a-form>
              </div>
            </div>
            <div class="test-btn-row">
              <a-button :loading="testing === 'webhook'" :disabled="!st?.webhookTargets?.some(item => item.enabled)" @click="doTest('webhook')">{{ t('components.notify.sendTest') }}</a-button>
              <span class="test-hint">{{ t('components.notify.testHint') }}</span>
            </div>
          </a-tab-pane>
        </a-tabs>
      </section>

      <section class="nb-sec">
        <h4 class="nb-sec-head">
          <span class="nb-sec-no">2</span>
          <span>{{ t('components.notify.subsDivider') }}</span>
          <HelpTip :text="t('components.notify.subsHint')" :width="360" />
        </h4>
        <a-radio-group v-model:value="subChannel" button-style="solid" size="small" class="sub-channel-bar">
          <a-radio-button v-for="ch in st?.channels || []" :key="ch" :value="ch">{{ t('components.notify.channel.' + ch) }}</a-radio-button>
        </a-radio-group>
        <div class="sub-list">
          <div v-if="!(st?.types || []).length" class="sub-empty">{{ t('components.notify.noTypes') }}</div>
          <div v-for="ty in st?.types || []" :key="ty.key" class="sub-row">
            <div class="sub-info">
              <div class="sub-title">
                <span class="sub-name">{{ ty.title }}</span>
                <a-tag :color="ty.default ? 'green' : 'default'">{{ ty.default ? t('components.notify.defaultOn') : t('components.notify.defaultOff') }}</a-tag>
                <a-tag v-if="isOverridden(subChannel, ty)" color="purple">{{ t('components.notify.overridden') }}</a-tag>
              </div>
              <div class="sub-meta">
                <span class="sub-level"><span class="sub-dot" :class="ty.level"></span>{{ levelText(ty.level) }}</span>
                <span class="sub-type">{{ ty.key }}</span>
                <span v-if="ty.sourceName" class="sub-source">{{ ty.sourceName }}</span>
              </div>
              <div v-if="ty.description" class="sub-desc">{{ ty.description }}</div>
            </div>
            <a-switch :checked="subState(subChannel, ty)" size="small" :aria-label="ty.title" @change="(v: any) => setSub(subChannel, ty, !!v)" />
          </div>
        </div>
      </section>
    </template>
    <template #footer>
      <div class="set-actions">
        <a-button type="primary" :loading="saving" :disabled="!st" @click="doSave">{{ t('components.notify.saveSettings') }}</a-button>
      </div>
    </template>
  </a-drawer>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { BellOutlined, RightOutlined, CopyOutlined } from '@ant-design/icons-vue'
import HelpTip from '../shared/ui/HelpTip.vue'
import { message } from 'ant-design-vue'
import { useNotify, type NotifyItem, type NotifySettings, type NotifyTypeDef, type WebhookTargetView } from '../store/notify'
import { wsTopic } from '../api'
import { usePolling } from '../composables/usePolling'
import { fmtDateTime } from '../utils/format'

const { t } = useI18n()
const notify = useNotify()
const popOpen = ref(false)
const setOpen = ref(false)
const loading = ref(false)
const saving = ref(false)
const testing = ref('')
const passInput = ref('')
const setTab = ref('email')
const subChannel = ref('email')
const emptyForm = () => ({ wecomWebhook: '', dingTalkWebhook: '', dingTalkSecret: '', feishuWebhook: '', feishuSecret: '' })
const emptyClear = () => ({ wecom: false, dingTalkWebhook: false, dingTalkSecret: false, feishuWebhook: false, feishuSecret: false })
const chanClear = ref(emptyClear())
const chanForm = ref(emptyForm())
type WebhookDraft = {
  key: string
  id: string
  name: string
  url: string
  secret: string
  clearSecret: boolean
  enabled: boolean
  urlPreview: string
  hasSecret: boolean
}
const webhookDrafts = ref<WebhookDraft[]>([])
let webhookDraftSeq = 0
const syncWebhookDrafts = (items?: WebhookTargetView[]) => {
  webhookDrafts.value = (items || []).map(item => ({
    key: item.id || `new-${++webhookDraftSeq}`,
    id: item.id,
    name: item.name,
    url: '',
    secret: '',
    clearSecret: false,
    enabled: item.enabled,
    urlPreview: item.urlPreview,
    hasSecret: item.hasSecret,
  }))
}
const addWebhookTarget = () => {
  webhookDrafts.value.push({
    key: `new-${++webhookDraftSeq}`, id: '', name: '', url: '', secret: '',
    clearSecret: false, enabled: true, urlPreview: '', hasSecret: false,
  })
}
const removeWebhookTarget = (idx: number) => {
  webhookDrafts.value.splice(idx, 1)
}
const webhookUrlPlaceholder = (target: WebhookDraft) =>
  target.id ? `${t('components.notify.keepExisting')} · ${target.urlPreview}` : 'https://example.com/webhook'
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
const typeLabel = (key: string) => notify.settings?.types?.find(ty => ty.key === key)?.title || key
const sourceLabel = (src: string, type?: string) => {
  if (src === 'core') return 'ZJPanel'
  const types = notify.settings?.types || []
  const byType = type ? types.find(ty => ty.key === type)?.sourceName : undefined
  return byType || types.find(ty => ty.source === src && ty.sourceName)?.sourceName || src
}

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
    if (!notify.settings) void notify.loadSettings().catch(() => {})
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
  setTab.value = 'email'
  subChannel.value = 'email'
  chanForm.value = emptyForm()
  chanClear.value = emptyClear()
  await notify.loadSettings()
  const s = notify.settings
  if (s) {
    if (!s.smtpHost && !s.hasPass) {
      s.smtpHost = 'smtp.gmail.com'
      s.smtpPort = s.smtpPort || 465
    }
    if (!s.smtpFromAlias) s.smtpFromAlias = 'ZJPanel'
    if (!s.channels?.length) s.channels = ['email', 'wecom', 'dingtalk', 'feishu', 'webhook']
    if (!s.subs) s.subs = {}
  }
  syncWebhookDrafts(s?.webhookTargets)
}
const subState = (channel: string, ty: NotifyTypeDef) => {
  const explicit = st.value?.subs?.[channel]?.[ty.key]
  return explicit === undefined ? ty.default : explicit
}
const isOverridden = (channel: string, ty: NotifyTypeDef) => {
  const explicit = st.value?.subs?.[channel]?.[ty.key]
  return explicit !== undefined && explicit !== ty.default
}
const setSub = (channel: string, ty: NotifyTypeDef, value: boolean) => {
  const s = st.value
  if (!s) return
  if (!s.subs) s.subs = {}
  if (value === ty.default) {
    if (s.subs[channel]) delete s.subs[channel][ty.key]
    return
  }
  if (!s.subs[channel]) s.subs[channel] = {}
  s.subs[channel][ty.key] = value
}
const doSave = async () => {
  if (!st.value) return
  if (webhookDrafts.value.some(item => !item.id && !item.url.trim())) {
    setTab.value = 'webhook'
    message.warning(t('components.notify.webhookUrlRequired'))
    return
  }
  saving.value = true
  try {
    await notify.saveSettings({
      smtpHost: st.value.smtpHost, smtpPort: st.value.smtpPort, smtpUser: st.value.smtpUser,
      smtpPass: passInput.value, smtpFrom: st.value.smtpFrom, smtpFromAlias: st.value.smtpFromAlias,
      rcpt: st.value.rcpt, subs: st.value.subs,
      wecomWebhook: chanForm.value.wecomWebhook, clearWeComWebhook: chanClear.value.wecom,
      dingTalkWebhook: chanForm.value.dingTalkWebhook, clearDingTalkWebhook: chanClear.value.dingTalkWebhook,
      dingTalkSecret: chanForm.value.dingTalkSecret, clearDingTalkSecret: chanClear.value.dingTalkSecret,
      feishuWebhook: chanForm.value.feishuWebhook, clearFeishuWebhook: chanClear.value.feishuWebhook,
      feishuSecret: chanForm.value.feishuSecret, clearFeishuSecret: chanClear.value.feishuSecret,
      webhookTargets: webhookDrafts.value.map(item => ({
        id: item.id, name: item.name, url: item.url.trim(), enabled: item.enabled,
        secret: item.secret, clearSecret: item.clearSecret,
      })),
    })
    passInput.value = ''
    chanForm.value = emptyForm()
    chanClear.value = emptyClear()
    await notify.loadSettings()
    if (!notify.settings?.smtpFromAlias) notify.settings!.smtpFromAlias = 'ZJPanel'
    syncWebhookDrafts(notify.settings?.webhookTargets)
    message.success(t('components.notify.saved'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  } finally {
    saving.value = false
  }
}
const doTest = async (channel: string) => {
  testing.value = channel
  try {
    const r = await notify.testChannel(channel)
    r.ok ? message.success(t('components.notify.testSent')) : message.error(r.error || t('components.notify.testFailed'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('components.notify.testFailed'))
  } finally {
    testing.value = ''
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
.nb-note {
  margin-bottom: 16px; padding: 10px 12px; font-size: 12.5px; line-height: 1.6;
  color: var(--color-slate); background: var(--surface-card);
  border: 1px solid var(--border-card); border-radius: var(--radius-buttons);
}
.nb-sec {
  margin-bottom: 16px; padding: 16px;
  background: var(--surface-card); border: 1px solid var(--border-card);
  border-radius: var(--radius-cards);
}
.nb-sec-head {
  display: flex; align-items: center; margin: 0 0 12px; padding: 0;
  font-size: 14px; font-weight: 600; line-height: 1.5; color: var(--color-ink);
}
.nb-sec-no {
  display: inline-flex; align-items: center; justify-content: center;
  width: 22px; height: 22px; margin-right: 8px; flex-shrink: 0;
  border-radius: 6px; background: var(--bg-selected); color: var(--color-corporate-blue);
  font-size: 12px; font-weight: 600;
}
.nb-sec :deep(.ant-tabs-nav) { margin-bottom: 16px; }
.nb-sec :deep(.ant-form-item-label > label) { color: var(--color-ink); font-weight: 500; }
.nb-sec :deep(.ant-form-item) { margin-bottom: 16px; }
.clear-row { margin-top: 8px; }
.wh-toolbar { display: flex; align-items: center; gap: 8px; margin-bottom: 12px; }
.wh-empty { padding: 20px 12px; text-align: center; font-size: 12.5px; color: var(--color-slate); border: 1px dashed var(--border-card); border-radius: var(--radius-buttons); }
.wh-list { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; }
.wh-target { min-width: 0; padding: 12px 12px 0; border: 1px solid var(--border-card); border-radius: var(--radius-buttons); background: rgba(128, 128, 128, .04); }
.wh-target-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin-bottom: 8px; }
.wh-target-title { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 13px; font-weight: 600; color: var(--color-ink); }
.wh-target-ops { display: flex; align-items: center; flex-shrink: 0; }
.wh-last-item { margin-bottom: 12px !important; }
.test-btn-row { display: flex; align-items: center; gap: 10px; margin-top: 4px; flex-wrap: wrap; }
.test-hint { font-size: 12px; color: var(--color-slate); }
.sub-channel-bar { margin-bottom: 12px; }
.sub-list { border: 1px solid var(--border-card); border-radius: var(--radius-buttons); padding: 0 12px; max-height: 340px; overflow: auto; }
.sub-row { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; padding: 12px 0; border-bottom: 1px solid var(--border-card); }
.sub-row:last-child { border-bottom: none; }
.sub-empty { text-align: center; color: var(--color-slate); padding: 20px 0; font-size: 12.5px; }
.sub-info { flex: 1; min-width: 0; }
.sub-title { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; font-size: 13px; }
.sub-dot { width: 8px; height: 8px; border-radius: 50%; flex-shrink: 0; }
.sub-dot.info { background: #3b82f6; }
.sub-dot.warn { background: #f59e0b; }
.sub-dot.error { background: #ef4444; }
.sub-name { font-weight: 500; color: var(--color-ink); }
.sub-title :deep(.ant-tag) { margin-inline-end: 0; }
.sub-meta { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 10px; margin-top: 4px; }
.sub-level { display: inline-flex; align-items: center; gap: 5px; font-size: 12px; color: var(--color-slate); }
.sub-type { font-family: var(--font-mono); font-size: 12px; color: var(--color-slate); overflow-wrap: anywhere; }
.sub-source { font-size: 12px; color: var(--color-slate); }
.sub-desc { font-size: 12px; color: var(--color-slate); line-height: 1.5; margin-top: 4px; }
.set-actions { display: flex; justify-content: flex-end; }
</style>

<style>
.notify-settings-drawer .ant-drawer-header,
.notify-settings-drawer .ant-drawer-footer { background: var(--surface-card); }
.notify-settings-drawer .ant-drawer-body { background: var(--surface-canvas); }
</style>
