<template>
  <!--
    回合容器（对齐 ZCode ConversationTurnGroup）：
    输入行（用户右对齐气泡 / 事件横幅）+ 可折叠工作段（「已工作 N 秒」摘要条包住
    中间助手文本/思考卡/工具卡）+ 最终回答（思考卡 + 全宽流式 markdown）。
    工作段默认：运行中/失败/无最终回答时展开，其余折叠（完成自动收起）；
    用户手动切换后按记忆状态（模块级 Map）。
  -->
  <div class="om-turn">
    <!-- 输入行：气泡在上，操作按钮在气泡下方右对齐（hover 显示；运行中禁用破坏历史一致性的动作） -->
    <div v-if="turn.input && !turn.inputIsEvent" class="om-turn-user-wrap">
      <div class="om-turn-user">
        <span v-if="turn.input.content" class="om-turn-user-text">{{ turn.input.content }}</span>
        <div v-if="turn.input.references?.length" class="om-turn-user-refs">
          <span
            v-for="r in turn.input.references" :key="refKey(r)"
            class="om-turn-user-ref" :title="refTitle(r)"
          >
            <component :is="refIcon(r.kind)" class="om-turn-user-ref-ico" />
            <span class="om-turn-user-ref-name">{{ r.label }}</span>
          </span>
        </div>
        <div v-if="turn.input.attachments?.length" class="om-turn-user-atts">
          <template v-for="a in turn.input.attachments" :key="a.id">
            <img
              v-if="isImageAttachment(a)"
              :src="attachmentUrl(a.id, true)"
              :alt="a.name"
              :title="a.name"
              @click="preview(a)"
            />
            <span v-else class="om-turn-user-file" :title="a.name" @click="preview(a)">
              <FileOutlined class="om-turn-user-file-icon" />
              <span class="om-turn-user-file-name">{{ a.name }}</span>
            </span>
          </template>
        </div>
      </div>
      <div class="om-turn-acts">
        <a-tooltip :title="t('opsagentui.turnGroup.copyMessage')">
          <button type="button" class="om-turn-act" @click="copyText(turn.input.content)">
            <CopyOutlined />
          </button>
        </a-tooltip>
        <a-tooltip :title="busy ? t('opsagentui.turnGroup.forkBusy') : t('opsagentui.turnGroup.forkHint')">
          <span class="om-turn-act-wrap">
            <button type="button" class="om-turn-act" :disabled="busy" @click="emit('fork', turn.input!)">
              <BranchesOutlined />
            </button>
          </span>
        </a-tooltip>
        <!-- 编辑：回退到这条消息之前（这条消息本身也移出会话），内容填回输入框重新编辑 -->
        <a-tooltip :title="busy ? t('opsagentui.turnGroup.editBusy') : t('opsagentui.turnGroup.editHint')">
          <span class="om-turn-act-wrap">
            <button type="button" class="om-turn-act" :disabled="busy" @click="emit('edit', turn.input!)">
              <EditOutlined />
            </button>
          </span>
        </a-tooltip>
      </div>
    </div>
    <!-- 子代理完成通知（后台子代理完成时后端写入 event 消息）：复用子代理卡，可点开详情 -->
    <OpsSubAgentCard v-else-if="turn.input && subAgentOf(turn.input)" :msg="turn.input" />
    <!-- 后台命令完成通知 / 后台任务系统提醒：紧凑系统卡片，点开看完整提示 -->
    <OpsBackgroundNotice v-else-if="turn.input && (isCommandNotice(turn.input) || isBackgroundNotice(turn.input))" :msg="turn.input" />
    <div v-else-if="turn.input" class="om-turn-event">
      <ThunderboltOutlined class="om-turn-ev-icon" />
      <pre class="om-turn-ev-text">{{ turn.input.content }}</pre>
    </div>

    <!-- 工作段（可折叠） -->
    <div v-if="turn.work.length" class="om-turn-work">
      <button type="button" class="om-turn-work-head" @click="toggleWork">
        <CaretRightFilled class="om-turn-caret" :class="{ open: workOpen }" />
        <span v-if="turn.running" class="om-shimmer">{{ processingLabel }}</span>
        <span v-else class="om-turn-work-title">
          {{ workedLabel }}<span v-if="turn.failed" class="om-turn-fail"> · {{ t('opsagentui.turnGroup.errorOccurred') }}</span>
        </span>
      </button>
      <div v-if="workOpen" class="om-turn-work-body">
        <template v-for="row in turn.work" :key="row.id">
          <div v-if="row.role === 'assistant'" class="om-turn-work-assist">
            <OpsReasoningCard
              v-if="row.reasoning"
              :id="'r' + row.id"
              :text="row.reasoning"
              :streaming="reasoningLive(row)"
              :duration-ms="rowDuration(row)"
            />
            <StreamMarkdown v-if="row.content" :text="row.content" file-links @file="emit('open-file', $event)" />
          </div>
          <template v-else-if="askOf(row)">
            <!-- 挂起中的提问由工作台底部问答卡渲染；完成后在轨迹里显示紧凑 Q&A -->
            <OpsAskSummary v-if="!isPending(row)" :msg="row" />
          </template>
          <OpsSubAgentCard v-else-if="subAgentOf(row)" :msg="row" />
          <OpsToolCallCard v-else :msg="row" />
        </template>
      </div>
    </div>

    <!-- 最终回答 -->
    <div v-if="turn.final" class="om-turn-final" :class="{ err: isErrText(turn.final) }">
      <OpsReasoningCard
        v-if="turn.final.reasoning"
        :id="'r' + turn.final.id"
        :text="turn.final.reasoning"
        :streaming="reasoningLive(turn.final)"
        :duration-ms="rowDuration(turn.final)"
      />
      <StreamMarkdown :text="turn.final.content" :streaming="isStreaming(turn.final)" file-links @file="emit('open-file', $event)" />
      <!-- 回答操作：复制 / 分叉 / 回退（流式输出中隐藏，避免对半截内容操作） -->
      <div v-if="!isStreaming(turn.final)" class="om-turn-acts final">
        <a-tooltip :title="t('opsagentui.turnGroup.copyAnswer')">
          <button type="button" class="om-turn-act" @click="copyText(turn.final.content)">
            <CopyOutlined />
          </button>
        </a-tooltip>
        <a-tooltip :title="busy ? t('opsagentui.turnGroup.forkBusy') : t('opsagentui.turnGroup.forkHint')">
          <span class="om-turn-act-wrap">
            <button type="button" class="om-turn-act" :disabled="busy" @click="emit('fork', turn.final!)">
              <BranchesOutlined />
            </button>
          </span>
        </a-tooltip>
        <a-tooltip v-if="canRewind(turn.final.id)" :title="busy ? t('opsagentui.turnGroup.rewindBusy') : t('opsagentui.turnGroup.rewindHint')">
          <span class="om-turn-act-wrap">
            <button type="button" class="om-turn-act danger" :disabled="busy" @click="emit('rewind', turn.final!)">
              <RollbackOutlined />
            </button>
          </span>
        </a-tooltip>
      </div>
    </div>
  </div>
