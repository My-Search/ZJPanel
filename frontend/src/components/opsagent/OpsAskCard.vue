<template>
  <div class="oa">
    <div class="oa-card">
      <div class="oa-head">
        <span class="oa-ico"><QuestionCircleOutlined /></span>
        <span class="oa-title">{{ t('opsagentui.askCard.title') }}</span>
        <span class="oa-count">{{ qIndex + 1 }} / {{ questions.length }}</span>
      </div>

      <!-- 顶部问题页签：点击直接跳到某题（已回答的题显示打勾） -->
      <div v-if="questions.length > 1" class="oa-tabs">
        <button
          v-for="(q, i) in questions" :key="i" type="button" class="oa-tab"
          :class="{ active: i === qIndex, done: hasAnswer(i) }"
          @click="qIndex = i"
        >
          <CheckOutlined v-if="hasAnswer(i)" class="oa-tab-check" />
          {{ q.header || t('opsagentui.askCard.questionFallback', { index: i + 1 }) }}
        </button>
      </div>

      <div class="oa-body">
        <div class="oa-qline">
          <span v-if="current?.header" class="oa-badge">{{ current.header }}</span>
          <span class="oa-question">{{ current?.question }}</span>
        </div>
        <div class="oa-sub" v-if="current?.multiSelect">{{ t('opsagentui.askCard.multiSelectHint') }}</div>

        <div class="oa-options" role="listbox" :aria-multiselectable="!!current?.multiSelect">
          <button
            v-for="(opt, i) in current?.options || []" :key="opt.label"
            type="button" class="oa-opt" :class="{ selected: isSelected(opt.label) }"
            role="option" :aria-selected="isSelected(opt.label)"
            @click="toggleOption(opt.label)"
          >
            <span v-if="current?.multiSelect" class="oa-check" :class="{ on: isSelected(opt.label) }">
              <CheckOutlined v-if="isSelected(opt.label)" />
            </span>
            <span v-else class="oa-radio" :class="{ on: isSelected(opt.label) }"><span /></span>
            <span class="oa-opt-no">{{ i + 1 }}.</span>
            <span class="oa-opt-txt">
              <span class="oa-opt-label">{{ opt.label }}</span>
              <span v-if="opt.description" class="oa-opt-desc">{{ opt.description }}</span>
            </span>
          </button>

          <!-- 「其他」始终作为最后一行：非空文本即计入回答 -->
          <div class="oa-opt oa-other" :class="{ selected: !!draft.custom.trim() }">
            <span v-if="current?.multiSelect" class="oa-check" :class="{ on: !!draft.custom.trim() }">
              <CheckOutlined v-if="draft.custom.trim()" />
            </span>
            <span v-else class="oa-radio" :class="{ on: !!draft.custom.trim() }"><span /></span>
            <span class="oa-opt-no">{{ (current?.options?.length || 0) + 1 }}.</span>
            <textarea
              v-model="draft.custom"
              class="oa-input"
              rows="1"
              :placeholder="t('opsagentui.askCard.otherPlaceholder')"
              @input="onCustomInput"
              @keydown="onInputKeydown"
            ></textarea>
          </div>
        </div>
      </div>

      <div class="oa-foot">
        <span class="oa-tip">{{ t('opsagentui.askCard.keyboardTip') }}</span>
        <span class="oa-spacer" />
        <button type="button" class="oa-btn ghost" :disabled="busy" @click="decline">{{ t('opsagentui.askCard.skip') }}</button>
        <button v-if="qIndex > 0" type="button" class="oa-btn ghost" :disabled="busy" @click="qIndex--">{{ t('opsagentui.askCard.prev') }}</button>
        <button v-if="qIndex < questions.length - 1" type="button" class="oa-btn" :disabled="busy" @click="next">{{ t('opsagentui.askCard.next') }}</button>
        <button v-else type="button" class="oa-btn primary" :disabled="busy || !answeredCount" @click="submit">
          <LoadingOutlined v-if="busy" spin />
          <span>{{ t('opsagentui.askCard.submit') }}</span>
        </button>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { QuestionCircleOutlined, CheckOutlined, LoadingOutlined } from '@ant-design/icons-vue'
import type { OpsAskQuestion } from '../../store/opsagent'

