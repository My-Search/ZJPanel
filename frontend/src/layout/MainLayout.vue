<template>
  <a-layout class="app-shell">
    <!-- 桌面：固定侧栏；移动：抽屉 -->
    <a-layout-sider
      v-if="!isMobile"
      v-model:collapsed="collapsed"
      collapsible
      :theme="ui.isDark ? 'dark' : 'light'"
      :width="220"
    >
      <div class="logo"><img src="/favicon.svg" alt="" class="logo-mark" /> {{ collapsed ? '' : 'ZJPanel' }}</div>
      <SideMenu :selected="selected" :plugin-menus="pluginMenus" @navigate="onMenu" @prefetch="prefetchRoute" />
    </a-layout-sider>
    <a-drawer
      v-else
      v-model:open="drawerOpen"
      placement="left"
      :width="220"
      :closable="false"
      :body-style="{ padding: 0 }"
      class="nav-drawer"
    >
      <div class="logo"><img src="/favicon.svg" alt="" class="logo-mark" /> ZJPanel</div>
      <SideMenu :selected="selected" :plugin-menus="pluginMenus" @navigate="onMenu" @prefetch="prefetchRoute" />
    </a-drawer>

    <a-layout class="main-col">
      <a-layout-header class="header">
        <div class="header-left">
          <a-button v-if="isMobile" type="text" class="menu-btn" :title="t('layout.openMenu')" @click="drawerOpen = true">
            <MenuOutlined />
          </a-button>
          <span class="ver"><span class="ver-brand">ZJPanel </span>{{ fmtVer(version) }}</span>
        </div>
        <a-space :size="4">
          <OpsAgentWorkbench />
          <NotifyBell />
          <a-dropdown>
            <a-button type="text" class="theme-btn" :title="t('layout.theme.title', { name: themeLabel })">
              <SkinOutlined />
            </a-button>
            <template #overlay>
              <a-menu :selected-keys="[ui.mode]" @click="onThemeChange">
                <a-menu-item key="light">{{ t('layout.theme.light') }}</a-menu-item>
                <a-menu-item key="dark">{{ t('layout.theme.dark') }}</a-menu-item>
                <a-menu-item key="system">{{ t('layout.theme.system') }}</a-menu-item>
              </a-menu>
            </template>
          </a-dropdown>
          <a-dropdown>
            <span class="user" :title="auth.username || 'admin'"><UserOutlined /> <span v-if="!isMobile">{{ auth.username || 'admin' }}</span></span>
            <template #overlay>
              <a-menu>
                <a-menu-item key="logout" @click="doLogout">{{ t('layout.logout') }}</a-menu-item>
              </a-menu>
            </template>
          </a-dropdown>
        </a-space>
      </a-layout-header>
      <a-layout-content class="content">
        <!-- 菜单点击立即给出反馈：选中态在 10~20ms 内上屏；页面挂载慢于 120ms 才铺骨架，
             避免本地/已缓存页在 80~100ms 完成时闪一下白。 -->
        <div class="nav-progress" :class="{ on: navVisible }" aria-hidden="true"><span></span></div>
        <router-view v-slot="{ Component, route }">
          <keep-alive :include="cachedViews">
            <component :is="Component" :key="route.path" />
          </keep-alive>
        </router-view>
        <!-- chunk 下载超过 120ms 时才铺骨架：避免已预热页面切一下闪白；
             慢网下用户立刻看到「页面已切换、内容正在加载」，而不是旧页卡住不动。 -->
        <div
          v-if="navVisible"
          class="nav-skeleton" aria-busy="true"
          :style="{ left: isMobile ? '0' : (collapsed ? '80px' : '220px'), top: isMobile ? '56px' : '64px' }"
        >
          <div class="sk-block sk-title"></div>
          <div class="sk-block sk-card"></div>
          <div class="sk-block sk-card tall"></div>
        </div>
      </a-layout-content>
    </a-layout>
  </a-layout>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, provide, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter, isNavigationFailure, NavigationFailureType } from 'vue-router'
import { getQuiet, put, fmtVer, wsTopic } from '../api'
import { browserLocale, currentLocale, hasLocaleOverride, setLocale, storeLocaleMirror, type LocaleCode } from '../i18n'
import { prefetchRoute, HEAVY_ROUTE_PATHS } from '../router'
import { browserTimezone, setPanelTimezone, storeTimezoneMirror } from '../utils/timezone'
import { useAuth } from '../store/auth'
import { useTheme, type ThemeMode } from '../store/theme'
import { usePluginMenu } from '../store/pluginMenu'
import { useNotify } from '../store/notify'
import SideMenu from '../components/SideMenu.vue'
import NotifyBell from '../components/NotifyBell.vue'
import OpsAgentWorkbench from '../components/OpsAgentWorkbench.vue'
import { MenuOutlined, SkinOutlined, UserOutlined } from '@ant-design/icons-vue'

