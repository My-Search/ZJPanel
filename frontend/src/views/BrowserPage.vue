<template>
  <a-card size="small" class="browser-card">
    <div class="head">
      <div class="head-left">
        <span class="dot" :class="headState"></span>
        <b>浏览器桥</b>
        <a-tag v-if="onlineProfiles.length" color="green">{{ onlineProfiles.length }} 个扩展在线</a-tag>
        <a-tag v-else color="default">无扩展在线</a-tag>
        <span class="dim">{{ runningText }}</span>
      </div>
      <a-space :size="6" wrap>
        <a-switch v-model:checked="autoPreview" size="small" />
        <span class="dim switch-label">实时画面</span>
        <a-button size="small" @click="openAdd"><PlusOutlined /> 新增标签页</a-button>
        <a-button size="small" type="primary" @click="openPair"><ApiOutlined /> 配对浏览器</a-button>
        <a-button size="small" @click="downloadExtension"><DownloadOutlined /> 下载扩展</a-button>
        <a-button size="small" @click="openManage" :disabled="!profiles.length">配对管理</a-button>
        <a-button size="small" @click="loadState" title="刷新状态"><ReloadOutlined /></a-button>
      </a-space>
    </div>

    <div v-if="!profiles.length" class="guide">
      <GlobalOutlined class="guide-icon" />
      <h3>把真实浏览器接入面板，供 Agent 受控操作</h3>
      <p class="dim">
        扩展通过出站 WebSocket 连接面板；人工打开或新增的标签页默认对 Agent 不可见，
        需要时可在本页逐个开启。Agent 新建的标签页默认可见。
      </p>
      <div class="guide-steps">
        <div class="guide-step"><span>1</span>下载并解压扩展安装包</div>
        <div class="guide-step"><span>2</span>Chrome/Edge 扩展页开启开发者模式，加载已解压的扩展</div>
        <div class="guide-step"><span>3</span>点击「配对浏览器」生成令牌，填入扩展设置并连接</div>
      </div>
      <a-space>
        <a-button type="primary" @click="openPair"><ApiOutlined /> 配对浏览器</a-button>
        <a-button @click="downloadExtension"><DownloadOutlined /> 下载扩展</a-button>
      </a-space>
      <p class="dim small">扩展安装包随面板二进制内嵌，无需单独下载构建产物。</p>
    </div>

    <div v-else class="body">
      <aside class="side">
        <div class="side-head">
          <a-select
            v-model:value="activeProfileId"
            size="small"
            class="profile-select"
            :options="profileOptions"
          />
          <a-tag v-if="activeProfile && !activeProfile.online" color="default">离线</a-tag>
          <a-tag v-else-if="activeProfile" color="green">在线</a-tag>
        </div>
        <div class="tab-list">
          <div
            v-for="t in profileTabs"
            :key="t.id"
            class="tab-row"
            :class="{ selected: t.id === activeTabId }"
            @click="selectTab(t)"
          >
            <img v-if="t.favIconUrl" :src="t.favIconUrl" class="fav" alt="" @error="hideFav(t)" />
            <div v-else class="fav fav-empty"><GlobalOutlined /></div>
            <div class="tab-main">
              <div class="tab-title" :title="t.title">{{ t.title || t.url || '新标签页' }}</div>
              <div class="tab-url" :title="t.url">{{ t.url }}</div>
              <div class="tab-badges">
                <a-tag :color="t.owner === 'agent' ? 'blue' : 'default'">{{ t.owner === 'agent' ? 'AI 创建' : '人工' }}</a-tag>
                <a-tag :color="t.agentVisible ? 'green' : 'default'">
                  {{ t.agentVisible ? 'Agent 可见' : 'Agent 不可见' }}
                </a-tag>
                <a-tag v-if="t.active" color="processing">前台</a-tag>
              </div>
            </div>
            <div class="tab-ops" @click.stop>
              <a-tooltip :title="t.agentVisible ? '设为对 Agent 不可见' : '设为对 Agent 可见'">
                <a-switch size="small" :checked="t.agentVisible" @change="(v: any) => toggleVisible(t, !!v)" />
              </a-tooltip>
              <a-tooltip title="切到浏览器前台">
                <a-button size="small" type="text" @click="activateTab(t)"><ExportOutlined /></a-button>
              </a-tooltip>
              <a-popconfirm title="关闭该标签页？" @confirm="closeTab(t)">
                <a-button size="small" type="text" danger><CloseOutlined /></a-button>
              </a-popconfirm>
            </div>
          </div>
          <a-empty v-if="!profileTabs.length" description="扩展已连接，但没有可显示的标签页" />
        </div>
      </aside>

      <section class="live">
        <div class="live-head">
          <div class="live-title">
            <span class="dot" :class="running ? 'busy' : 'idle'"></span>
            <b>{{ running ? 'Agent 正在操作' : 'Agent 空闲' }}</b>
            <span v-if="running" class="dim">· {{ running.summary }}</span>
            <a-tag v-if="running" color="blue">{{ running.action }}</a-tag>
          </div>
          <a-space :size="6">
            <span v-if="selectedTab" class="dim live-tab">{{ selectedTab.title || selectedTab.url }}</span>
            <a-button size="small" :disabled="!selectedTab" :loading="capturing" @click="refreshPreview">刷新画面</a-button>
          </a-space>
        </div>

        <div class="stage">
          <img
            v-if="previewUrl && previewOk"
            :key="previewUrl"
            :src="previewUrl"
            class="shot"
            alt="页面预览"
            @load="previewOk = true"
            @error="previewOk = false"
          />
          <div v-else class="stage-empty">
            <GlobalOutlined class="stage-icon" />
            <div>{{ previewHint }}</div>
            <span class="dim small">Agent 每次操作后会自动回传一帧；也可点「刷新画面」</span>
          </div>
          <div v-if="selectedTab" class="stage-bar">
            <a-tag :color="selectedTab.owner === 'agent' ? 'blue' : 'default'">
              {{ selectedTab.owner === 'agent' ? 'AI 创建' : '人工标签页' }}
            </a-tag>
            <span class="stage-url" :title="selectedTab.url">{{ selectedTab.url }}</span>
            <a-tag v-if="selectedTab.status === 'loading'" color="processing">加载中</a-tag>
          </div>
        </div>

        <div class="timeline">
          <div class="timeline-head">
            <b>实时操作</b>
            <span class="dim">{{ activities.length ? '最近 ' + activities.length + ' 条' : '暂无记录' }}</span>
          </div>
          <div class="timeline-list">
            <div v-for="a in activities" :key="a.id" class="act" :class="a.status">
              <div class="act-dot">
                <LoadingOutlined v-if="a.status === 'running'" spin />
                <CheckCircleFilled v-else-if="a.status === 'ok'" />
                <CloseCircleFilled v-else />
              </div>
              <div class="act-main">
                <div class="act-line">
                  <b>{{ actionLabel(a.action) }}</b>
                  <a-tag :color="a.source === 'agent' ? 'blue' : 'default'" style="margin: 0 4px">
                    {{ a.source === 'agent' ? 'Agent' : '人工' }}
                  </a-tag>
                  <span class="dim">{{ fmtWhen(a.startedAt) }}</span>
                  <span v-if="a.durationMs" class="dim">· {{ a.durationMs }} ms</span>
                </div>
                <div class="act-summary">{{ a.summary }}</div>
                <div v-if="a.tabTitle || a.tabUrl" class="act-tab">{{ a.tabTitle || a.tabUrl }}</div>
                <div v-if="a.error" class="act-error">{{ a.error }}</div>
              </div>
            </div>
            <a-empty v-if="!activities.length" description="Agent 或人工操作后会在这里实时出现" />
          </div>
        </div>
      </section>
    </div>

    <!-- 配对 -->
    <a-modal v-model:open="pairOpen" title="配对浏览器扩展" :footer="null" :width="640">
      <a-form layout="vertical">
        <a-alert
          type="info"
          show-icon
          message="配对令牌只展示一次"
          description="在扩展设置里填写下面的面板地址与令牌，保存后扩展会出站连接面板。令牌轮换后旧连接立即失效。"
          style="margin-bottom: 12px"
        />
        <a-form-item label="配对名称">
          <a-input v-model:value="pairName" placeholder="工作机 Chrome" :disabled="!!pairToken" />
        </a-form-item>
        <div v-if="pairToken" class="token-box">
          <div class="token-label">配对令牌（只显示一次）</div>
          <div class="token-value">
            <code>{{ pairToken }}</code>
            <a-button size="small" @click="copyToken"><CopyOutlined /> 复制</a-button>
          </div>
        </div>
        <div class="pair-steps">
          <div><b>1.</b> 下载扩展并解压：<a-button size="small" type="link" @click="downloadExtension">下载 zjpanel-browser-extension.zip</a-button></div>
          <div><b>2.</b> Chrome/Edge 打开扩展管理页 → 开启「开发者模式」→「加载已解压的扩展程序」。</div>
          <div><b>3.</b> 扩展设置中填写：</div>
          <pre class="code-block">面板地址：{{ panelBaseURL }}