const { t } = useI18n()
const props = defineProps<{ questions: OpsAskQuestion[]; busy?: boolean }>()
const emit = defineEmits<{ submit: [answers: Record<string, string>]; decline: [] }>()

interface Draft { selected: string[]; custom: string }
const qIndex = ref(0)
const drafts = reactive<Draft[]>(props.questions.map(() => ({ selected: [], custom: '' })))

watch(() => props.questions, qs => {
  while (drafts.length < qs.length) drafts.push({ selected: [], custom: '' })
  if (qIndex.value >= qs.length) qIndex.value = Math.max(0, qs.length - 1)
}, { deep: true })

const current = computed(() => props.questions[qIndex.value] || null)
const draft = computed<Draft>(() => drafts[qIndex.value] || { selected: [], custom: '' })

function isSelected(label: string) {
  return draft.value.selected.includes(label)
}
function hasAnswer(i: number) {
  const d = drafts[i]
  return !!d && (d.selected.length > 0 || !!d.custom.trim())
}
const answeredCount = computed(() => props.questions.filter((_, i) => hasAnswer(i)).length)

function toggleOption(label: string) {
  if (!current.value) return
  const d = draft.value
  if (current.value.multiSelect) {
    const i = d.selected.indexOf(label)
    if (i >= 0) d.selected.splice(i, 1)
    else d.selected.push(label)
    return
  }
  d.selected = [label]
  d.custom = '' // 单选选中选项即视为放弃「其他」自定义回答
  // 单选点击后自动推进；最后一题留在原地，由用户确认提交（避免误触）
  if (qIndex.value < props.questions.length - 1) {
    setTimeout(() => { if (qIndex.value < props.questions.length - 1) qIndex.value++ }, 120)
  }
}
function onCustomInput() {
  if (!current.value?.multiSelect) draft.value.selected = []
}
function next() {
  if (qIndex.value < props.questions.length - 1) qIndex.value++
}
function collectAnswers(): Record<string, string> {
  const answers: Record<string, string> = {}
  props.questions.forEach((q, i) => {
    const d = drafts[i]
    if (!d) return
    const values = [...d.selected]
    const custom = d.custom.trim()
    if (custom && !values.includes(custom)) values.push(custom)
    if (values.length) answers[q.question] = values.join(', ')
  })
  return answers
}
function submit() {
  if (props.busy) return
  const answers = collectAnswers()
  if (!Object.keys(answers).length) return
  emit('submit', answers)
}
function decline() {
  if (!props.busy) emit('decline')
}
function onInputKeydown(e: KeyboardEvent) {
  if (e.isComposing || e.keyCode === 229) return
  if (e.key === 'Escape') {
    e.preventDefault()
    if (qIndex.value > 0) qIndex.value--
    else decline()
    return
  }
  if (e.key === 'Enter') {
    if (e.ctrlKey || e.metaKey) {
      e.preventDefault()
      submit()
      return
    }
    if (!e.shiftKey) {
      e.preventDefault()
      if (qIndex.value < props.questions.length - 1) next()
      else submit()
    }
  }
}
</script>

