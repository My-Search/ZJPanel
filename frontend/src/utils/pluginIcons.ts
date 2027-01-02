import type { Component } from 'vue'
import {
  ThunderboltOutlined, DatabaseOutlined, ClockCircleOutlined,
  CloudOutlined, FileTextOutlined, FolderOutlined, KeyOutlined,
  LinkOutlined, MailOutlined, BellOutlined, ToolOutlined,
  GlobalOutlined, HddOutlined, RocketOutlined, SearchOutlined,
  BugOutlined, BookOutlined, TableOutlined, UserOutlined,
  TeamOutlined, PushpinOutlined, AlertOutlined, ClearOutlined,
} from '@ant-design/icons-vue'

const PLUGIN_ICONS: Record<string, Component> = {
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

export const pluginIcon = (name?: string): Component =>
  PLUGIN_ICONS[(name || '').trim().toLowerCase()] || ThunderboltOutlined
