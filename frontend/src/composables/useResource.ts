import { reactive, shallowRef, ref } from 'vue'
import { usePolling } from './usePolling'
import type { DataPhase } from '../shared/ui/metrics'

// 每个数据源独立交付并重试。首帧失败不冒充空列表，后续失败保留有标记的上次结果。
export function useResource<T>(fetch: () => Promise<T>, intervalMs?: number, enabled?: () => boolean) {
  const data = shallowRef<T>()
  const phase = ref<DataPhase>('loading')
  const pending = ref(false)
  let current: Promise<void> | undefined

  function refresh() {
    if (current) return current
    pending.value = true
    current = Promise.resolve().then(fetch).then(result => {
      data.value = result
      phase.value = Array.isArray(result) && !result.length ? 'empty' : 'ready'
    }).catch(() => {
      phase.value = data.value === undefined ? 'error' : 'stale'
    }).finally(() => {
      current = undefined
      pending.value = false
    })
    return current
  }

  // 写操作完成时，在途查询可能还是写入前的结果；等它落地后再补一次。
  async function reload() {
    if (current) await current
    await refresh()
  }

  if (intervalMs) usePolling(refresh, intervalMs, { enabled })
  return reactive({ data, phase, pending, refresh, reload })
}
