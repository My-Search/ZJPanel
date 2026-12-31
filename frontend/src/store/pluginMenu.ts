import { defineStore } from 'pinia'
import { getQuiet } from '../api'

/** 侧栏插件菜单项：badge 为后端下发的数字角标（0 表示无角标）。 */
export type PluginMenuItem = { pluginId: string; title: string; icon: string; path: string; badge?: number; external?: boolean; permissions?: string[]; instance?: string; hostIds?: number[] | null }

export function pluginMenuRoute({ pluginId, path }: Pick<PluginMenuItem, 'pluginId' | 'path'>) {
  const base = `/plugin/${pluginId}`
  return path && path !== '/' ? `${base}?path=${encodeURIComponent(path)}` : base
}

export function pluginMenuAt(items: PluginMenuItem[], id: string, path: unknown) {
  return items.find(item => item.pluginId === id && item.path === (path || '/'))
    ?? items.find(item => item.pluginId === id)
}

/** 侧栏插件菜单：数据独立于路由，登录后拉取一次并缓存（安装/卸载/启停插件时手动刷新）；
 *  运行时角标走 plugin-menu WS 增量更新，先到的事件也会在下次 load 时补上。 */
export const usePluginMenu = defineStore('pluginMenu', {
  state: () => ({
    items: [] as PluginMenuItem[],
    badges: {} as Record<string, number>,
    request: 0,
  }),
  actions: {
    async load(force = false) {
      if (!force && this.items.length) return
      const request = ++this.request
      // 强制刷新（重连/插件变更）：以服务端快照为准，先丢掉可能已过期的本地角标镜像；
      // 请求期间到达的 WS 事件仍会写回镜像并在下面覆盖，不会丢。
      if (force) this.badges = {}
      // 菜单只是侧栏导航数据：首屏/重连回补/插件变更后自动补拉，失败不弹全局 toast，
      // 由下次重连或插件变更再次触发。
      try {
        const items = await getQuiet<PluginMenuItem[]>('/api/plugins/menu')
        if (request !== this.request) return // 旧进程退出时发起的请求可能晚于恢复后的菜单到达
        // 角标可能先于菜单到达（WS 早于首屏请求），这里用本地镜像补齐。
        for (const it of items) {
          const b = this.badges[it.pluginId]
          if (b) it.badge = b
        }
        this.items = items
      } catch { /* ignore */ }
    },
    /** 应用一条角标更新（WS topic=plugin-menu） */
    applyBadge(pluginId: string, badge: number) {
      const n = badge > 0 ? badge : 0
      if (n) this.badges[pluginId] = n
      else delete this.badges[pluginId]
      for (const it of this.items) if (it.pluginId === pluginId) it.badge = n
    },
    clear() { this.request++; this.items = []; this.badges = {} },
  },
})