const route = useRoute()
const router = useRouter()
const auth = useAuth()
const ui = useTheme()
const { t } = useI18n()
const menus = usePluginMenu()
const collapsed = ref(false)
const drawerOpen = ref(false)
const version = ref('')
// 仪表盘等页面共享同一份版本号（避免各页面重复请求 /api/update/current）
provide('panelVersion', version)
const pluginMenus = computed(() => menus.items)
const isMobile = ref(false)

// 菜单点击的即时反馈：pendingPath 让选中态先于路由解析切换；慢导航才显示顶部进度条。
const pendingPath = ref('')
const navBusy = ref(false)
const navVisible = ref(false)
let navBarTimer: any = null
let idleTimer: any = null
let idlePrefetchStopped = false
let stopPluginMenuWs: (() => void) | undefined

const stopIdlePrefetch = () => { idlePrefetchStopped = true; clearTimeout(idleTimer) }

// 首屏稳定后按空闲逐页预热主菜单 chunk：点击时模块已在内存里，路由不再等网络。
// 2G/3G/省流量模式只预热轻量页，重页面留给菜单 hover；快速网络后台预热全量。
const IDLE_ROUTES = ['/dashboard', '/apps', '/hosts', '/certs', '/map', '/waf', '/mcp', '/plugins']
const scheduleIdlePrefetch = () => {
  const conn: any = (navigator as any).connection
  if (conn?.saveData) return
  const slow = /2g|3g/i.test(String(conn?.effectiveType || ''))
  const queue = slow ? IDLE_ROUTES : [...IDLE_ROUTES, ...HEAVY_ROUTE_PATHS]
  let i = 0
  const step = () => {
    if (idlePrefetchStopped || i >= queue.length) return
    prefetchRoute(queue[i++])
    idleTimer = setTimeout(step, slow ? 1000 : 220)
  }
  idleTimer = setTimeout(step, 1200)
}

// keep-alive 白名单：组件名需与页面文件名一致（SFC 默认继承文件名，但 vite 插件已显式注入 name）
const cachedViews = [
  'AppsPage', 'Dashboard', 'NginxConf', 'TerminalPage', 'HostsPage', 'CertsPage',
  'MapPage', 'McpPage', 'PluginsPage', 'SettingsPage', 'WafPage',
]

const mq = window.matchMedia('(max-width: 767px)')
const syncViewport = () => { isMobile.value = mq.matches; if (!mq.matches) drawerOpen.value = false }

const themeLabel = computed(() => t(`layout.theme.${ui.mode}`))

const selected = computed(() => {
  const p = pendingPath.value || route.path
  // WAF 只有一个菜单项：/waf 与旧地址 /waf/rules、/security 都归到它
  const hit = ['/dashboard', '/apps', '/nginx', '/hosts', '/terminal', '/certs', '/map', '/waf', '/security', '/mcp', '/plugins', '/settings']
    .find(k => p.startsWith(k))
  if (hit) return [hit]
  const pm = p.match(/^\/plugin\/([^/]+)/)
  if (pm) return ['/plugin/' + pm[1]]
  return []
})

const onMenu = ({ key }: { key: string }) => {
  drawerOpen.value = false
  if (key === route.path) return
  const target = key
  // 先高亮菜单、再发起导航：chunk 还没下载完时用户也能立刻看到「已选中」反馈。
  // router.push 放到下一帧，避免页面挂载/首屏渲染把这次高亮一起拖到 100ms 后才上屏。
  pendingPath.value = target
  stopIdlePrefetch()
  prefetchRoute(target)
  requestAnimationFrame(() => {
    // 再隔一个宏任务，确保选中态先完成一次绘制，再开始可能阻塞主线程的页面挂载
    setTimeout(() => {
      if (pendingPath.value !== target) return // 等待期间又点了别的菜单：交给最后一次点击
      router.push(target).catch(() => {
        // 快速连点菜单时旧导航会被新导航取消，别把新目标的选中态/骨架一起清掉
        if (pendingPath.value !== target) return
        pendingPath.value = ''
        navBusy.value = false
        navVisible.value = false
        clearTimeout(navBarTimer)
      })
    }, 0)
  })
}
const onThemeChange = ({ key }: { key: string }) => ui.setMode(key as ThemeMode)

const doLogout = async () => {
  await auth.logout()
  router.push('/login')
}

