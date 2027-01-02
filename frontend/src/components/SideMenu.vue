<template>
  <a-menu :theme="ui.isDark ? 'dark' : 'light'" mode="inline" :selected-keys="selected" @click="$emit('navigate', $event)">
    <a-menu-item
      v-for="m in MAIN_MENUS" :key="m.key"
      @mouseenter="intent(m.key)" @focus="intent(m.key)" @pointerdown="intent(m.key)"
    >
      <template #icon><component :is="m.icon" /></template>{{ t(m.titleKey) }}
    </a-menu-item>
    <a-menu-divider v-if="pluginMenus.length" />
    <a-menu-item
      v-for="pm in pluginMenus" :key="pluginMenuRoute(pm)" :title="pm.title"
      @mouseenter="intent(pluginMenuRoute(pm))" @focus="intent(pluginMenuRoute(pm))" @pointerdown="intent(pluginMenuRoute(pm))"
    >
      <template #icon><component :is="pluginIcon(pm.icon)" /></template>{{ pm.title }}
      <span v-if="pm.badge" class="pm-badge">{{ pm.badge > 99 ? '99+' : pm.badge }}</span>
    </a-menu-item>
  </a-menu>
</template>

<script setup lang="ts">
import { pluginMenuRoute, type PluginMenuItem } from '../store/pluginMenu'
import { useTheme } from '../store/theme'
import { useI18n } from 'vue-i18n'
import {
  AppstoreOutlined, ClusterOutlined, CodeOutlined,
  SafetyCertificateOutlined, SafetyOutlined,
  ApiOutlined, AppstoreAddOutlined, SettingOutlined, CloudServerOutlined, BugOutlined,
} from '@ant-design/icons-vue'
import type { Component } from 'vue'
import { pluginIcon } from '../utils/pluginIcons'

defineProps<{ selected: string[]; pluginMenus: PluginMenuItem[] }>()
const emit = defineEmits<{
  (e: 'navigate', payload: { key: string }): void
  (e: 'prefetch', key: string): void
}>()
const ui = useTheme()
const { t } = useI18n()

// 主菜单数据化：模板只负责渲染，hover/键盘聚焦时发出 prefetch 意图，提前加载目标页 chunk
const MAIN_MENUS: { key: string; titleKey: string; icon: Component }[] = [
  { key: '/dashboard', titleKey: 'layout.menu.dashboard', icon: AppstoreOutlined },
  { key: '/apps', titleKey: 'layout.menu.apps', icon: ClusterOutlined },
  { key: '/nginx', titleKey: 'layout.menu.nginx', icon: CodeOutlined },
  { key: '/hosts', titleKey: 'layout.menu.hosts', icon: CloudServerOutlined },
  { key: '/honeypot', titleKey: 'layout.menu.honeypot', icon: BugOutlined },
  { key: '/certs', titleKey: 'layout.menu.certs', icon: SafetyCertificateOutlined },
  { key: '/waf', titleKey: 'layout.menu.waf', icon: SafetyOutlined },
  { key: '/mcp', titleKey: 'layout.menu.mcp', icon: ApiOutlined },
  { key: '/plugins', titleKey: 'layout.menu.plugins', icon: AppstoreAddOutlined },
  { key: '/settings', titleKey: 'layout.menu.settings', icon: SettingOutlined },
]
const intent = (key: string) => emit('prefetch', key)

</script>

<style scoped>
/* 菜单标题行铺满一行：插件菜单的角标靠右对齐，主菜单（纯文本）不受影响。 */
:deep(.ant-menu-title-content) {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
/* 插件运行时角标：红底数字圆点（>99 显示 99+），折叠侧栏时随标题一起隐藏 */
.pm-badge {
  flex: 0 0 auto;
  min-width: 18px;
  height: 18px;
  padding: 0 5px;
  border-radius: 9px;
  background: #ff4d4f;
  color: #fff;
  font-size: 11px;
  font-weight: 600;
  line-height: 18px;
  text-align: center;
}
</style>