</template>

<script lang="ts">
// 模块级工作段展开状态（按回合 key 记忆）
const workOpenMap = new Map<string, boolean>()
export default { name: 'OpsTurnGroup' }
</script>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { CaretRightFilled, ThunderboltOutlined, CopyOutlined, BranchesOutlined, RollbackOutlined, EditOutlined, FileOutlined, AppstoreOutlined, GlobalOutlined, CloudServerOutlined, FolderOpenOutlined } from '@ant-design/icons-vue'
import { message } from 'ant-design-vue'
import type { OpsMessage, OpsAttachment, OpsRef, OpsRefKind } from '../../store/opsagent'
import { attachmentUrl, isImageAttachment } from '../../store/opsagent'
import type { OpsTurn } from '../../composables/useConversationTurns'
import { turnWorkDefaultOpen } from '../../composables/useConversationTurns'
import { askOf, isBackgroundNotice, isCommandNotice, isErrText, isPending, isStreaming, subAgentOf } from './meta'
import { fmtDuration } from '../../utils/format'
import StreamMarkdown from '../StreamMarkdown.vue'
import OpsReasoningCard from './OpsReasoningCard.vue'
import OpsToolCallCard from './OpsToolCallCard.vue'
import OpsBackgroundNotice from './OpsBackgroundNotice.vue'
import OpsSubAgentCard from './OpsSubAgentCard.vue'
import OpsAskSummary from './OpsAskSummary.vue'

const { t } = useI18n()
const props = defineProps<{ turn: OpsTurn; busy?: boolean; lastId?: number; defaultOpen?: boolean }>()
// 分叉/回退由工作台统一处理（要弹确认框、切会话），回合组件只负责发出意图
const emit = defineEmits<{ fork: [msg: OpsMessage]; rewind: [msg: OpsMessage]; edit: [msg: OpsMessage]; 'open-file': [payload: { path: string; host: string; x: number; y: number; force?: boolean }] }>()
const busy = computed(() => !!props.busy)
// 最后一条消息之后没有可截断的内容，回退按钮对它没有意义，直接不显示。
const canRewind = (id: number) => !props.lastId || id < props.lastId