// 顶栏版本号只是展示信息：取不到保持空串，失败不弹全局 toast
const loadVersion = async () => {
  try { version.value = (await getQuiet<any>('/api/update/current')).version } catch { /* ignore */ }
}

// 登录后同步语言偏好：
//   - 尚无偏好 → 用当前浏览器语言落一次 manual 种子，之后访问不再自动覆盖；
//   - auto → 每次打开面板把浏览器语言写回；
//   - manual → 只同步本地镜像，服务端值变化时即时切 UI（不多写库）。
const isLocaleCode = (v?: string): v is LocaleCode => v === 'zh-CN' || v === 'en-US'
const syncLocalePreference = async () => {
  if (hasLocaleOverride()) return // 调试覆盖不写生产设置
  try {
    const st = await getQuiet<{ mode?: string; locale?: string; initialized?: boolean }>('/api/settings/locale')
    const browser = browserLocale()
    if (!st?.initialized) {
      await put('/api/settings/locale', { mode: 'manual', locale: browser }, { silent: true })
      storeLocaleMirror('manual', browser)
      return
    }
    if (st.mode === 'auto') {
      await put('/api/settings/locale', { mode: 'auto', locale: browser }, { silent: true })
      storeLocaleMirror('auto', browser)
      return
    }
    const manual = isLocaleCode(st.locale) ? st.locale : browser
    storeLocaleMirror('manual', manual)
    if (manual !== currentLocale()) setLocale(manual)
  } catch { /* 静默：未登录/网络波动由统一拦截器兜底 */ }
}

// 登录后同步面板时区：
//   - 尚未设置 → 用浏览器时区落一次种子（之后访问不再自动覆盖）；
//   - 已设置 → 只同步本地镜像，页面时间显示与定时任务都按该时区。
const syncTimezonePreference = async () => {
  try {
    const st = await getQuiet<{ timezone?: string; initialized?: boolean }>('/api/settings/timezone')
    const browser = browserTimezone()
    if (!st?.initialized) {
      await put('/api/settings/timezone', { timezone: browser }, { silent: true })
      storeTimezoneMirror(browser)
      setPanelTimezone(browser)
      return
    }
    const tz = st.timezone || browser
    storeTimezoneMirror(tz)
    setPanelTimezone(tz)
  } catch { /* 静默：未登录/网络波动由统一拦截器兜底 */ }
}

// 路由开始/结束统一驱动进度条：菜单点击、浏览器前进后退、代码内跳转都覆盖。
// 120ms 内完成的导航（命中预热/本地缓存）不画骨架，避免每次切换闪一下。
let removeNavBefore: (() => void) | undefined
let removeNavAfter: (() => void) | undefined

onMounted(() => {
  syncViewport()
  mq.addEventListener('change', syncViewport)
  loadVersion()
  syncLocalePreference()
  syncTimezonePreference()
  menus.load()
  // 插件菜单角标（如 Agent 浏览器已打开标签页数）：增量推送，不重拉整份菜单；
  // 断线重连后补拉一次，避免连接期间的变化丢失。
  stopPluginMenuWs = wsTopic('plugin-menu', (msg: any) => {
    if (!msg?.pluginId) return
    menus.applyBadge(String(msg.pluginId), Number(msg.badge) || 0)
  }, false, { onOpen: (reconnected) => { if (reconnected) menus.load(true) } })
  useNotify().fetchUnread()
  scheduleIdlePrefetch()
  removeNavBefore = router.beforeEach((to, from) => {
    if (to.path !== from.path) {
      navBusy.value = true
      clearTimeout(navBarTimer)
      navBarTimer = setTimeout(() => { if (navBusy.value) navVisible.value = true }, 120)
    }
    return true
  })
  removeNavAfter = router.afterEach((_to, _from, failure) => {
    // 被后续导航取消的旧导航不要收尾，否则连点时会闪回旧菜单高亮
    if (isNavigationFailure(failure, NavigationFailureType.cancelled)) return
    navBusy.value = false
    navVisible.value = false
    pendingPath.value = ''
    clearTimeout(navBarTimer)
  })
})
onUnmounted(() => {
  mq.removeEventListener('change', syncViewport)
  removeNavBefore?.()
  removeNavAfter?.()
  stopIdlePrefetch()
  stopPluginMenuWs?.()
  clearTimeout(navBarTimer)
})
</script>

