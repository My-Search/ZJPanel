<template>
  <div class="oas">
    <div class="oas-head">
      <QuestionCircleOutlined class="oas-ico" />
      <span class="oas-title">{{ t('opsagentui.askSummary.title') }}</span>
      <span class="oas-count">{{ t('opsagentui.askSummary.questionCount', { count: meta.questions.length }) }}</span>
      <span v-if="meta.declined" class="oas-skip">{{ t('opsagentui.askSummary.skipped') }}</span>
    </div>
    <div class="oas-list">
      <div v-for="(q, i) in meta.questions" :key="i" class="oas-item">
        <div class="oas-q">
          <span v-if="q.header" class="oas-badge">{{ q.header }}</span>
          <span>{{ q.question }}</span>
        </div>
        <div class="oas-a" :class="{ empty: !answerOf(q.question) }">{{ answerOf(q.question) || t('opsagentui.askSummary.unanswered') }}</div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { QuestionCircleOutlined } from '@ant-design/icons-vue'
import type { OpsMessage } from '../../store/opsagent'
import { askOf } from './meta'

const { t } = useI18n()
const props = defineProps<{ msg: OpsMessage }>()
const meta = computed(() => askOf(props.msg)!)
function answerOf(q: string) {
  return String(meta.value.answers?.[q] || '').trim()
}
</script>

<style scoped>
.oas {
  margin: 6px 0 6px 10px; max-width: 720px; border-radius: 9px;
  border: 1px solid rgba(22,119,255,.2); background: rgba(22,119,255,.045);
  font-size: 12px; overflow: hidden;
}
.oas-head { display: flex; align-items: center; gap: 6px; padding: 7px 10px; border-bottom: 1px solid rgba(22,119,255,.14); }
.oas-ico { color: #1677ff; font-size: 12px; }
.oas-title { font-weight: 600; color: var(--color-ink); }
.oas-count { font-size: 10.5px; color: var(--color-slate); }
.oas-skip { margin-left: auto; font-size: 10.5px; color: #f59e0b; }
.oas-list { padding: 4px 10px 8px; display: flex; flex-direction: column; gap: 7px; }
.oas-item { min-width: 0; }
.oas-q { display: flex; align-items: baseline; gap: 6px; flex-wrap: wrap; color: var(--color-ink); line-height: 1.5; }
.oas-badge {
  flex-shrink: 0; font-size: 10px; color: #1677ff; background: rgba(22,119,255,.1);
  border: 1px solid rgba(22,119,255,.25); border-radius: 4px; padding: 0 5px;
}
.oas-a { margin: 2px 0 0 2px; padding-left: 8px; border-left: 2px solid rgba(22,119,255,.35); font-size: 11.5px; color: var(--color-slate); line-height: 1.5; }
.oas-a.empty { color: var(--color-slate); opacity: .7; }
</style>