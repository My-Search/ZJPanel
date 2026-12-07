<template>
  <svg
    class="osg" :class="{ 'is-running': running }" :width="size" :height="size"
    viewBox="0 0 100 100" aria-hidden="true"
  >
    <!-- 运行中才出现的缺口光环（沿圆心旋转，表示仍在工作） -->
    <circle
      class="osg-halo" cx="50" cy="52" r="45" fill="none" stroke="#3D7BFF"
      stroke-width="4" stroke-linecap="round" stroke-dasharray="200 83"
    />
    <circle class="osg-disc" cx="50" cy="52" r="42" fill="#3D7BFF" />
    <g class="osg-claw" fill="#fff">
      <rect x="55" y="27" width="10" height="22" rx="5" transform="rotate(-26 60 38)" />
      <rect x="70" y="23" width="8" height="18" rx="4" transform="rotate(-26 74 32)" />
    </g>
  </svg>
</template>

<script setup lang="ts">
// 子代理统一标识：蓝圆 + 白色双爪。
// running 时叠加旋转光环并轻微摆动；完成/失败等终态固定为静图。
withDefaults(defineProps<{
  size?: number
  running?: boolean
}>(), {
  size: 30,
  running: false,
})
</script>

<style scoped>
.osg { display: block; flex-shrink: 0; overflow: visible; }
.osg-halo, .osg-claw { transform-box: view-box; transform-origin: 50px 52px; }
.osg-halo { opacity: 0; }
.osg.is-running { filter: drop-shadow(0 0 4px rgba(61, 123, 255, .4)); }
.osg.is-running .osg-halo { opacity: .9; animation: osg-halo-spin 1.5s linear infinite; }
.osg.is-running .osg-claw { animation: osg-claw-wag 1.5s ease-in-out infinite; }

@keyframes osg-halo-spin {
  to { transform: rotate(360deg); }
}
@keyframes osg-claw-wag {
  0%, 100% { transform: rotate(-6deg); }
  50% { transform: rotate(7deg); }
}

@media (prefers-reduced-motion: reduce) {
  .osg.is-running .osg-halo { animation: none; opacity: 0; }
  .osg.is-running .osg-claw { animation: none; }
}
</style>