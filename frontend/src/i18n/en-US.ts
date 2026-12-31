const files = import.meta.glob('./locales/en-US/*.json', { eager: true, import: 'default' })
export default Object.assign({}, ...Object.values(files))
