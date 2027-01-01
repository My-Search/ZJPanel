import { computed, ref } from 'vue'
import { isAxiosError } from 'axios'
import { message, Modal } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { get, put } from '../api'
import { edgeURL, policyDraftIncomplete, type EdgeView, type Policy, type Exception, type EdgeHealth } from '../components/edgeWaf'

// 实时防护配置与日志页共用同一份配置草稿：在日志里标记误报生成的例外必须落在这份草稿上，
// 修改后自动保存发布（不再提供手动验证/发布按钮）。
const busy = ref(false)
const saving = ref(false)
const saveFailed = ref(false)
const saveInvalid = ref(false)
const view = ref<EdgeView>()
const health = ref<EdgeHealth>()
const healthUnknown = ref(false)
const conflict = ref(false)
const draft = ref<Policy>()
const advancedOpen = ref<string[]>([])
let saveTimer: ReturnType<typeof setTimeout> | undefined
let saveAgain = false

const clone = <T>(value: T): T => JSON.parse(JSON.stringify(value))
const samePolicy = (a?: Policy, b?: Policy) => JSON.stringify(a) === JSON.stringify(b)
const adopt = (c: Policy) => { draft.value = clone(c) }

// 清理过期定时器，避免离开页面后继续提交。
function cancelPendingSave() {
  if (saveTimer) { clearTimeout(saveTimer); saveTimer = undefined }
  saveAgain = false
}

function scheduleSave(delay = 600) {
  if (saveTimer) clearTimeout(saveTimer)
  saveTimer = setTimeout(() => { saveTimer = undefined; void saveNow() }, delay)
}

// 简单开关和高级编辑共用同一个乐观锁与发布通道。只有成功的快照能替换已发布配置。
async function publish(target: EdgeView, snapshot: Policy) {
  const res = await put<{ revision: number }>(edgeURL + '/policy', { revision: target.revision, config: snapshot }, { silent: true, timeout: 90000 })
  target.revision = res.revision
  target.config = clone(snapshot)
  target.history = [{ id: res.revision, createdAt: new Date().toISOString() }, ...target.history].slice(0, 50)
  if (health.value) {
    health.value.revision = res.revision
    healthUnknown.value = true
    void get<EdgeHealth>(edgeURL + '/health', undefined, { silent: true }).then(h => {
      if (target === view.value && h.revision === target.revision) { health.value = h; healthUnknown.value = false }
    }).catch(() => { /* 下一次轮询重试 */ })
  }
}
async function saveNow() {
  const target = view.value
  const current = draft.value
  if (!target || !current || conflict.value || policyDraftIncomplete(current) || samePolicy(current, target.config)) return
  if (saving.value) { saveAgain = true; return }
  saving.value = true
  saveFailed.value = false
  saveInvalid.value = false
  const snapshot = clone(current)
  let rejected = false
  try {
    await publish(target, snapshot)
  } catch (err) {
    rejected = isAxiosError(err) && err.response?.status === 400
    if (isAxiosError(err) && err.response?.status === 409) conflict.value = true
    else if (rejected) { saveInvalid.value = true; saveFailed.value = false }
    else saveFailed.value = true
  } finally {
    saving.value = false
    if (saveAgain) {
      saveAgain = false
      const changedWhileSaving = !samePolicy(draft.value, snapshot)
      if (!conflict.value && !saveFailed.value && !policyDraftIncomplete(draft.value) && (!rejected || changedWhileSaving)) scheduleSave(200)
    }
  }
}

