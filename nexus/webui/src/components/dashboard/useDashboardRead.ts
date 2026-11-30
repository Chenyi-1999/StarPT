import axios from 'axios'
import { shallowRef, watch, type Ref } from 'vue'
import { createDashboardReadCache, type ReadResult } from './readCache'

const cache = createDashboardReadCache(async (path) => {
  const { data } = await axios.get<unknown>(path, { timeout: 12_000 })
  return data
})

export interface DashboardRead<T> extends ReadResult<T> {
  loading?: boolean
}

export function useDashboardRead<T>(
  path: Readonly<Ref<string>>,
  refreshKey: Readonly<Ref<number>>,
  decode: (value: unknown) => T,
  maxAge: number,
  fallback: string,
) {
  const result = shallowRef<DashboardRead<T>>({})

  watch(
    [path, refreshKey],
    ([url, stamp], previous, onCleanup) => {
      let current = true
      onCleanup(() => {
        current = false
      })
      if (!url) {
        result.value = {}
        return
      }
      const session = localStorage.getItem('token')
      const cached = cache.peek<T>(url, session)
      const force = previous?.[0] === url && stamp !== previous?.[1]
      result.value = { ...cached, error: cached.error ? fallback : undefined, loading: true }
      void cache.read(url, session, decode, maxAge, force).then((snapshot) => {
        if (current && session === localStorage.getItem('token')) {
          result.value = { ...snapshot, error: snapshot.error ? fallback : undefined }
        }
      })
    },
    { immediate: true },
  )
  return result
}
