import { createApp } from 'vue'
import { createPinia } from 'pinia'
import installLoginComponents from './loginComponents'
import 'ant-design-vue/dist/reset.css'
// 企业简洁风设计令牌：先于业务组件加载，供全局样式与各页面引用
import './styles/tokens.css'
// xterm 终端基础样式（缺省时内部 helper textarea 会以原生输入框形态暴露、终端渲染错乱）
import '@xterm/xterm/css/xterm.css'
import App from './App.vue'
import router from './router'
import { LOCALE, i18n } from './i18n'

// 语言由浏览器首选语言一次性协商；HTML lang 与运行时保持一致，供无障碍/拼写检查使用。
document.documentElement.lang = LOCALE

const app = createApp(App)
app.use(createPinia())
app.use(i18n)
app.use(installLoginComponents)

// 登录只需表单。路由组件解析完成、首次渲染前，再安装面板实际用到的组件。
let panelInstalled = false
router.beforeResolve(async to => {
  if (panelInstalled || to.meta.public) return
  const { default: install } = await import('./panelComponents')
  if (!panelInstalled) {
    app.use(install)
    panelInstalled = true
  }
})
app.use(router)
app.mount('#app')