配对令牌：{{ pairToken || '<生成后复制>' }}</pre>
          <div><b>4.</b> 保存并连接后回到本页，状态会自动变成「扩展在线」。</div>
        </div>
      </a-form>
      <div class="modal-actions">
        <a-button @click="pairOpen = false">关闭</a-button>
        <a-button v-if="!pairToken" type="primary" :loading="pairing" @click="createPair">生成配对令牌</a-button>
        <a-button v-else type="primary" @click="downloadExtension">下载扩展</a-button>
      </div>
    </a-modal>

    <!-- 新增标签页 -->
    <a-modal v-model:open="addOpen" title="人工新增标签页" @ok="submitAdd" :confirm-loading="adding">
      <a-alert
        type="info"
        show-icon
        message="人工新增的标签页默认对 Agent 不可见"
        description="标签页会在已连接的浏览器中打开；需要 Agent 使用时，可在列表里开启「Agent 可见」。"
        style="margin-bottom: 12px"
      />
      <a-form layout="vertical">
        <a-form-item label="URL">
          <a-input v-model:value="addUrl" placeholder="https://example.com" @pressEnter="submitAdd" />
        </a-form-item>
        <a-form-item label="浏览器" v-if="onlineProfiles.length > 1">
          <a-select v-model:value="addProfileId" :options="onlineProfileOptions" />
        </a-form-item>
        <a-form-item>
          <a-checkbox v-model:checked="addVisible">创建后立即对 Agent 可见</a-checkbox>
        </a-form-item>
      </a-form>
    </a-modal>

    <!-- 配对管理 -->
    <a-modal v-model:open="manageOpen" title="浏览器配对管理" :footer="null" :width="720">
      <a-table :data-source="profiles" :columns="profileCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 960 }">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'state'">
            <a-tag :color="record.online ? 'green' : 'default'">{{ record.online ? '在线' : '离线' }}</a-tag>
          </template>
          <template v-else-if="column.key === 'tabs'">
            {{ record.visibleTabCount || 0 }} / {{ record.tabCount || 0 }}
          </template>
          <template v-else-if="column.key === 'lastSeen'">
            {{ record.lastSeen ? fmtTime(record.lastSeen) : '从未连接' }}
          </template>
          <template v-else-if="column.key === 'action'">
            <a-space>
              <a-popconfirm title="轮换后旧令牌立即失效，扩展需重新填写。继续？" @confirm="rotateToken(record)">
                <a-button size="small">轮换令牌</a-button>
              </a-popconfirm>
              <a-popconfirm title="撤销该配对并断开扩展？" @confirm="removeProfile(record)">
                <a-button size="small" danger>撤销</a-button>
              </a-popconfirm>
            </a-space>
          </template>
        </template>
      </a-table>
      <p class="dim small" style="margin-top: 12px">同一配对记录只保留最新一条扩展连接；多浏览器/多配置请分别配对。</p>
    </a-modal>
  </a-card>
