/**
 * 面板时区：与时区偏好（后端 Setting ui.timezone）保持一致。
 *
 * - 生产环境首屏以 index.html 注入的 __ZJPANEL_TIMEZONE__ 为准（服务端已保存的时区）；
 * - 未设置时按浏览器时区展示，首次登录后由 MainLayout 落种子（之后不再自动覆盖）；
 * - Vite 开发服务器没有后端注入，用 localStorage 镜像兜底。
 *
 * 当前值用 ref 保存：页面文案/表格里调用 fmtDateTime 等会自然建立依赖，
 * 设置页切换时区后旧时间立即按新时区重渲染，无需刷新页面。
 */
import { ref } from 'vue'
export const TIMEZONE_MIRROR_KEY = 'zjpanel-timezone'

/** 浏览器当前时区（首次访问落种子的来源）。 */
export function browserTimezone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'
  } catch {
    return 'UTC'
  }
}

function initialTimezone(): string {
  const injected = (window as any).__ZJPANEL_TIMEZONE__ as string | undefined
  if (injected) return injected
  try {
    return localStorage.getItem(TIMEZONE_MIRROR_KEY) || browserTimezone()
  } catch {
    return browserTimezone()
  }
}

const activeTimezone = ref(initialTimezone())

/** 当前面板时区（IANA 名称）。 */
export function currentTimezone(): string {
  return activeTimezone.value
}

/** 应用新时区（设置页保存成功后/首次落种子后调用），触发时间展示重渲染。 */
export function setPanelTimezone(tz: string): void {
  if (!tz) return
  activeTimezone.value = tz
}

/** 写入开发模式镜像；生产首屏仍以服务端注入为准。 */
export function storeTimezoneMirror(tz: string): void {
  try {
    localStorage.setItem(TIMEZONE_MIRROR_KEY, tz)
  } catch {
    /* 隐私模式下 localStorage 不可用：忽略，不影响服务端偏好 */
  }
}

let validatedZone = ''

/** Intl 可用的 timeZone 参数；当前值非法（例如旧版本残留）时省略，回退浏览器时区不崩页面。 */
export function timezoneOption(): { timeZone?: string } {
  const tz = activeTimezone.value
  if (!tz) return {}
  if (tz !== validatedZone) {
    try {
      new Intl.DateTimeFormat('en-US', { timeZone: tz })
      validatedZone = tz
    } catch {
      return {}
    }
  }
  return { timeZone: tz }
}

/** 「IANA 名称 (UTC+08:00)」形式的展示文案；无法取偏移时只显示名称。 */
function offsetLabel(tz: string): string {
  try {
    const name = new Intl.DateTimeFormat('en-US', { timeZone: tz, timeZoneName: 'longOffset' })
      .formatToParts(new Date())
      .find(p => p.type === 'timeZoneName')?.value
    return name ? name.replace('GMT', 'UTC') : ''
  } catch {
    return ''
  }
}

// Intl.supportedValuesOf 只有较新浏览器才有；不支持时退回常用时区列表。
const FALLBACK_ZONES = [
  'UTC',
  'Asia/Shanghai', 'Asia/Hong_Kong', 'Asia/Taipei', 'Asia/Tokyo', 'Asia/Seoul',
  'Asia/Singapore', 'Asia/Bangkok', 'Asia/Kolkata', 'Asia/Dubai',
  'Europe/London', 'Europe/Paris', 'Europe/Berlin', 'Europe/Moscow',
  'America/New_York', 'America/Chicago', 'America/Denver', 'America/Los_Angeles',
  'America/Sao_Paulo', 'Australia/Sydney', 'Pacific/Auckland',
]

/** 时区下拉选项：浏览器支持的 IANA 时区（含当前值），按名称排序。
 * 不做模块级缓存：当前值变化时选项要跟着包含它（设置页 computed 会自然缓存）。 */
export function timezoneOptions(): { value: string; label: string }[] {
  const supported = (Intl as any).supportedValuesOf?.('timeZone') as string[] | undefined
  const zones = new Set<string>(supported?.length ? supported : FALLBACK_ZONES)
  zones.add(currentTimezone())
  return [...zones].sort().map(tz => {
    const offset = offsetLabel(tz)
    return { value: tz, label: offset ? `${tz} (${offset})` : tz }
  })
}