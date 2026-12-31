<script setup lang="ts">
defineProps<{ title: string }>()
</script>

<template>
  <section class="panel-section">
    <header><h2>{{ title }}</h2><slot name="extra" /></header>
    <slot />
  </section>
</template>

<style scoped>
.panel-section { min-width: 0; padding: var(--section-padding); background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
header { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: var(--row-gap); margin-bottom: 12px; font-size: 13px; }
h2 { margin: 0; font-size: 15px; line-height: 24px; font-weight: 600; color: var(--color-ink); }
</style>
