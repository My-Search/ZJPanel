import { defineConfig } from '@playwright/test'

// 只测生产产物；不复用正在运行的面板，不依赖真实登录、Docker 或主机。
const baseURL = 'http://127.0.0.1:4179'
export default defineConfig({
  testDir: './tests/ui',
  outputDir: './node_modules/.tmp/playwright',
  use: { baseURL, locale: 'zh-CN', viewport: { width: 1366, height: 768 }, reducedMotion: 'reduce', screenshot: 'only-on-failure' },
  webServer: {
    command: 'npm run preview -- --outDir dist --host 127.0.0.1 --port 4179 --strictPort',
    url: baseURL,
    reuseExistingServer: false,
  },
})