// 复制文本：非 HTTPS / 无剪贴板权限时降级为 textarea + execCommand
async function copyText(text: string) {
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
    message.success(t('common.copied'))
    return
  } catch { /* 走降级 */ }
  const ta = document.createElement('textarea')
  ta.value = text
  ta.style.position = 'fixed'
  ta.style.opacity = '0'
  document.body.appendChild(ta)
  ta.select()
  const ok = document.execCommand('copy')
  document.body.removeChild(ta)
  ok ? message.success(t('common.copied')) : message.warning(t('opsagentui.turnGroup.copyFailedToast'))
}

function preview(a: OpsAttachment) {
  window.open(isImageAttachment(a) ? attachmentUrl(a.id, false) : `${attachmentUrl(a.id, false)}?download=1`, '_blank', 'noopener')
}

// 资源引用 chips：应用/网站/主机/文件或目录（与 composer 展示一致）
const refKey = (r: OpsRef) =>
  r.kind === 'dir' || r.kind === 'file' ? `${r.kind}:${r.hostId}:${r.path}` : `${r.kind}:${r.id}`
function refIcon(kind: OpsRefKind) {
  if (kind === 'app') return AppstoreOutlined
  if (kind === 'site') return GlobalOutlined
  if (kind === 'dir') return FolderOpenOutlined
  if (kind === 'file') return FileOutlined
  return CloudServerOutlined
}
function refTitle(r: OpsRef) {
  if (r.kind === 'dir') return t('opsagentui.turnGroup.refTitleDir', { label: r.label })
  if (r.kind === 'file') return t('opsagentui.turnGroup.refTitleFile', { label: r.label })
  return t('opsagentui.turnGroup.refTitleRef', { label: r.label })
}

const workOpen = ref(props.defaultOpen ? true : (workOpenMap.get(props.turn.key) ?? turnWorkDefaultOpen(props.turn)))
const toggleWork = () => {
  workOpen.value = !workOpen.value
  if (!props.defaultOpen) workOpenMap.set(props.turn.key, workOpen.value)
}
// 用户未手动操作过时跟随默认值（运行中→完成 自动收起；失败→展开）
watch(() => props.turn.key, k => {
  workOpen.value = props.defaultOpen ? true : (workOpenMap.get(k) ?? turnWorkDefaultOpen(props.turn))
})
watch(() => turnWorkDefaultOpen(props.turn), d => {
  if (!props.defaultOpen && !workOpenMap.has(props.turn.key)) workOpen.value = d
})

const ts = (m: OpsMessage) => {
  const t = new Date(m.createdAt).getTime()
  return isNaN(t) ? 0 : t
}

// 运行中的实时计时（1s tick；停止即销毁）
const now = ref(Date.now())
let timer: number | undefined
watch(() => props.turn.running, r => {
  if (r && timer === undefined) {
    now.value = Date.now()
    timer = window.setInterval(() => { now.value = Date.now() }, 1000)
  } else if (!r && timer !== undefined) {
    clearInterval(timer)
    timer = undefined
  }
}, { immediate: true })
onUnmounted(() => { if (timer !== undefined) clearInterval(timer) })

const elapsedText = computed(() => {
  const start = props.turn.work.length
    ? ts(props.turn.work[0])
    : (props.turn.input ? ts(props.turn.input) : now.value)
  const s = Math.max(0, Math.round((now.value - start) / 1000))
  return s > 0 ? fmtDuration(s) : ''
})

const processingLabel = computed(() => elapsedText.value
  ? t('opsagentui.turnGroup.processingFor', { duration: elapsedText.value })
  : t('opsagentui.turnGroup.processing'))

const workedLabel = computed(() => {
  const ms = props.turn.durationMs
  if (ms <= 0) return t('opsagentui.turnGroup.worked')
  return t('opsagentui.turnGroup.workedFor', { duration: fmtDuration(Math.round(ms / 1000)) })
})

// 思考卡流式判定：行仍在流式且正文尚未开始（正文一旦出现，思考视为结束）
const reasoningLive = (m: OpsMessage) => isStreaming(m) && !m.content
// 思考时长：该行 createdAt → 下一条工作行/最终行 createdAt（无法精确时省略时长文案）
const rowDuration = (m: OpsMessage) => {
  const all = [...props.turn.work, props.turn.final].filter((x): x is OpsMessage => !!x && x.id !== m.id)
  const next = all.map(ts).filter(t => t > ts(m)).sort((a, b) => a - b)[0]
  return next ? next - ts(m) : 0
}
</script>

<style scoped>
.om-turn { display: flex; flex-direction: column; gap: 8px; }

