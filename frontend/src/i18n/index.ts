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

type Catalog = Record<string, any>

// 按文件自动合并：新增领域目录不需要改这里，避免多人改同一个 import 列表冲突。
const zhModules = import.meta.glob<Catalog>('./locales/zh-CN/*.json', { eager: true, import: 'default' })
const enModules = import.meta.glob<Catalog>('./locales/en-US/*.json', { eager: true, import: 'default' })

function mergeCatalogs(modules: Record<string, Catalog>): Catalog {
  return Object.assign({}, ...Object.values(modules))
}

/** 按浏览器语言偏好顺序协商；首个命中的受支持语言即结果，未命中回落英文。 */
export function negotiateLocale(tags: readonly string[]): LocaleCode {
  for (const tag of tags) {
    const hit = SUPPORTED_LOCALES.find(l => l.match.test(tag))
    if (hit) return hit.code
  }
  return FALLBACK_LOCALE
}

function initialLocale(): LocaleCode {
  // ?lang= 仅用于调试/截图，不是产品语言入口；生产仍以浏览器语言为准。
  const override = new URLSearchParams(location.search).get('lang')
  if (override) return negotiateLocale([override])
  const tags = navigator.languages?.length ? navigator.languages : [navigator.language]
  return negotiateLocale(tags)
}

export const LOCALE: LocaleCode = initialLocale()

export const i18n = createI18n({
  legacy: false,
  locale: LOCALE,
  fallbackLocale: FALLBACK_LOCALE,
  messages: {
    'zh-CN': mergeCatalogs(zhModules),
    'en-US': mergeCatalogs(enModules),
  },
  // 字段缺失由 i18n:check 兜住，运行时不再刷警告
  missingWarn: false,
  fallbackWarn: false,
} as any)

/** 全局翻译入口（locale 固定，非组件上下文与路由/请求层共用）。 */
export function t(key: string, ...args: any[]): string {
  return (i18n.global as any).t(key, ...args)
}

/** 当前语言（当前是一次性协商，保留函数是为了将来切换语言时调用点无需改）。 */
export function currentLocale(): LocaleCode {
  return (i18n.global.locale as any).value as LocaleCode
}

/** Ant Design Vue 组件语言包（表格排序、弹窗按钮、空数据等）。 */
export function antdLocale(): (typeof SUPPORTED_LOCALES)[number]['antd'] {
  return SUPPORTED_LOCALES.find(l => l.code === currentLocale())?.antd ?? enUS
}

/** 日期/数字格式统一取当前语言；页面里不要再写死 zh-CN。 */
export function intlLocale(): string {
  return currentLocale()
}