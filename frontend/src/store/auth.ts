import { defineStore } from 'pinia'
import { get, getQuiet, post } from '../api'

type AuthStatus = { initialized: boolean; loggedIn: boolean; username?: string | null }

export const useAuth = defineStore('auth', {
  state: () => ({ initialized: false, loggedIn: false, username: '' as string, checked: false }),
  actions: {
    // quiet=true 时不弹错误提示：登录页做「是否已登录」探测，后端短暂不可用不应打断用户
    async refresh(quiet = false) {
      const r = await (quiet ? getQuiet : get)<AuthStatus>('/api/auth/status')
      // 反代错误页也可能以 200 返回；只有明确的布尔值才能决定是否进入初始化。
      if (typeof r?.initialized !== 'boolean' || typeof r.loggedIn !== 'boolean' || (r.loggedIn && !r.initialized)) {
        throw new Error('auth.invalid_status')
      }
      this.initialized = r.initialized
      this.loggedIn = r.loggedIn
      this.username = r.username || ''
      this.checked = true
      return r
    },
    async login(username: string, password: string) {
      await post('/api/auth/login', { username, password })
      await this.refresh()
    },
    async init(username: string, password: string) {
      await post('/api/auth/init', { username, password })
      await this.refresh()
    },
    async logout() {
      await post('/api/auth/logout')
      this.loggedIn = false
      this.checked = false
    },
    async changePassword(oldP: string, newP: string) {
      await post('/api/auth/change-password', { old: oldP, new: newP })
    },
  },
})