<style scoped>
/* 字标：18px/600 深灰（Top Navigation 规范） */
.logo { height: 56px; font-size: 18px; font-weight: 600; display: flex; align-items: center; justify-content: center; gap: 8px; }
.logo-mark { width: 26px; height: 26px; border-radius: 8px; }
/* 顶栏 64px：白底、底部 1px 浅灰描边、无阴影 */
.header { padding: 0 24px; display: flex; align-items: center; justify-content: space-between; height: 64px; line-height: 64px; }
.header-left { display: flex; align-items: center; gap: 4px; min-width: 0; }
.ver { font-size: 12px; white-space: nowrap; }
.user { cursor: pointer; padding: 0 8px; font-size: 14px; }
.menu-btn, .theme-btn { padding: 0 8px; }
/* 应用外壳锁定为一屏：document 永不滚动，顶栏/侧栏始终固定可见 */
.app-shell { height: 100vh; height: 100dvh; overflow: hidden; }
/* 右侧纵向列允许收缩，把剩余高度交给 .content */
.main-col { min-height: 0; min-width: 0; }
/* 内容区是唯一滚动容器：页面根节点撑满剩余视口（内容少时无「卡片下面悬一截背景」
   的空档）；内容超高时在本区域内部滚动，不再带动整页（overscroll-behavior 阻断滚动链）。 */
