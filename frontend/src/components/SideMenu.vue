<template>
  <a-menu :theme="ui.isDark ? 'dark' : 'light'" mode="inline" :selected-keys="selected" @click="$emit('navigate', $event)">
    <a-menu-item
      v-for="m in MAIN_MENUS" :key="m.key"
      @mouseenter="intent(m.key)" @focus="intent(m.key)" @pointerdown="intent(m.key)"
    >
      <template #icon><component :is="m.icon" /></template>{{ m.title }}
    </a-menu-item>
    <a-menu-divider v-if="pluginMenus.length" />
    <a-menu-item
      v-for="pm in pluginMenus" :key="'/plugin/' + pm.pluginId" :title="pm.title"
      @mouseenter="intent(pm.path || '/plugin/' + pm.pluginId)" @focus="intent(pm.path || '/plugin/' + pm.pluginId)" @pointerdown="intent(pm.path || '/plugin/' + pm.pluginId)"
    >
      <template #icon><component :is="pluginIcon(pm.icon)" /></template>{{ pm.title }}
    </a-menu-item>
  </a-menu>
</template>

<script setup lang="ts">
import { useTheme } from '../store/theme'
import {
  AppstoreOutlined, ClusterOutlined, CodeOutlined,
  SafetyCertificateOutlined, DashboardOutlined, SafetyOutlined,
  ApiOutlined, AppstoreAddOutlined, SettingOutlined, CloudServerOutlined,
  // 插件菜单图标池（icon 名来自插件 manifest 的 menu.icon，kebab-case）
  ThunderboltOutlined, DatabaseOutlined, ClockCircleOutlined,
  CloudOutlined, FileTextOutlined, FolderOutlined, KeyOutlined,
  LinkOutlined, MailOutlined, BellOutlined, ToolOutlined,
  GlobalOutlined, HddOutlined, RocketOutlined, SearchOutlined,
  BugOutlined, BookOutlined, TableOutlined, UserOutlined,
  TeamOutlined, PushpinOutlined, AlertOutlined, ClearOutlined,
} from '@ant-design/icons-vue'
import type { FunctionalComponent } from 'vue'

defineProps<{ selected: string[]; pluginMenus: { pluginId: string; title: string; icon: string; path: string }[] }>()
const emit = defineEmits<{
  (e: 'navigate', payload: { key: string }): void
  (e: 'prefetch', key: string): void
}>()
const ui = useTheme()

// 主菜单数据化：模板只负责渲染，hover/键盘聚焦时发出 prefetch 意图，提前加载目标页 chunk
const MAIN_MENUS: { key: string; title: string; icon: FunctionalComponent }[] = [
  { key: '/dashboard', title: '仪表盘', icon: AppstoreOutlined },
  { key: '/apps', title: '应用', icon: ClusterOutlined },
  { key: '/nginx', title: 'Nginx', icon: CodeOutlined },
  { key: '/hosts', title: '主机', icon: CloudServerOutlined },
  { key: '/browser', title: '浏览器', icon: GlobalOutlined },
  { key: '/certs', title: '证书', icon: SafetyCertificateOutlined },
  { key: '/monitor', title: '监控', icon: DashboardOutlined },
  { key: '/waf', title: 'WAF', icon: SafetyOutlined },
  { key: '/mcp', title: 'MCP', icon: ApiOutlined },
  { key: '/plugins', title: '插件', icon: AppstoreAddOutlined },
  { key: '/settings', title: '设置', icon: SettingOutlined },
]
const intent = (key: string) => emit('prefetch', key)

// icon 名 → 组件映射；未收录的名字回落闪电（内置插件实际使用：clock-circle / database / thunderbolt）
const PLUGIN_ICONS: Record<string, FunctionalComponent> = {
  'thunderbolt': ThunderboltOutlined,
  'database': DatabaseOutlined,
  'clock-circle': ClockCircleOutlined,
  'clock': ClockCircleOutlined,
  'cloud': CloudOutlined,
  'cloud-server': CloudOutlined,
  'file': FileTextOutlined,
  'file-text': FileTextOutlined,
  'folder': FolderOutlined,
  'key': KeyOutlined,
  'link': LinkOutlined,
  'mail': MailOutlined,
  'bell': BellOutlined,
  'tool': ToolOutlined,
  'global': GlobalOutlined,
  'hdd': HddOutlined,
  'rocket': RocketOutlined,
  'search': SearchOutlined,
  'bug': BugOutlined,
  'book': BookOutlined,
  'table': TableOutlined,
  'user': UserOutlined,
  'team': TeamOutlined,
  'pushpin': PushpinOutlined,
  'alert': AlertOutlined,
  'clear': ClearOutlined,
}
const pluginIcon = (name?: string) => PLUGIN_ICONS[(name || '').trim().toLowerCase()] || ThunderboltOutlined
</script>
