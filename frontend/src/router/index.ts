import { createRouter, createWebHistory } from 'vue-router'
import { useAuth } from '../store/auth'
import { usePluginMenu } from '../store/pluginMenu'
import { t } from '../i18n'

// 安全入口 base：后端在启用隐秘入口时于 index.html 注入 window.__ZJPANEL_BASE__；
// 未启用时为空串，等价于根路径部署。vue-router 内部路由仍以 /dashboard 等为准，base 仅影响浏览器 URL 前缀。
export const ENTRY_BASE: string = (window as any).__ZJPANEL_BASE__ || ''

// 路由 → i18n 标题键：浏览器标签栏显示当前页面名称，多标签时一眼区分
const TITLE_MAP: Record<string, string> = {
  '/dashboard': 'layout.menu.dashboard',
  '/apps': 'layout.menu.apps',
  '/nginx': 'layout.menu.nginx',
  '/terminal': 'layout.routeTitle.terminal',
  '/hosts': 'layout.menu.hosts',
  '/certs': 'layout.menu.certs',
  '/map': 'layout.routeTitle.map',
  '/monitor': 'layout.menu.monitor',
  '/security': 'layout.menu.waf',
  '/waf': 'layout.menu.waf',
  '/mcp': 'layout.menu.mcp',
  '/plugins': 'layout.menu.plugins',
  '/settings': 'layout.menu.settings',
  '/login': 'layout.routeTitle.login',
}

// 页面 chunk 加载器集中定义：路由表与菜单预热共用同一份 import。
// 菜单 hover/空闲时提前触发 import，点击时模块已在内存里，路由切换不再等网络。
type PageLoader = () => Promise<any>
const pageLoaders: Record<string, PageLoader> = {
  '/login': () => import('../views/Login.vue'),
  '/layout': () => import('../layout/MainLayout.vue'),
  '/apps': () => import('../views/AppsPage.vue'),
  '/dashboard': () => import('../views/Dashboard.vue'),
  '/nginx': () => import('../views/NginxConf.vue'),
  '/terminal': () => import('../views/TerminalPage.vue'),
  '/hosts': () => import('../views/HostsPage.vue'),
  '/certs': () => import('../views/CertsPage.vue'),
  '/map': () => import('../views/MapPage.vue'),
  '/monitor': () => import('../views/MonitorPage.vue'),
  '/waf': () => import('../views/WafPage.vue'),
  '/mcp': () => import('../views/McpPage.vue'),
  '/plugins': () => import('../views/PluginsPage.vue'),
  '/settings': () => import('../views/SettingsPage.vue'),
  '/plugin': () => import('../views/PluginFrame.vue'),
}

// 主菜单里代码体积较大的页面：编辑器/终端依赖单独 chunk，按需预热避免拖慢首屏
export const HEAVY_ROUTE_PATHS = ['/nginx', '/terminal', '/settings']

// 预热一个页面 chunk：只下载模块，不执行页面逻辑；失败静默，真正导航时 router 会再次加载并报错
export function prefetchRoute(path: string): void {
  const loader = path.startsWith('/plugin/') ? pageLoaders['/plugin'] : pageLoaders[path]
  if (!loader) return
  void loader().catch(() => { /* 网络失败/离线时保持原状，点击时正常重试 */ })
}

const router = createRouter({
  history: createWebHistory(ENTRY_BASE),
  routes: [
    { path: '/login', component: pageLoaders['/login'], meta: { public: true } },
    {
      path: '/',
      component: pageLoaders['/layout'],
      children: [
        { path: '', redirect: '/dashboard' },
        { path: 'apps', component: pageLoaders['/apps'] },
        { path: 'sites', redirect: '/apps' },
        { path: 'compose', redirect: '/apps' },
        { path: 'docker', redirect: '/apps' },
        { path: 'dashboard', component: pageLoaders['/dashboard'] },
        { path: 'nginx', component: pageLoaders['/nginx'] },
        { path: 'terminal', component: pageLoaders['/terminal'] },
        { path: 'hosts', component: pageLoaders['/hosts'] },
        { path: 'certs', component: pageLoaders['/certs'] },
        { path: 'map', component: pageLoaders['/map'] },
        { path: 'monitor', component: pageLoaders['/monitor'] },
        { path: 'security', redirect: '/waf' },
        // WAF 与「WAF 规则」已合并为一个页面：旧地址保留重定向，书签不失效
        { path: 'waf', component: pageLoaders['/waf'] },
        { path: 'waf/rules', redirect: '/waf' },
        { path: 'mcp', component: pageLoaders['/mcp'] },
        { path: 'plugins', component: pageLoaders['/plugins'] },
        { path: 'settings', component: pageLoaders['/settings'] },
        { path: 'plugin/:id', component: pageLoaders['/plugin'] },
      ],
    },
    { path: '/:pathMatch(.*)*', redirect: '/' },
  ],
})

router.afterEach((to) => {
  const base = 'ZJPanel'
  const matched = Object.entries(TITLE_MAP).find(([prefix]) => to.path.startsWith(prefix))
  let title: string | undefined
  if (to.path.startsWith('/plugin/')) {
    // 插件页标题用后端本地化后的显示名，不再显示内部 ID（菜单未加载时回落 ID）
    const id = String(to.params.id || '')
    const menus = usePluginMenu()
    const name = menus.items.find(i => i.pluginId === id)?.title || id
    title = t('layout.pluginTab', { name })
  } else if (matched) {
    title = t(matched[1])
  }
  document.title = title ? `${title} - ${base}` : base
})

// 登录态复核降频：不再每次点菜单都打一发 /api/auth/status（慢网络下会与页面接口抢连接），
// 改为最多 5 分钟复核一次；真正过期由 401 响应拦截器统一跳登录页。
const AUTH_RECHECK_MS = 5 * 60 * 1000
let lastAuthCheck = 0

router.beforeEach(async (to) => {
  const auth = useAuth()
  if (to.meta.public) return true
  // 首次进入面板：同步校验登录态（必须等结果，防止未登录进入后台页面）
  if (!auth.checked) {
    try {
      await auth.refresh()
      lastAuthCheck = Date.now()
    } catch {
      return { path: '/login' }
    }
  }
  if (!auth.loggedIn) return { path: '/login' }
  // 已校验过登录态：乐观放行立即切换页面，后台低频复核
  if (!to.path.startsWith('/login') && Date.now() - lastAuthCheck > AUTH_RECHECK_MS) {
    lastAuthCheck = Date.now()
    auth.refresh().catch(() => { /* 401 已由拦截器统一处理 */ })
  }
  return true
})

export default router