export function useEdgeWaf() {
  const { t } = useI18n()
  const stale = computed(() => conflict.value || (!!view.value && !!health.value && view.value.revision !== health.value.revision))
  const healthLevel = computed(() => {
    const h = health.value
    if (healthUnknown.value || !h) return 'warning'
    if (!h.configured || !h.worker.online) return h.active ? 'error' : 'warning'
    if (!h.ready) return 'error'
    return h.active ? 'success' : 'info'
  })
  const healthColor = computed(() => {
    if (!health.value || healthUnknown.value) return 'default'
    return ({ success: 'green', info: 'default', warning: 'orange', error: 'red' } as Record<string, string>)[healthLevel.value] || 'default'
  })
  const healthShort = computed(() => {
    const h = health.value
    if (!h || healthUnknown.value) return t('edge.statusUnknown')
    if (!h.configured || !h.worker.online) return t('edge.statusOffline')
    if (!h.ready) return t('edge.statusDrift')
    return h.active ? t('edge.readyShort', { id: h.revision }) : t('edge.statusInactive')
  })
  const healthMessage = computed(() => {
    const h = health.value
    if (healthUnknown.value || !h) return t('edge.healthUnknown')
    if (!h.configured || !h.worker.online) return t('edge.offline')
    if (h.worker.writeFailed) return t('edge.writeFailed')
    if (!h.ready) return t('edge.drift')
    return h.active ? t('edge.ready', { id: h.revision }) : t('edge.inactive')
  })
  const options = (values: string[]) => values.map(value => ({ value, label: t(`edge.${value}`) }))
  const incomplete = computed(() => policyDraftIncomplete(draft.value))
  const profile = computed(() => draft.value && draft.value.profiles[draft.value.default])
  const dirty = computed(() => !samePolicy(view.value?.config, draft.value))
  const active = computed(() => {
    const d = draft.value
    return d && [d.default, ...Object.values(d.sites), ...d.routes.map(r => r.profile)].some(n => d.profiles[n]?.mode !== 'off')
  })
  const domains = computed(() => [...new Set([...(view.value?.sites || []).map(s => s.domain.toLowerCase()), ...Object.keys(draft.value?.sites || {})])].sort())
  const domainNames = computed(() => domains.value.map(value => ({ value, label: value })))

  function markChanged() {
    if (!view.value || !draft.value || conflict.value) return
    saveInvalid.value = false
    if (incomplete.value) {
      if (saveTimer) { clearTimeout(saveTimer); saveTimer = undefined }
      return
    }
    if (saving.value) { saveAgain = true; return }
    saveFailed.value = false
    if (!samePolicy(draft.value, view.value.config)) scheduleSave()
  }

  async function publishDraft(value: Policy, revision: number): Promise<'ok' | 'invalid' | 'stale' | 'failed'> {
    const target = view.value
    if (!target || saving.value || dirty.value || stale.value || target.revision !== revision) return 'stale'
    saving.value = true
    try {
      const snapshot = clone(value)
      await publish(target, snapshot)
      adopt(snapshot)
      saveFailed.value = false
      return 'ok'
    } catch (err) {
      if (isAxiosError(err) && err.response?.status === 409) { conflict.value = true; return 'stale' }
      if (isAxiosError(err) && err.response?.status === 400) return 'invalid'
      return 'failed'
    } finally { saving.value = false }
  }

  function addException(x?: Exception) {
    if (x && draft.value?.exceptions.some(e => e.site === x.site && e.method === x.method && e.path === x.path && e.rule === x.rule && e.arg === x.arg && e.location === x.location && (!e.expires || e.expires * 1000 > Date.now()))) {
      advancedOpen.value = ['exceptions']
      message.info(t('edge.exceptionExists'))
      return
    }
    draft.value?.exceptions.push(x || { site: domains.value[0] || '', method: 'POST', path: '/', arg: '', rule: 910200, location: 'form' })
    advancedOpen.value = ['exceptions']
    if (x) message.info(t('edge.exceptionAdded'))
    markChanged()
  }

  async function load() {
    busy.value = true
    try {
      const v = await get<EdgeView>(edgeURL + '/view')
      if (v?.config) {
        health.value = v
        conflict.value = false
        healthUnknown.value = false
        saveFailed.value = false
        saveInvalid.value = false
        view.value = v
        adopt(v.config)
      }
    } catch { healthUnknown.value = true } finally { busy.value = false }
  }
  async function ensureLoaded() {
    if (!view.value && !busy.value) await load()
  }
  function replaceDraft(fn: () => Promise<void>) {
    if (!dirty.value) return fn()
    Modal.confirm({ title: t('edge.discard'), onOk: fn })
  }
  const reload = () => { cancelPendingSave(); return replaceDraft(load) }

  return {
    busy, saving, saveFailed, saveInvalid, incomplete, view, health, healthUnknown, conflict, draft, advancedOpen,
    stale, healthLevel, healthColor, healthShort, healthMessage, options, profile, dirty, active, domains, domainNames,
    markChanged, publishDraft, addException, load, ensureLoaded, replaceDraft, reload, cancelPendingSave,
  }
}