</template>

<script setup lang="ts">
import { computed, onActivated, onDeactivated, onMounted, onUnmounted, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import {
  ApiOutlined, CheckCircleFilled, CloseCircleFilled, CloseOutlined, CopyOutlined,
  DownloadOutlined, ExportOutlined, GlobalOutlined, LoadingOutlined, PlusOutlined, ReloadOutlined,
} from '@ant-design/icons-vue'
import { del, fmtTime, get, post, wsTopic } from '../api'

interface Profile {
  id: number
  name: string
  online: boolean
  version?: string
  browser?: string
  lastSeen?: string | null
  tabCount?: number
  visibleTabCount?: number
}
interface Tab {
  id: string
  profileId: number
  title: string
  url: string
  favIconUrl: string
  active: boolean
  status: string
  owner: string
  agentVisible: boolean
  windowId: number
  index: number
  previewSeq: number
}
interface Activity {
  id: string
  tabId?: string
  tabTitle?: string
  tabUrl?: string
  tool: string
  action: string
  summary: string
  source: string
  status: string
  startedAt: string
  durationMs: number
  error?: string
}

const state = ref<{ profiles: Profile[]; tabs: Tab[]; activities: Activity[] }>({ profiles: [], tabs: [], activities: [] })
const activeProfileId = ref<number | null>(null)
const activeTabId = ref('')
const autoPreview = ref(true)
const previewQuery = ref('fresh=0&v=0')
const previewOk = ref(true)
const capturing = ref(false)
const streamStop = ref<null | (() => void)>(null)
const previewTimer = ref<any>(null)

// 配对/新增/管理弹窗
const pairOpen = ref(false)
const pairName = ref('我的浏览器')
const pairToken = ref('')
const pairing = ref(false)
const addOpen = ref(false)
const addUrl = ref('https://')
const addVisible = ref(false)
const addProfileId = ref<number | null>(null)
const adding = ref(false)
const manageOpen = ref(false)

const profiles = computed(() => state.value.profiles || [])
const onlineProfiles = computed(() => profiles.value.filter(p => p.online))
const profileOptions = computed(() => profiles.value.map(p => ({
  label: `${p.name || '未命名'}${p.online ? '' : '（离线）'}`,
  value: p.id,
})))
const onlineProfileOptions = computed(() => onlineProfiles.value.map(p => ({ label: p.name || '未命名', value: p.id })))
const activeProfile = computed(() => profiles.value.find(p => p.id === activeProfileId.value) || null)
const profileTabs = computed(() => {
  const list = state.value.tabs.filter(t => t.profileId === activeProfileId.value)
  return list.sort((a, b) => {
    if (a.active !== b.active) return a.active ? -1 : 1
    if (a.index !== b.index) return a.index - b.index
    return a.id.localeCompare(b.id)
  })
})
const selectedTab = computed(() => profileTabs.value.find(t => t.id === activeTabId.value) || null)
const activities = computed(() => (state.value.activities || []).slice(0, 80))
const running = computed(() => activities.value.find(a => a.status === 'running' && a.source === 'agent') || null)
const lastAgentActivity = computed(() => activities.value.find(a => a.source === 'agent' && a.status !== 'running') || null)
const onlineCount = computed(() => onlineProfiles.value.length)
const headState = computed(() => onlineCount.value ? 'online' : 'offline')
const runningText = computed(() => {
  if (running.value) return `执行中：${running.value.summary}`
  if (lastAgentActivity.value) return `最近：${lastAgentActivity.value.summary}`
  return '等待 Agent 操作'
})
const panelBaseURL = computed(() => location.origin + ((window as any).__ZJPANEL_BASE__ || ''))
const previewHint = computed(() => {
  if (!selectedTab.value) return '在左侧选择一个标签页'
  if (!/^https?:/i.test(selectedTab.value.url || '')) return '该标签页不是 http/https 页面，无法预览'
  return '暂无画面；Agent 操作时自动回传，或点击「刷新画面」'
})
const previewUrl = computed(() => {
  const t = selectedTab.value
  if (!t) return ''
  if (!/^https?:/i.test(t.url || '')) return ''
  return `/api/browser/tabs/${encodeURIComponent(t.id)}/preview?${previewQuery.value}`
})

const profileCols = [
  { title: 'ID', dataIndex: 'id', key: 'id', width: 60 },
  { title: '名称', dataIndex: 'name', key: 'name', width: 140 },
  { title: '状态', key: 'state', width: 80 },
  { title: '浏览器', dataIndex: 'browser', key: 'browser', width: 150 },
  { title: '版本', dataIndex: 'version', key: 'version', width: 80 },
  { title: '可见/全部标签', key: 'tabs', width: 110 },
  { title: '最近连接', key: 'lastSeen', width: 170 },
  { title: '操作', key: 'action', width: 180 },
]

const actionLabels: Record<string, string> = {
  open: '打开', close: '关闭', activate: '切到前台', visibility: '可见性',
  navigate: '导航', back: '后退', forward: '前进', reload: '刷新',
  snapshot: '读取页面', click: '点击', type: '输入', press: '按键',
  hover: '悬停', scroll: '滚动', select: '选择', wait: '等待', eval: '执行脚本',
  screenshot: '截图',
}
const actionLabel = (a: string) => actionLabels[a] || a

const defaultProfile = () => {
  const p = onlineProfiles.value[0] || profiles.value[0]
  return p ? p.id : null
}
const applyState = (next: any) => {
  state.value = {
    profiles: next.profiles || [],
    tabs: next.tabs || [],
    activities: next.activities || [],
  }
  if (!profiles.value.some(p => p.id === activeProfileId.value)) {
    activeProfileId.value = defaultProfile()
  }
  const tabOK = profileTabs.value.some(t => t.id === activeTabId.value)
  if (!tabOK) {
    const first = profileTabs.value.find(t => t.active) || profileTabs.value[0]
    activeTabId.value = first ? first.id : ''
    previewQuery.value = 'fresh=0&v=0'
    previewOk.value = true
  }
  if (!addProfileId.value || !onlineProfiles.value.some(p => p.id === addProfileId.value)) {
    addProfileId.value = onlineProfiles.value[0]?.id || null
  }
}

const upsertActivity = (a: Activity) => {
  const list = state.value.activities || []
  const idx = list.findIndex(x => x.id === a.id)
  if (idx >= 0) list[idx] = a
  else list.unshift(a)
  state.value = { ...state.value, activities: list.slice(0, 120) }
}

const loadState = async () => {
  try {
    applyState(await get('/api/browser/state'))
  } catch { /* 401 已由全局拦截器处理 */ }
}

const startStream = () => {
  if (streamStop.value) return
  streamStop.value = wsTopic('browser', (msg) => {
    if (msg.type === 'state') applyState(msg.state)
    else if (msg.type === 'activity') upsertActivity(msg.activity)
    else if (msg.type === 'preview') {
      // Agent 操作后扩展主动回传一帧：直接换缓存图（fresh=0），不用等下一次自动拉帧。
      if (msg.tabId === activeTabId.value) {
        previewQuery.value = `fresh=0&v=${Date.now()}`
        previewOk.value = true
      }
    }
  }, false, {
    onOpen: (reconnected) => { if (reconnected) loadState() },
  })
}
const stopStream = () => {
  streamStop.value?.()
  streamStop.value = null
}
const startPreviewTimer = () => {
  if (previewTimer.value) return
  previewTimer.value = setInterval(() => {
    const t = selectedTab.value
    if (!autoPreview.value || !t) return
    if (document.visibilityState !== 'visible') return
    if (!activeProfile.value?.online) return
    // 默认只给 Agent 可见/Agent 创建的标签自动拉帧，避免给人工隐藏标签常驻附加调试器
    if (!t.agentVisible && t.owner !== 'agent') return
    previewQuery.value = `fresh=1&v=${Date.now()}`
    previewOk.value = true
  }, 2500)
}
const stopPreviewTimer = () => {
  if (previewTimer.value) clearInterval(previewTimer.value)
  previewTimer.value = null
}

const selectTab = (t: Tab) => {
  activeTabId.value = t.id
  previewQuery.value = 'fresh=0&v=0'
  previewOk.value = true
}
const hideFav = (t: Tab) => { t.favIconUrl = '' }
const refreshPreview = async () => {
  const t = selectedTab.value
  if (!t) return
  capturing.value = true
  try {
    await post(`/api/browser/tabs/${encodeURIComponent(t.id)}/capture`)
    previewQuery.value = `fresh=0&v=${Date.now()}`
    previewOk.value = true
  } catch { /* 错误已由全局提示 */ } finally {
    capturing.value = false
  }
}
const toggleVisible = async (t: Tab, visible: boolean) => {
  try {
    await post(`/api/browser/tabs/${encodeURIComponent(t.id)}/visibility`, { visible })
    t.agentVisible = visible
    message.success(visible ? '已对 Agent 可见' : '已对 Agent 不可见')
  } catch { /* 全局提示 */ }
}
const activateTab = async (t: Tab) => {
  try { await post(`/api/browser/tabs/${encodeURIComponent(t.id)}/activate`) } catch { /* ignore */ }
}
const closeTab = async (t: Tab) => {
  try { await del(`/api/browser/tabs/${encodeURIComponent(t.id)}`) } catch { /* ignore */ }
}

const openPair = () => {
  pairToken.value = ''
  pairName.value = '我的浏览器'
  pairOpen.value = true
}
const createPair = async () => {
  pairing.value = true
  try {
    const res = await post('/api/browser/profiles', { name: pairName.value.trim() || '我的浏览器' })
    pairToken.value = res.token
    message.success('配对令牌已生成')
    loadState()
  } catch { /* 全局提示 */ } finally {
    pairing.value = false
  }
}
const copyToken = async () => {
  try {
    await navigator.clipboard.writeText(pairToken.value)
    message.success('已复制')
  } catch {
    message.warning('复制失败，请手动选择文本')
  }
}
const downloadExtension = () => {
  window.location.href = '/api/browser/extension.zip'
}
const openAdd = () => {
  addUrl.value = 'https://'
  addVisible.value = false
  addProfileId.value = activeProfile.value?.online ? activeProfile.value.id : (onlineProfiles.value[0]?.id || null)
  addOpen.value = true
}
const submitAdd = async () => {
  const url = addUrl.value.trim()
  if (!/^https?:\/\//i.test(url)) {
    message.warning('请填写 http/https URL')
    return
  }
  adding.value = true
  try {
    await post('/api/browser/tabs', {
      url,
      profileId: addProfileId.value || undefined,
      visible: addVisible.value,
    })
    message.success('已发送到浏览器打开（默认对 Agent 不可见）')
    addOpen.value = false
    loadState()
  } catch { /* 全局提示 */ } finally {
    adding.value = false
  }
}
const openManage = () => { manageOpen.value = true }
const rotateToken = async (p: Profile) => {
  try {
    const res = await post(`/api/browser/profiles/${p.id}/token`)
    pairToken.value = res.token
    pairName.value = p.name
    manageOpen.value = false
    pairOpen.value = true
  } catch { /* 全局提示 */ }
}
const removeProfile = async (p: Profile) => {
  try {
    await del(`/api/browser/profiles/${p.id}`)
    message.success('已撤销配对')
    loadState()
  } catch { /* 全局提示 */ }
}

const fmtWhen = (v: string) => v ? new Date(v).toLocaleTimeString('zh-CN', { hour12: false }) : '-'

watch(profileTabs, (list) => {
  if (!list.some(t => t.id === activeTabId.value)) {
    const first = list.find(t => t.active) || list[0]
    activeTabId.value = first ? first.id : ''
    previewQuery.value = 'fresh=0&v=0'
  }
})
watch(autoPreview, (on) => { if (!on) stopPreviewTimer(); else startPreviewTimer() })

onMounted(() => {
  loadState()
  startStream()
  startPreviewTimer()
})
onActivated(() => {
  loadState()
  startStream()
  startPreviewTimer()
})
onDeactivated(() => {
  stopStream()
  stopPreviewTimer()
})
onUnmounted(() => {
  stopStream()
  stopPreviewTimer()
})
</script>

<style scoped>
.browser-card {
  height: 100%;
  display: flex;
  flex-direction: column;
  min-height: 0;
}
.browser-card :deep(.ant-card-body) {
  display: flex;
  flex-direction: column;
  min-height: 0;
  padding: 0;
  flex: 1 1 0;
  overflow: hidden;
}
.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px;
  border-bottom: 1px solid var(--border-card);
  flex-wrap: wrap;
}
.head-left { display: flex; align-items: center; gap: 8px; min-width: 0; }
.head-left b { white-space: nowrap; }
.switch-label { font-size: 12px; }
.dim { color: var(--color-slate); }
.small { font-size: 12px; }
.dot {
  width: 8px; height: 8px; border-radius: 50%; background: #94a3b8; flex: 0 0 auto;
}
.dot.online { background: var(--color-confirm-green); box-shadow: 0 0 0 3px rgba(16, 185, 129, .16); }
.dot.offline { background: #94a3b8; }
.dot.busy { background: var(--color-action-blue); box-shadow: 0 0 0 3px rgba(59, 130, 246, .18); animation: pulse 1.2s ease-in-out infinite; }
.dot.idle { background: #cbd5e1; }
@keyframes pulse { 0%, 100% { opacity: 1; } 50% { opacity: .45; } }

.guide {
  flex: 1;
  min-height: 320px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  text-align: center;
  gap: 10px;
  padding: 28px;
}
.guide-icon { font-size: 48px; color: var(--color-action-blue); }
.guide h3 { margin: 0; font-size: 17px; }
.guide p { max-width: 620px; margin: 0; }
.guide-steps { display: flex; gap: 10px; flex-wrap: wrap; justify-content: center; margin: 10px 0; }
.guide-step {
  display: flex; align-items: center; gap: 8px;
  padding: 8px 12px; border: 1px solid var(--border-card); border-radius: 999px;
  background: var(--surface-canvas); font-size: 12px;
}
.guide-step span {
  width: 20px; height: 20px; border-radius: 50%; background: var(--color-corporate-blue); color: #fff;
  display: inline-flex; align-items: center; justify-content: center; font-size: 11px;
}

.body { display: flex; flex: 1; min-height: 0; }
.side {
  width: 370px; min-width: 300px; display: flex; flex-direction: column;
  border-right: 1px solid var(--border-card); min-height: 0;
}
.side-head { padding: 10px; border-bottom: 1px solid var(--border-card); display: flex; gap: 8px; align-items: center; }
.profile-select { flex: 1; min-width: 0; }
.tab-list { flex: 1; min-height: 0; overflow-y: auto; padding: 6px; }
.tab-row {
  display: flex; align-items: flex-start; gap: 8px;
  padding: 9px; border-radius: 9px; cursor: pointer;
  border: 1px solid transparent;
}
.tab-row:hover { background: var(--surface-canvas); }
.tab-row.selected { background: var(--bg-selected); border-color: #bfdbfe; }
.fav { width: 18px; height: 18px; border-radius: 4px; margin-top: 2px; flex: 0 0 auto; object-fit: contain; }
.fav-empty { display: flex; align-items: center; justify-content: center; color: var(--color-slate); }
.tab-main { flex: 1; min-width: 0; }
.tab-title { font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.tab-url { color: var(--color-slate); font-size: 11px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.tab-badges { display: flex; gap: 4px; flex-wrap: wrap; margin-top: 4px; }
.tab-badges :deep(.ant-tag) { margin: 0; font-size: 11px; line-height: 18px; }
.tab-ops { display: flex; align-items: center; gap: 2px; flex: 0 0 auto; }
.tab-ops :deep(.ant-btn) { padding: 0 4px; }

.live { flex: 1; min-width: 0; min-height: 0; display: flex; flex-direction: column; }
.live-head {
  padding: 10px 14px; border-bottom: 1px solid var(--border-card);
  display: flex; align-items: center; justify-content: space-between; gap: 10px;
}
.live-title { display: flex; align-items: center; gap: 8px; min-width: 0; }
.live-title :deep(.ant-tag) { margin: 0; }
.live-tab { max-width: 360px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.stage {
  position: relative; min-height: 260px; flex: 1;
  display: flex; align-items: center; justify-content: center;
  background: var(--surface-canvas); overflow: hidden;
}
.shot { width: 100%; height: 100%; object-fit: contain; background: #fff; }
.stage-empty {
  display: flex; flex-direction: column; align-items: center; gap: 8px;
  color: var(--color-slate); text-align: center; padding: 24px;
}
.stage-icon { font-size: 42px; color: #cbd5e1; }
.stage-bar {
  position: absolute; left: 0; right: 0; bottom: 0;
  display: flex; align-items: center; gap: 8px; padding: 6px 10px;
  background: rgba(15, 23, 42, .72); color: #e2e8f0; font-size: 12px;
}
.stage-bar :deep(.ant-tag) { margin: 0; }
.stage-url { flex: 1; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.timeline { height: 240px; display: flex; flex-direction: column; border-top: 1px solid var(--border-card); min-height: 0; }
.timeline-head { display: flex; align-items: center; justify-content: space-between; padding: 8px 14px; }
.timeline-list { flex: 1; overflow-y: auto; padding: 0 10px 10px; }
.act { display: flex; gap: 9px; padding: 8px; border-radius: 8px; }
.act:hover { background: var(--surface-canvas); }
.act-dot { width: 18px; display: flex; justify-content: center; padding-top: 2px; color: var(--color-slate); }
.act.ok .act-dot { color: var(--color-confirm-green); }
.act.error .act-dot { color: #dc2626; }
.act.running .act-dot { color: var(--color-action-blue); }
.act-main { min-width: 0; flex: 1; }
.act-line { display: flex; align-items: center; gap: 4px; flex-wrap: wrap; }
.act-line :deep(.ant-tag) { margin: 0; }
.act-summary { color: var(--color-ink); font-size: 12px; }
.act-tab { color: var(--color-slate); font-size: 11px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.act-error { color: #dc2626; font-size: 12px; white-space: pre-wrap; }

.token-box { border: 1px solid var(--border-card); border-radius: 8px; padding: 10px; background: var(--surface-canvas); margin: 8px 0 14px; }
.token-label { font-size: 12px; color: var(--color-slate); margin-bottom: 6px; }
.token-value { display: flex; align-items: center; gap: 8px; }
.token-value code { flex: 1; word-break: break-all; background: var(--surface-card); padding: 6px 8px; border-radius: 6px; border: 1px solid var(--border-card); }
.pair-steps { display: flex; flex-direction: column; gap: 8px; }
.code-block { background: var(--surface-canvas); border: 1px solid var(--border-card); border-radius: 8px; padding: 10px; white-space: pre-wrap; margin: 0; }
.modal-actions { display: flex; justify-content: flex-end; gap: 8px; margin-top: 16px; }
@media (max-width: 1100px) {
  .side { width: 300px; }
  .timeline { height: 200px; }
}
@media (max-width: 767px) {
  .body { flex-direction: column; }
  .side { width: 100%; min-width: 0; max-height: 42%; border-right: 0; border-bottom: 1px solid var(--border-card); }
  .stage { min-height: 200px; }
}
</style>
