// 临时预览入口：核对会话搜索态样式，核对完删除
import { createApp, h } from 'vue'
import Antd, { ConfigProvider, message, theme as antd } from 'ant-design-vue'
import { antdLocale, i18n } from './i18n'
import './styles/tokens.css'
import OpsAgentWorkbench from './components/OpsAgentWorkbench.vue'
import { useOpsAgent } from './store/opsagent'

;(message as any).error = () => {}
document.documentElement.setAttribute('data-theme', 'dark')

const themeCfg = {
  algorithm: antd.darkAlgorithm,
  token: {
    colorPrimary: '#3b82f6', colorInfo: '#3b82f6', colorLink: '#3b82f6',
    borderRadius: 8, colorBgLayout: '#141414', colorBorderSecondary: '#333333',
    fontFamily: "'Inter', ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, 'PingFang SC', 'Microsoft YaHei', sans-serif",
  },
}

const ops = useOpsAgent()
ops.open = true

createApp({
  render: () => h(ConfigProvider, { theme: themeCfg, locale: antdLocale() }, { default: () => h(OpsAgentWorkbench) }),
}).use(i18n).use(Antd).mount('#app')

setTimeout(() => (document.querySelector('.om-search-toggle') as HTMLElement | null)?.click(), 300)
