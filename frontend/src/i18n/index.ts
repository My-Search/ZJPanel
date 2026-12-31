import { createI18n } from 'vue-i18n'
import zhCN from 'ant-design-vue/es/locale/zh_CN'
import enUS from 'ant-design-vue/es/locale/en_US'

/**
 * 支持的语言注册表：新增语言只在这里加一项，并补 locales/<code>/ 目录。
 * match 只做前缀匹配（zh-TW / en-GB 归入现有目录），后续要精确区分时再拆。
 */
export const SUPPORTED_LOCALES = [
  { code: 'zh-CN', match: /^zh($|-)/i, antd: zhCN },
  { code: 'en-US', match: /^en($|-)/i, antd: enUS },
] as const

export type LocaleCode = (typeof SUPPORTED_LOCALES)[number]['code']
export const FALLBACK_LOCALE: LocaleCode = 'en-US'

// 语言偏好镜像：生产环境首屏以 index.html 注入的服务端偏好为准；这个键只为
// Vite 开发服务器（无后端注入）兜底，并在设置变更后立即写回。
export const LOCALE_MIRROR_KEY = 'zjpanel-locale'
export type LocaleMode = 'manual' | 'auto'
type LocaleMirror = { mode: LocaleMode; locale: LocaleCode }

type InjectedLocale = { mode?: string; locale?: string; initialized?: boolean }

type Catalog = Record<string, any>

// 每种语言只产生一个异步包，包内按领域自动合并。切换前先等完整目录就绪。
const catalogs: Record<LocaleCode, () => Promise<{ default: Catalog }>> = {
  'zh-CN': () => import('./zh-CN'),
  'en-US': () => import('./en-US'),
}

/** 按浏览器语言偏好顺序协商；首个命中的受支持语言即结果，未命中回落英文。 */
export function negotiateLocale(tags: readonly string[]): LocaleCode {
  for (const tag of tags) {
    const hit = SUPPORTED_LOCALES.find(l => l.match.test(tag))
    if (hit) return hit.code
  }
  return FALLBACK_LOCALE
}

/** 当前浏览器协商语言（自动模式的展示语言）。 */
export function browserLocale(): LocaleCode {
  const tags = navigator.languages?.length ? navigator.languages : [navigator.language]
  return negotiateLocale(tags)
}

function supportedLocale(code: unknown): LocaleCode | null {
  return SUPPORTED_LOCALES.find(l => l.code === code)?.code ?? null
}

function readLocaleMirror(): LocaleMirror | null {
  try {
    const raw = localStorage.getItem(LOCALE_MIRROR_KEY)
    if (!raw) return null
    const v = JSON.parse(raw) as LocaleMirror
    if (!v || (v.mode !== 'manual' && v.mode !== 'auto')) return null
    return v
  } catch {
    return null
  }
}

function initialLocale(): LocaleCode {
  // ?lang= 仅用于调试/截图，不是产品语言入口。
  const override = new URLSearchParams(location.search).get('lang')
  if (override) return negotiateLocale([override])

  const injected = (window as any).__ZJPANEL_LOCALE__ as InjectedLocale | undefined
  if (injected) {
    // 后端注入存在时以服务端为准：手动模式用固定语言；自动/未初始化走浏览器。
    // 此时忽略 localStorage，避免旧安装的镜像盖过服务端决策。
    if (injected.initialized && injected.mode === 'manual') {
      const loc = supportedLocale(injected.locale)
      if (loc) return loc
    }
    return browserLocale()
  }

  // Vite 开发服务器没有后端注入：用设置页写入的镜像兜底。
  const mirror = readLocaleMirror()
  if (mirror?.mode === 'manual') {
    const loc = supportedLocale(mirror.locale)
    if (loc) return loc
  }
  return browserLocale()
}

export const LOCALE: LocaleCode = initialLocale()

export const i18n = createI18n({
  legacy: false,
  locale: LOCALE,
  fallbackLocale: FALLBACK_LOCALE,
  messages: { [LOCALE]: (await catalogs[LOCALE]()).default },
  // 字段缺失由 i18n:check 兜住，运行时不再刷警告
  missingWarn: false,
  fallbackWarn: false,
} as any)

/** 全局翻译入口（locale 固定，非组件上下文与路由/请求层共用）。 */
export function t(key: string, ...args: any[]): string {
  return (i18n.global as any).t(key, ...args)
}

/** 当前语言（运行期切换后立即返回新值）。 */
export function currentLocale(): LocaleCode {
  return (i18n.global.locale as any).value as LocaleCode
}

/** 运行期切换语言：vue-i18n、AntD 语言包（调用方需用 computed）与 html lang 一起更新。 */
let localeRequest = 0
export async function setLocale(loc: LocaleCode): Promise<void> {
  const request = ++localeRequest
  if (!i18n.global.availableLocales.includes(loc)) {
    const { default: messages } = await catalogs[loc]()
    if (request !== localeRequest) return
    i18n.global.setLocaleMessage(loc, messages)
  }
  ;(i18n.global.locale as any).value = loc
  document.documentElement.lang = loc
}

/** 写入开发模式镜像；生产首屏仍以服务端注入为准。 */
export function storeLocaleMirror(mode: LocaleMode, locale: LocaleCode): void {
  try {
    localStorage.setItem(LOCALE_MIRROR_KEY, JSON.stringify({ mode, locale }))
  } catch {
    /* 隐私模式下 localStorage 不可用：忽略，不影响服务端偏好 */
  }
}

/** 是否用 ?lang= 调试覆盖（此场景不读写偏好，避免调试污染生产设置）。 */
export function hasLocaleOverride(): boolean {
  return !!new URLSearchParams(location.search).get('lang')
}

/** Ant Design Vue 组件语言包（表格排序、弹窗按钮、空数据等）。 */
export function antdLocale(): (typeof SUPPORTED_LOCALES)[number]['antd'] {
  return SUPPORTED_LOCALES.find(l => l.code === currentLocale())?.antd ?? enUS
}

/** 日期/数字格式统一取当前语言；页面里不要再写死 zh-CN。 */
export function intlLocale(): string {
  return currentLocale()
}