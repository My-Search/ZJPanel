<template>
<!-- 卡片高度不再用 calc(100vh - 130px) 魔法数字：布局层已让页面根撑满剩余视口
     （MainLayout .content），这里整条链用 flex 填满即可，顶栏/边距怎么改都不会再留空档。 -->
  <a-card class="plugin-frame-card" :body-style="{ padding: 0 }">
    <iframe v-if="ready" :src="frameSrc" :key="frameSrc" />
  </a-card>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import { getQuiet } from '../api'
import { currentLocale } from '../i18n'

const route = useRoute()
// 面板版本号做 iframe 缓存戳：升级后 URL 变化，绕过浏览器/中间层对旧 HTML 的缓存。
// 先取版本再挂 iframe，避免同一页面加载两次。
const ver = ref('')
const ready = ref(false)
onMounted(async () => {
  try { ver.value = (await getQuiet<any>('/api/update/current')).version || '' } catch { /* 取不到则不加戳 */ }
  ready.value = true
})
const frameSrc = computed(() => {
  const id = route.params.id as string
  const sub = (route.query.path as string) || '/'
  // v 为缓存戳；lang 让插件页 zjp-i18n.js 跟随面板手动语言（否则它会自己按浏览器协商）。
  const params: string[] = []
  if (ver.value) params.push('v=' + encodeURIComponent(ver.value))
  params.push('lang=' + encodeURIComponent(currentLocale()))
  const bust = params.length ? (sub.includes('?') ? '&' : '?') + params.join('&') : ''
  return `/plugin-assets/${id}${sub}${bust}`
})
</script>

<style scoped>
/* 卡片纵向 flex，body 与 iframe 逐级撑满（全 flex 无百分比链，随主题底色） */
.plugin-frame-card { display: flex; flex-direction: column; }
.plugin-frame-card :deep(.ant-card-body) {
  flex: 1 0 auto;
  display: flex;
  flex-direction: column;
  background: transparent;
}
.plugin-frame-card :deep(iframe) { flex: 1 0 auto; width: 100%; border: 0; }
/* 插件 iframe 加载期间容器跟随主题底色：深色主题下不再白底闪眼 */
html[data-theme='dark'] .plugin-frame-card { background: #141414; }
html[data-theme='dark'] .plugin-frame-card :deep(.ant-card-head) { background: #141414; }
</style>
