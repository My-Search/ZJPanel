#!/usr/bin/env node
// 地图数据真实性门禁：world.json 必须是真 GeoJSON，而不是空壳 {"features":[]}。
//
// 单一判据实现：Dockerfile（镜像构建）、verify.yml、release.yml 的 docker 与
// binaries job 全部调用本脚本。四处各抄一段 node -e 会悄悄漂移（阈值、判据、
// 路径各改各的），所以收敛到这一个文件。
//
// 判据用 features 数而不是字节数：空壳也能过大小检查。
// 路径锚定到本文件（而不是 cwd）：Dockerfile 的 fe 阶段 cwd 是 /fe，
// CI 里则可能是仓库根或 frontend/。
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const MIN_FEATURES = 200

const url = new URL('../public/map/world.json', import.meta.url)
const path = fileURLToPath(url)

let data
try {
  data = JSON.parse(readFileSync(url, 'utf8'))
} catch (err) {
  console.error(`::error::map check failed: cannot read/parse ${path}: ${err.message}`)
  process.exit(1)
}

const features = Array.isArray(data.features) ? data.features.length : -1
if (features < MIN_FEATURES) {
  console.error(
    `::error::map check failed: ${path} features=${features} (<${MIN_FEATURES}) —— ` +
      '地图数据缺失/不完整，构建与发布必须中止（不接受空壳兜底）',
  )
  process.exit(1)
}

console.log(`OK map data: features=${features}`)