.content { margin: 24px; display: flex; flex-direction: column; min-height: 0; overflow-y: auto; overflow-x: hidden; overscroll-behavior: contain; scrollbar-gutter: stable; }
.content > :deep(*) { flex: 1 0 auto; }
/* 路由切换顶部细进度条：只在页面挂载慢于 120ms 时出现，给「点击已生效」的即时反馈 */
.nav-progress {
  position: fixed; top: 64px; left: 0; right: 0; height: 2px; z-index: 1100;
  opacity: 0; pointer-events: none; transition: opacity .12s ease;
}
.nav-progress.on { opacity: 1; }
.nav-progress span {
  display: block; height: 100%; width: 34%; border-radius: 2px;
  background: linear-gradient(90deg, transparent, var(--color-action-blue, #3b82f6), transparent);
  animation: nav-progress-move 1.1s ease-in-out infinite;
}
@keyframes nav-progress-move {
  from { transform: translateX(-100%); }
  to { transform: translateX(400%); }
}
@media (prefers-reduced-motion: reduce) {
  .nav-progress span { animation-duration: 2.4s; }
}
@media (max-width: 767px) {
  .nav-progress { top: 56px; }
}
/* 慢导航骨架页：铺满内容区（保留顶栏与侧栏），让点击后立刻看到「已切页」 */
.nav-skeleton {
  position: fixed; right: 0; bottom: 0; z-index: 1050;
  display: flex; flex-direction: column; gap: 16px; padding: 24px;
  background: var(--color-slate-mist, #f8fafc);
}
html[data-theme='dark'] .nav-skeleton { background: var(--color-slate-mist, #141414); }
.sk-block {
  position: relative; overflow: hidden; border-radius: 12px;
  background: rgba(148, 163, 184, .18);
}
.sk-block::after {
  content: ''; position: absolute; inset: 0; transform: translateX(-100%);
  background: linear-gradient(90deg, transparent, rgba(255, 255, 255, .38), transparent);
  animation: sk-shimmer 1.2s ease-in-out infinite;
}
html[data-theme='dark'] .sk-block::after {
  background: linear-gradient(90deg, transparent, rgba(255, 255, 255, .08), transparent);
}
.sk-title { width: 160px; height: 20px; flex: 0 0 auto; }
.sk-card { height: 112px; flex: 0 0 auto; }
.sk-card.tall { height: 180px; }
@keyframes sk-shimmer {
  from { transform: translateX(-100%); }
  to { transform: translateX(100%); }
}
@media (prefers-reduced-motion: reduce) {
  .sk-block::after { animation: none; }
}
@media (max-width: 767px) {
  .nav-skeleton { padding: 12px; gap: 12px; }
}
/* 顶栏：浅色白底 + 1px 底描边（无阴影）；深色统一为面板深灰底 + 暗描边 */
html[data-theme='light'] .header { background: #fff !important; border-bottom: 1px solid #e5e7eb; box-shadow: none; color: #0f172a; }
html[data-theme='dark'] .header { background: #141414 !important; border-bottom: 1px solid #2b2b2b; box-shadow: none; color: #e6e6e6; }
html[data-theme='light'] .ver { color: #64748b; }
html[data-theme='dark'] .ver { color: #94a3b8; }
html[data-theme='light'] .logo { color: #0f172a; }
html[data-theme='dark'] .logo { color: #e6e6e6; }
html[data-theme='light'] .user { color: #334155; }
html[data-theme='dark'] .user { color: #e6e6e6; }
html[data-theme='light'] .theme-btn, html[data-theme='light'] .menu-btn { color: #334155; }
html[data-theme='dark'] .theme-btn, html[data-theme='dark'] .menu-btn { color: #e6e6e6; }
/* 侧栏：浅色白底 + 右侧 1px 描边；深色统一为面板深灰底（替代默认深蓝 #001529） */
.app-shell :deep(.ant-layout-sider) { border-right: 1px solid #e5e7eb; }
html[data-theme='dark'] .app-shell :deep(.ant-layout-sider) { background: #141414; border-right-color: #2b2b2b; }
/* 侧栏菜单独立滚动：antd 给 sider 只留了 48px 折叠条内边距，菜单比可视高度长时
   （主菜单 9 项 + 插件若干项）会直接溢出到折叠条上——最后一项（如 Webhooks）把整条
   折叠按钮压住，点不到也看不见。这里把 logo 固定、菜单区自己滚，菜单再长也不会
   越过折叠条，短窗口里所有菜单项也都能滚到。 */
.app-shell :deep(.ant-layout-sider-children) {
  display: flex;
  flex-direction: column;
  min-height: 0;
  overflow: hidden;
}
.app-shell :deep(.ant-layout-sider-children > .logo) { flex: 0 0 auto; }
.app-shell :deep(.ant-layout-sider-children > .ant-menu) {
  flex: 1 1 auto;
  min-height: 0;
  overflow-x: hidden;
  overflow-y: auto;
  overscroll-behavior: contain;
  scrollbar-width: thin;
  scrollbar-color: rgba(148, 163, 184, .35) transparent;
}
/* 细滚动条：与面板的描边/灰阶一致，避免深色下出现一条亮白槽 */
.app-shell :deep(.ant-layout-sider-children > .ant-menu)::-webkit-scrollbar { width: 6px; }
.app-shell :deep(.ant-layout-sider-children > .ant-menu)::-webkit-scrollbar-track { background: transparent; }
.app-shell :deep(.ant-layout-sider-children > .ant-menu)::-webkit-scrollbar-thumb {
  border-radius: 3px;
  background: rgba(148, 163, 184, .32);
}
.app-shell :deep(.ant-layout-sider-children > .ant-menu)::-webkit-scrollbar-thumb:hover {
  background: rgba(148, 163, 184, .5);
}
html[data-theme='dark'] .app-shell :deep(.ant-layout-sider-children > .ant-menu) {
  scrollbar-color: rgba(255, 255, 255, .18) transparent;
}
html[data-theme='dark'] .app-shell :deep(.ant-layout-sider-children > .ant-menu)::-webkit-scrollbar-thumb {
  background: rgba(255, 255, 255, .16);
}
html[data-theme='dark'] .app-shell :deep(.ant-layout-sider-children > .ant-menu)::-webkit-scrollbar-thumb:hover {
  background: rgba(255, 255, 255, .3);
}
/* 窗口不高时把菜单行高收紧 2px：14 项菜单刚好在折叠条上方排完，不必先滚一下
   才看到最后一个插件；再矮于约 660px 就交给上面的滚动容器。 */
@media (max-height: 820px) {
  .app-shell :deep(.ant-layout-sider-children > .ant-menu > .ant-menu-item),
  .app-shell :deep(.ant-layout-sider-children > .ant-menu > .ant-menu-submenu > .ant-menu-submenu-title) {
    height: 38px;
    line-height: 38px;
    margin-block: 3px;
  }
}
/* 折叠按钮弱化：去掉 antd 默认的色块背景，平时隐入侧栏，hover 才略提亮 */
.app-shell :deep(.ant-layout-sider-trigger),
.app-shell :deep(.ant-layout-sider-trigger:hover) { background: transparent; }
html[data-theme='dark'] .app-shell :deep(.ant-layout-sider-trigger) { color: rgba(255,255,255,.35); }
html[data-theme='dark'] .app-shell :deep(.ant-layout-sider-trigger:hover) { color: rgba(255,255,255,.75); }
html[data-theme='light'] .app-shell :deep(.ant-layout-sider-trigger) { color: rgba(0,0,0,.35); }
html[data-theme='light'] .app-shell :deep(.ant-layout-sider-trigger:hover) { color: rgba(0,0,0,.75); }
@media (max-width: 767px) {
  .content { margin: 10px; }
  .header { padding: 0 6px; height: 56px; line-height: 56px; }
  /* 窄屏顶栏只留版本号，避免和右侧四个入口抢宽度 */
  .ver-brand { display: none; }
  .user { padding: 0 4px; font-size: 15px; }
}
</style>