/* 用户输入：右对齐气泡 + 气泡下方右对齐的操作条 */
.om-turn-user-wrap { display: flex; flex-direction: column; align-items: flex-end; }
.om-turn-user {
  max-width: min(620px, 88%); border-radius: 12px 12px 4px 12px; padding: 9px 13px;
  font-size: 13px; line-height: 1.6; white-space: pre-wrap; word-break: break-word;
  background: linear-gradient(135deg, #1677ff, #4c8dff); color: #fff;
  box-shadow: 0 4px 12px rgba(22, 119, 255, 0.22);
}

/* 气泡操作条：气泡下方右对齐，默认隐藏，hover 整块才出现（触屏设备用 @media hover:none 常显） */
.om-turn-acts {
  display: flex; align-items: center; justify-content: flex-end; gap: 2px;
  opacity: 0; transition: opacity 0.15s; margin-top: 3px; padding-right: 2px;
}
.om-turn-user-wrap:hover .om-turn-acts,
.om-turn-final:hover .om-turn-acts { opacity: 1; }
.om-turn-acts.final { margin-top: 6px; justify-content: flex-start; }
.om-turn-act {
  display: inline-flex; align-items: center; justify-content: center;
  width: 24px; height: 24px; border: none; border-radius: 6px; background: transparent;
  color: var(--color-slate, #909399); cursor: pointer; font-size: 12.5px;
}
/* 禁用按钮自身不派发 hover 事件，包一层 span 才能让 tooltip 说明「为什么不能点」 */
.om-turn-act-wrap { display: inline-flex; }
.om-turn-act:hover:not(:disabled) { background: rgba(128, 128, 128, 0.14); color: #1677ff; }
.om-turn-act.danger:hover:not(:disabled) { color: #ef4444; }
.om-turn-act:disabled { opacity: 0.4; cursor: not-allowed; }
@media (hover: none) {
  .om-turn-acts { opacity: 1; }
}
.om-turn-user-text { display: block; }
.om-turn-user-refs { display: flex; flex-wrap: wrap; gap: 5px; margin-top: 6px; }
.om-turn-user-ref {
  display: inline-flex; align-items: center; gap: 5px; max-width: 240px;
  padding: 2px 8px; border-radius: 999px; font-size: 11px;
  background: rgba(255,255,255,.14); border: 1px solid rgba(255,255,255,.28);
}
.om-turn-user-ref-ico { flex-shrink: 0; font-size: 10.5px; }
.om-turn-user-ref-name { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.om-turn-user-atts { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 6px; }
.om-turn-user-atts img {
  width: 108px; max-height: 108px; border-radius: 7px; object-fit: cover;
  cursor: zoom-in; border: 1px solid rgba(255,255,255,.34); background: rgba(255,255,255,.12);
}
.om-turn-user-file {
  display: inline-flex; align-items: center; gap: 6px; max-width: 240px;
  padding: 5px 10px; border-radius: 7px; cursor: pointer;
  background: rgba(255,255,255,.12); border: 1px solid rgba(255,255,255,.26);
  font-size: 12px; line-height: 1.5;
}
.om-turn-user-file-icon { flex-shrink: 0; font-size: 13px; }
.om-turn-user-file-name { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.om-turn-user-file:hover { background: rgba(255,255,255,.2); }

/* 事件横幅（事件/巡检会话的触发输入） */
.om-turn-event {
  display: flex; gap: 9px; padding: 10px 13px; border-radius: 10px;
  background: rgba(245, 158, 11, 0.08); border: 1px solid rgba(245, 158, 11, 0.4); border-left-width: 3px;
}
.om-turn-ev-icon { color: #f59e0b; font-size: 14px; margin-top: 2px; flex-shrink: 0; }
.om-turn-ev-text {
  margin: 0; flex: 1; min-width: 0; white-space: pre-wrap; word-break: break-all;
  font-size: 12px; line-height: 1.6; color: #b45309; font-family: inherit;
}
html[data-theme='dark'] .om-turn-ev-text { color: #fbbf24; }

/* 工作段 */
.om-turn-work { min-width: 0; }
.om-turn-work-head {
  display: inline-flex; align-items: center; gap: 6px; border: none; background: transparent;
  cursor: pointer; padding: 4px 8px; border-radius: 8px; font-size: 12px;
  color: var(--color-slate, #909399);
}
.om-turn-work-head:hover { background: rgba(128, 128, 128, 0.1); }
.om-turn-work-title { font-weight: 500; }
.om-turn-fail { color: #ef4444; }
.om-turn-caret { font-size: 10px; transition: transform 0.15s; }
.om-turn-caret.open { transform: rotate(90deg); }
.om-turn-work-body {
  margin: 2px 0 0 10px; padding-left: 12px; border-left: 1px solid var(--border-card, rgba(128, 128, 128, 0.18));
  display: flex; flex-direction: column;
}
.om-turn-work-assist { color: var(--color-slate, #595959); font-size: 12.5px; }
.om-turn-work-assist :deep(.om-md) { font-size: 12.5px; color: var(--color-slate, #595959); }

/* 最终回答 */
.om-turn-final { min-width: 0; }
.om-turn-final.err :deep(.om-md) { color: #ef4444; }
</style>
