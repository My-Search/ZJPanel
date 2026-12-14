// 路径识别/规范化单测（不依赖测试框架，Node 直接跑 TS）：
//   node scripts/check-paths.ts
// 覆盖两条最容易出错的链路：Agent 回复里的路径抽取、文件面板的路径规范化。
import assert from 'node:assert/strict'
import { baseName, cleanPath, collapsePath, joinPath, parentPath } from '../src/utils/posixPath.ts'
import { scanFileRefs } from '../src/utils/fileRef.ts'

const cases: [string, () => void][] = [
  ['规范化：去掉夹在斜杠之间的零宽字符', () => {
    assert.equal(cleanPath('/\u200b/opt/landlord/opt/opt'), '/opt/landlord/opt/opt')
    assert.equal(cleanPath('\ufeff/opt/\u200bapp'), '/opt/app')
    assert.equal(cleanPath('/ /opt/landlord'), '/opt/landlord')
    assert.equal(cleanPath('/\u3000/opt'), '/opt')
  }],
  ['规范化：折叠重复斜杠与空白段', () => {
    assert.equal(cleanPath('  //opt//app/  '), '/opt/app')
    assert.equal(cleanPath(''), '/')
    assert.equal(collapsePath('//opt//a/'), '/opt/a')
  }],
  ['父目录/拼接/末段', () => {
    assert.equal(parentPath('/opt/a'), '/opt')
    assert.equal(parentPath('/opt'), '/')
    assert.equal(parentPath('/'), '/')
    assert.equal(joinPath('/', 'a b'), '/a b')
    assert.equal(joinPath('/opt/', 'x'), '/opt/x')
    assert.equal(baseName('/opt/a/'), 'a')
  }],
  ['抽取：中文标点后的说明文字不能被吞进路径', () => {
    const refs = scanFileRefs('配置在 /opt/app/nginx.conf，后端监听 8080')
    assert.equal(refs.length, 1)
    assert.equal(refs[0].path, '/opt/app/nginx.conf')
  }],
  ['抽取：主机声明 + 全角括号', () => {
    const refs = scanFileRefs('landlord:/opt/app/nginx.conf（已确认）')
    assert.equal(refs.length, 1)
    assert.equal(refs[0].host, 'landlord')
    assert.equal(refs[0].path, '/opt/app/nginx.conf')
  }],
  ['抽取：URL 不能被当成主机或路径', () => {
    assert.equal(scanFileRefs('https://example.com/a/b').length, 0)
    assert.equal(scanFileRefs('ftp://host/opt/a').length, 0)
  }],
  ['抽取：Windows 盘符路径', () => {
    const refs = scanFileRefs('日志在 C:\\logs\\app.log 里')
    assert.equal(refs.length, 1)
    assert.equal(refs[0].path, 'C:\\logs\\app.log')
  }],
]

let failed = 0
for (const [name, run] of cases) {
  try {
    run()
    console.log(`ok   ${name}`)
  } catch (e) {
    failed++
    console.error(`FAIL ${name}`)
    console.error(e)
  }
}
if (failed) {
  console.error(`\n${failed} case(s) failed`)
  process.exit(1)
}
console.log(`\nall ${cases.length} cases passed`)