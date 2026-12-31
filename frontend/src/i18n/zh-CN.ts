const files = import.meta.glob('./locales/zh-CN/*.json', { eager: true, import: 'default' })
export default Object.assign({}, ...Object.values(files))
