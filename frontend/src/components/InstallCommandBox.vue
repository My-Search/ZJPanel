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
        <a-alert type="warning" show-icon :message="hint" style="margin-bottom: 8px" />
        <div class="cmd-box mono">{{ commands.windows || '' }}</div>
      </a-tab-pane>
    </a-tabs>
    <a-space style="margin-top: 8px" wrap>
      <a-button size="small" @click="copy">{{ t('components.install.copyCurrent') }}</a-button>
      <a-button size="small" type="link" :href="activeScriptUrl" target="_blank">{{ t('components.install.viewScript') }}</a-button>
      <slot />
    </a-space>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { message } from 'ant-design-vue'
import { copyText } from '../utils/clipboard'

const { t } = useI18n()

const props = defineProps<{
  commands: Record<string, string>
  scriptUrl?: string
  psScriptUrl?: string
  windowsHint?: string
}>()

// 调用方未给提示时回落到内置文案（默认值不能写在 withDefaults 里：那会在 setup 之外求值）
const hint = computed(() => props.windowsHint || t('components.install.windowsHint'))

// 当前 Tab 由调用方持有（和服务端返回的 defaultOS 对齐），这里只做双向绑定。
const active = defineModel<string>('activeKey', { default: 'linux' })

const activeScriptUrl = computed(() => (active.value === 'windows' ? props.psScriptUrl : props.scriptUrl) || '')

const copy = async () => {
  const cmd = props.commands[active.value] || ''
  if (!cmd) return message.warning(t('components.install.noCommand'))
  // 非 HTTPS（http://内网IP:9000）下 navigator.clipboard 不可用，由上具自动回退
  if (await copyText(cmd)) message.success(t('common.copied'))
  else message.warning(t('components.copyFailed'))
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