<style scoped>
.oa { margin: 0 16px 8px; }
.oa-card {
  border: 1px solid rgba(22,119,255,.28); border-radius: 14px;
  background: var(--surface-card, #fff); box-shadow: 0 8px 24px rgba(0,0,0,.12);
  display: flex; flex-direction: column; overflow: hidden; max-height: min(58vh, 520px);
}
.oa-head { display: flex; align-items: center; gap: 7px; padding: 10px 14px 8px; }
.oa-ico { color: #1677ff; font-size: 14px; }
.oa-title { flex: 1; font-size: 12.5px; font-weight: 600; color: var(--color-ink); }
.oa-count { font-size: 11px; color: var(--color-slate); font-variant-numeric: tabular-nums; }
.oa-tabs {
  display: flex; gap: 6px; padding: 0 14px 8px; overflow-x: auto; flex-shrink: 0;
}
.oa-tab {
  flex-shrink: 0; display: inline-flex; align-items: center; gap: 4px;
  border: 1px solid var(--border-card, rgba(128,128,128,.22)); border-radius: 999px;
  background: transparent; color: var(--color-slate); font-size: 11px; padding: 3px 9px;
  cursor: pointer; font-family: inherit;
}
.oa-tab.active { border-color: #1677ff; color: #1677ff; background: rgba(22,119,255,.08); }
.oa-tab.done { color: #22c55e; border-color: rgba(34,197,94,.4); }
.oa-tab-check { font-size: 10px; }
.oa-body { overflow-y: auto; padding: 0 14px 8px; }
.oa-qline { display: flex; align-items: baseline; gap: 8px; flex-wrap: wrap; }
.oa-badge {
  flex-shrink: 0; font-size: 10.5px; color: #1677ff; background: rgba(22,119,255,.1);
  border: 1px solid rgba(22,119,255,.28); border-radius: 5px; padding: 1px 6px;
}
.oa-question { font-size: 13px; line-height: 1.65; color: var(--color-ink); white-space: pre-wrap; word-break: break-word; }
.oa-sub { font-size: 11px; color: var(--color-slate); margin-top: 3px; }
.oa-options { display: flex; flex-direction: column; gap: 5px; margin-top: 9px; }
.oa-opt {
  width: 100%; display: flex; align-items: flex-start; gap: 8px; text-align: left;
  border: 1px solid transparent; border-radius: 9px; background: rgba(128,128,128,.06);
  padding: 7px 9px; cursor: pointer; font-family: inherit; color: var(--color-ink);
}
.oa-opt:hover { background: rgba(22,119,255,.08); }
.oa-opt.selected { border-color: rgba(22,119,255,.45); background: rgba(22,119,255,.1); }
.oa-radio, .oa-check {
  flex-shrink: 0; margin-top: 2px; width: 15px; height: 15px; border-radius: 50%;
  border: 1.5px solid var(--border-card, rgba(128,128,128,.45)); display: grid; place-items: center;
}
.oa-check { border-radius: 4px; }
.oa-radio.on { border-color: #1677ff; }
.oa-radio.on span { width: 7px; height: 7px; border-radius: 50%; background: #1677ff; }
.oa-check.on { border-color: #1677ff; background: #1677ff; color: #fff; font-size: 9px; }
.oa-opt-no { flex-shrink: 0; font-size: 11.5px; color: var(--color-slate); min-width: 16px; }
.oa-opt-txt { min-width: 0; display: flex; flex-direction: column; gap: 1px; }
.oa-opt-label { font-size: 12.5px; font-weight: 500; }
.oa-opt-desc { font-size: 11px; color: var(--color-slate); line-height: 1.45; }
.oa-other { cursor: default; }
.oa-other.selected { border-color: rgba(22,119,255,.45); background: rgba(22,119,255,.06); }
.oa-input {
  flex: 1; min-width: 0; resize: none; border: none; outline: none; background: transparent;
  color: var(--color-ink); font-size: 12.5px; font-family: inherit; line-height: 1.55;
  padding: 1px 0; min-height: 20px; max-height: 90px;
}
.oa-input::placeholder { color: var(--color-slate); }
.oa-foot {
  display: flex; align-items: center; gap: 7px; flex-wrap: wrap;
  padding: 8px 14px 11px; border-top: 1px solid var(--border-card, rgba(128,128,128,.16));
}
.oa-tip { font-size: 10.5px; color: var(--color-slate); min-width: 0; }
.oa-spacer { flex: 1; }
.oa-btn {
  display: inline-flex; align-items: center; gap: 5px; border-radius: 7px;
  border: 1px solid var(--border-card, rgba(128,128,128,.28)); background: transparent;
  color: var(--color-ink); font-size: 12px; padding: 4px 11px; cursor: pointer; font-family: inherit;
}
.oa-btn:hover { border-color: rgba(22,119,255,.5); color: #1677ff; }
.oa-btn.ghost { color: var(--color-slate); border-color: transparent; }
.oa-btn.primary { background: #1677ff; border-color: #1677ff; color: #fff; font-weight: 600; }
.oa-btn.primary:hover { background: #4096ff; color: #fff; }
.oa-btn:disabled { opacity: .5; cursor: not-allowed; }
@media (max-width: 720px) {
  .oa { margin: 0 10px 8px; }
  .oa-tip { width: 100%; order: 5; }
  .oa-spacer { display: none; }
}
</style>