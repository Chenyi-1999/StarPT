export interface ReadResult<T> {
  data?: T
  updatedAt?: number
  error?: string
}

interface CacheEntry {
  result: ReadResult<unknown>
  pending?: Promise<ReadResult<unknown>>
  lastUsed: number
}

/** Same-URL consumers share in-flight reads and the last successful result. */
export function createDashboardReadCache(
  get: (path: string) => Promise<unknown>,
  now = Date.now,
  maximum = 96,
) {
  const entries = new Map<string, CacheEntry>()
  let session: string | null | undefined

  function entryFor(path: string, currentSession: string | null) {
    if (currentSession !== session) {
      entries.clear()
      session = currentSession
    }

    const existing = entries.get(path)
    if (existing) {
      existing.lastUsed = now()
      return existing
    }

    if (entries.size >= maximum) {
      let oldest: [string, CacheEntry] | undefined
      for (const candidate of entries) {
        if (!candidate[1].pending && (!oldest || candidate[1].lastUsed < oldest[1].lastUsed)) {
          oldest = candidate
        }
      }
      if (oldest) entries.delete(oldest[0])
    }
    const entry: CacheEntry = { result: {}, lastUsed: now() }
    entries.set(path, entry)
    return entry
  }

  function peek<T>(path: string, currentSession: string | null): ReadResult<T> {
    return entryFor(path, currentSession).result as ReadResult<T>
  }

  function read<T>(
    path: string,
    currentSession: string | null,
    decode: (value: unknown) => T,
    maxAge: number,
    force = false,
  ): Promise<ReadResult<T>> {
    const entry = entryFor(path, currentSession)
    if (entry.pending) return entry.pending as Promise<ReadResult<T>>

    const { error, updatedAt } = entry.result
    if (!force && !error && updatedAt !== undefined && now() - updatedAt < maxAge) {
      return Promise.resolve(entry.result as ReadResult<T>)
    }

    entry.pending = Promise.resolve()
      .then(() => get(path))
      .then(decode)
      .then((data) => (entry.result = { data, updatedAt: now() }))
      .catch((cause: unknown) => {
        const message = cause instanceof Error ? cause.message : ''
        return (entry.result = { ...entry.result, error: message || '数据读取失败' })
      })
      .finally(() => {
        entry.pending = undefined
      })
    return entry.pending as Promise<ReadResult<T>>
  }

  return { peek, read }
}
