<template>
  <!-- 安装/换绑共用：三平台一行命令 + 复制 + 脚本全文审阅入口 -->
  <div class="install-box">
    <a-tabs v-model:activeKey="active" size="small" class="reg-tabs">
      <a-tab-pane key="linux" tab="Linux">
        <div class="cmd-box mono">{{ commands.linux || '' }}</div>
      </a-tab-pane>
      <a-tab-pane key="darwin" tab="macOS">
        <div class="cmd-box mono">{{ commands.darwin || '' }}</div>
      </a-tab-pane>
      <a-tab-pane key="windows" tab="Windows">
        <a-alert type="warning" show-icon :message="windowsHint" style="margin-bottom: 8px" />
        <div class="cmd-box mono">{{ commands.windows || '' }}</div>
      </a-tab-pane>
    </a-tabs>
    <a-space style="margin-top: 8px" wrap>
      <a-button size="small" @click="copy">复制当前命令</a-button>
      <a-button size="small" type="link" :href="activeScriptUrl" target="_blank">查看脚本全文（可审阅）</a-button>
      <slot />
    </a-space>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { message } from 'ant-design-vue'

const props = withDefaults(defineProps<{
  commands: Record<string, string>
  scriptUrl?: string
  psScriptUrl?: string
  windowsHint?: string
}>(), {
  windowsHint: '请以管理员身份打开 PowerShell 后执行；脚本会安装为 Windows 服务。',
})

// 当前 Tab 由调用方持有（和服务端返回的 defaultOS 对齐），这里只做双向绑定。
const active = defineModel<string>('activeKey', { default: 'linux' })

const activeScriptUrl = computed(() => (active.value === 'windows' ? props.psScriptUrl : props.scriptUrl) || '')

const copy = async () => {
  const cmd = props.commands[active.value] || ''
  if (!cmd) return message.warning('当前平台没有命令')
  try {
    await navigator.clipboard.writeText(cmd)
    message.success('已复制')
  } catch {
    message.warning('复制失败，请手动选择')
  }
}
</script>

<style scoped>
.reg-tabs { margin-top: 12px; }
.cmd-box {
  margin-top: 4px; padding: 10px; border-radius: 8px;
  background: rgba(15, 23, 42, .06);
  font-size: 12px; word-break: break-all;
}
@media (max-width: 767px) {
  .cmd-box { font-size: 11px; }
}
</style>