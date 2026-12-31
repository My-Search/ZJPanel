import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { join } from 'node:path'
import test from 'node:test'
import { createApp } from 'vue'
import installLoginComponents from '../../src/loginComponents.ts'
import installPanelComponents from '../../src/panelComponents.ts'

test('按需注册覆盖所有面板模板，公开页不依赖登录后的组件包', () => {
  const root = fileURLToPath(new URL('../../src/', import.meta.url))
  const login = createApp({}).use(installLoginComponents)
  const panel = createApp({}).use(installLoginComponents).use(installPanelComponents)
  assert.equal(login.component('ATable'), undefined)
  const missing = new Set<string>()
  for (const file of readdirSync(root, { recursive: true, encoding: 'utf8' })) {
    if (!file.endsWith('.vue')) continue
    const app = file === 'App.vue' || file === join('views', 'Login.vue') ? login : panel
    const template = readFileSync(join(root, file), 'utf8').replace(/<!--[\s\S]*?-->/g, '')
    for (const [tag] of template.matchAll(/<a-[\w-]+/g)) {
      const name = tag.slice(1).replace(/(?:^|-)(\w)/g, (_, c) => c.toUpperCase())
      if (!app.component(name)) missing.add(`${file}: ${name}`)
    }
  }
  assert.deepEqual([...missing], [])
})
