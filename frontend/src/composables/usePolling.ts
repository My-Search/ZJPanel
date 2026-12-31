import { computed, inject, onActivated, onBeforeUnmount, onDeactivated, provide, ref, watch, type InjectionKey, type Ref } from 'vue'

const visibilityKey: InjectionKey<Readonly<Ref<boolean>>> = Symbol('pageVisible')

function useDocumentVisible() {
  const visible = ref(!document.hidden)
  const sync = () => { visible.value = !document.hidden }
  document.addEventListener('visibilitychange', sync)
  onBeforeUnmount(() => document.removeEventListener('visibilitychange', sync))
  return visible
}

// 异步子组件可能在父页面已切走后才挂载，不能只靠自己收到 deactivated。
// 继承父级可见性，同时保留自身的 keep-alive 门控。只用于可暂停的数据刷新。
export function usePageVisible(shown?: () => boolean) {
  const foreground = inject(visibilityKey, null) ?? useDocumentVisible()
  const active = ref(true)
  const visible = computed(() => active.value && foreground.value && (shown?.() ?? true))
  provide(visibilityKey, visible)
  onActivated(() => { active.value = true })
  onDeactivated(() => { active.value = false })
  onBeforeUnmount(() => { active.value = false })
  return visible
}

type PollingOptions = {
  visible?: Readonly<Ref<boolean>> // 同一页面的多个定时器共用可见性，不重复监听 document
  enabled?: () => boolean
  immediate?: boolean
  resume?: boolean // 已有独立的重新同步流程时，由它负责恢复首帧
}

// 慢请求未结束时跳过周期帧；期间发生多次恢复也只补一次。
export function usePolling(fn: () => unknown, intervalMs: number, opts: PollingOptions = {}) {
  const visible = opts.visible ?? usePageVisible()
  const enabled = () => visible.value && (opts.enabled?.() ?? true)
  let busy = false
  let resumePending = false
  const tick = async () => {
    if (busy || !enabled()) return
    busy = true
    try { await fn() } catch { /* 后台请求走 getQuiet，失败等下一轮 */ }
    finally {
      busy = false
      if (resumePending) {
        resumePending = false
        void tick()
      }
    }
  }
  let first = true
  watch(enabled, (running, _, cleanup) => {
    if (!running) return
    if ((first ? opts.immediate : opts.resume) !== false) {
      if (busy) resumePending = true
      else void tick()
    }
    first = false
    const timer = window.setInterval(tick, intervalMs)
    cleanup(() => window.clearInterval(timer))
  }, { immediate: true })
  return visible
}

// 耗时展示与任务本身解耦，重新可见时取真实时间，不累计暂停期间的 tick。
export function useElapsedClock(enabled: () => boolean, visible?: Readonly<Ref<boolean>>) {
  const now = ref(Date.now())
  usePolling(() => { now.value = Date.now() }, 1000, { visible, enabled })
  return now
}
