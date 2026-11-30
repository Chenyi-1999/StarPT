import assert from 'node:assert/strict'
import test from 'node:test'
import { createDashboardReadCache } from '../src/components/dashboard/readCache.ts'

test('coalesces the same read while independent downloader requests proceed', async () => {
  const requested = []
  const waits = new Map()
  const cache = createDashboardReadCache((path) => {
    requested.push(path)
    return new Promise((resolve) => waits.set(path, resolve))
  })
  const decode = (value) => value
  const first = cache.read('/downloader?downloader_id=a', 'session', decode, 10)
  const duplicate = cache.read('/downloader?downloader_id=a', 'session', decode, 10, true)
  const another = cache.read('/downloader?downloader_id=b', 'session', decode, 10)
  assert.equal(first, duplicate)
  await Promise.resolve()
  assert.deepEqual(requested, ['/downloader?downloader_id=a', '/downloader?downloader_id=b'])
  waits.get('/downloader?downloader_id=a')(7)
  waits.get('/downloader?downloader_id=b')(0)
  assert.equal((await first).data, 7)
  assert.equal((await another).data, 0)
})

test('preserves genuine zero through a failed refresh and partitions by session', async () => {
  let unavailable = false
  let requests = 0
  const cache = createDashboardReadCache(
    async () => {
      requests++
      if (unavailable) throw new Error('暂不可用')
      return 0
    },
    () => 1234,
  )
  const decode = (value) => value
  assert.deepEqual(await cache.read('/count', 'first', decode, 10), { data: 0, updatedAt: 1234 })
  assert.deepEqual(await cache.read('/count', 'first', decode, 10), { data: 0, updatedAt: 1234 })
  assert.equal(requests, 1)

  unavailable = true
  const stale = await cache.read('/count', 'first', decode, 10, true)
  assert.deepEqual(stale, { data: 0, updatedAt: 1234, error: '暂不可用' })
  assert.equal(requests, 2)

  const unknown = await cache.read('/count', 'second', decode, 10)
  assert.deepEqual(unknown, { error: '暂不可用' })
  assert.equal(requests, 3)
})

test('does not let a response started by an earlier session fill the current cache', async () => {
  let finish
  const cache = createDashboardReadCache(
    () =>
      new Promise((resolve) => {
        finish = resolve
      }),
  )
  const request = cache.read('/count', 'old', (value) => value, 10)
  await Promise.resolve()
  assert.deepEqual(cache.peek('/count', 'new'), {})
  finish({ count: 88 })
  await request
  assert.deepEqual(cache.peek('/count', 'new'), {})
})
