<template>
  <!--
    回退清单卡片：回退到某条消息后，该点之后的 write_file / edit_file 调用参数被整理成 md 贴在这里。
    不自动还原文件——用户复制这段内容发给模型，由模型按参数自行还原（参数里的 old_string/new_string、
    content 就是完整的还原载荷）。清单只保留最新一份，旧的会在下次回退时清掉。
  -->
  <div class="om-rewind">
    <div class="om-rewind-head">
      <RollbackOutlined class="om-rewind-icon" />
      <span class="om-rewind-title">{{ t('opsagentui.rewind.title') }}</span>
      <span class="om-rewind-meta">{{ filesCount ? t('opsagentui.rewind.filesChanged', { count: filesCount }) : t('opsagentui.rewind.noChanges') }}</span>
      <button type="button" class="om-rewind-copy" @click="copyDoc">
        <CopyOutlined /> {{ copied ? t('common.copied') : t('opsagentui.rewind.copyForRestore') }}
      </button>
      <button type="button" class="om-rewind-toggle" @click="toggle">
        <CaretRightFilled class="om-rewind-caret" :class="{ open }" />
        {{ open ? t('opsagentui.rewind.collapseList') : t('opsagentui.rewind.expandList') }}
      </button>
    </div>
    <div v-if="open" class="om-rewind-body">
      <pre class="om-rewind-doc">{{ msg.content }}</pre>
    </div>
  </div>
</template>

<script lang="ts">
// 模块级展开状态（按消息 id 记忆）：滚动/重渲染后不丢失
const noteOpenMap = new Map<number, boolean>()
export default { name: 'OpsRewindNote' }
</script>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { CaretRightFilled, CopyOutlined, RollbackOutlined } from '@ant-design/icons-vue'
import { message } from 'ant-design-vue'
import type { OpsMessage } from '../../store/opsagent'
import { metaObj } from './meta'

const { t } = useI18n()
const props = defineProps<{ msg: OpsMessage }>()

// 清单默认收起：内容可能有几十 KB，展开会打乱时间线阅读节奏
const open = ref(noteOpenMap.get(props.msg.id) ?? false)
function toggle() { open.value = !open.value; noteOpenMap.set(props.msg.id, open.value) }

const filesCount = computed(() => Number(metaObj(props.msg).files) || 0)
const copied = ref(false)

async function copyDoc() {
  const text = props.msg.content || ''
  try {
    await navigator.clipboard.writeText(text)
    copied.value = true
    message.success(t('opsagentui.rewind.copiedToast'))
    setTimeout(() => { copied.value = false }, 2000)
  } catch {
    // 非 HTTPS / 无剪贴板权限时降级为手动选择：直接展开并提示
    open.value = true
    noteOpenMap.set(props.msg.id, true)
    message.warning(t('opsagentui.rewind.copyDeniedToast'))
  }
}
</script>

<style scoped>
.om-rewind {
  margin: 4px 0 8px;
  border: 1px solid rgba(245, 158, 11, 0.42);
  border-left-width: 3px;
  border-radius: 10px;
  background: rgba(245, 158, 11, 0.07);
  padding: 9px 12px;
}
.om-rewind-head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.om-rewind-icon { color: #f59e0b; font-size: 14px; flex-shrink: 0; }
.om-rewind-title { font-size: 12.5px; font-weight: 600; color: #b45309; }
html[data-theme='dark'] .om-rewind-title { color: #fbbf24; }
.om-rewind-meta { font-size: 11.5px; color: var(--color-slate, #909399); }
.om-rewind-copy,
.om-rewind-toggle {
  display: inline-flex; align-items: center; gap: 4px;
  border: 1px solid rgba(245, 158, 11, 0.45); background: transparent;
  color: #b45309; font-size: 11.5px; padding: 2px 8px; border-radius: 6px; cursor: pointer;
}
html[data-theme='dark'] .om-rewind-copy,
html[data-theme='dark'] .om-rewind-toggle { color: #fbbf24; }
.om-rewind-copy { margin-left: auto; }
.om-rewind-copy:hover,
.om-rewind-toggle:hover { background: rgba(245, 158, 11, 0.14); }
.om-rewind-caret { font-size: 10px; transition: transform 0.15s; }
.om-rewind-caret.open { transform: rotate(90deg); }
.om-rewind-body { margin-top: 8px; }
.om-rewind-doc {
  margin: 0; padding: 9px 11px; border-radius: 7px;
  background: var(--surface-card, rgba(128, 128, 128, 0.07));
  font-family: ui-monospace, Consolas, monospace; font-size: 11.5px; line-height: 1.55;
  white-space: pre-wrap; word-break: break-word; color: var(--color-slate, #595959);
  max-height: 340px; overflow: auto;
}
html[data-theme='dark'] .om-rewind-doc { color: #b8bcc4; }
</style>
