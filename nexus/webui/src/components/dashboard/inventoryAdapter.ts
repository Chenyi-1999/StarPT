import { computed, shallowRef, watch, type Ref } from 'vue'
import {
  DASHBOARD_INVENTORY_FILTERS,
  type DashboardCardData,
  type DashboardCardFilters,
  type DashboardPicker,
  type DashboardRow,
  type DashboardTone,
} from './types'
import { useDashboardRead } from './useDashboardRead'
import { isCount, isRecord } from './validation'

interface Downloader {
  id: string
  name: string
  enabled: boolean
}

const states: Record<string, { label: string; tone: DashboardTone }> = {
  seeding: { label: '做种中', tone: 'success' },
  downloading: { label: '下载中', tone: 'info' },
  paused: { label: '已暂停', tone: 'neutral' },
  checking: { label: '校验中', tone: 'accent' },
  queued: { label: '排队中', tone: 'warning' },
  error: { label: '异常', tone: 'danger' },
  other: { label: '其他', tone: 'unknown' },
}

const path = '/api/plugins/downloader-summary/inventory'
const cacheAge = 30_000
const snapshotFreshness = 5 * 60_000

function decodeDownloaders(value: unknown) {
  if (!isRecord(value) || !Array.isArray(value.downloaders)) {
    throw new Error('下载器列表响应无效')
  }
  return value.downloaders.map((row: unknown): Downloader => {
    if (
      !isRecord(row) ||
      typeof row.id !== 'string' ||
      typeof row.name !== 'string' ||
      typeof row.enabled !== 'boolean'
    ) {
      throw new Error('下载器格式无效')
    }
    return { id: row.id, name: row.name || row.id, enabled: row.enabled }
  })
}

function decodeInventory(value: unknown) {
  if (
    !isRecord(value) ||
    !isCount(value.total) ||
    !isCount(value.source_total) ||
    !isCount(value.refreshed_at) ||
    value.refreshed_at < 1 ||
    value.refreshed_at > 8.64e12 ||
    !Array.isArray(value.groups) ||
    !isRecord(value.options)
  ) {
    throw new Error('统计响应无效')
  }
  const rows = value.groups.slice(0, 15).map((group: unknown): DashboardRow => {
    if (
      !isRecord(group) ||
      typeof group.key !== 'string' ||
      typeof group.label !== 'string' ||
      !isCount(group.total) ||
      !isRecord(group.counts)
    ) {
      throw new Error('统计分组格式无效')
    }
    const counts = group.counts
    return {
      id: group.key,
      title: group.label,
      hint: group.total.toLocaleString('zh-CN') + ' 个',
      statuses: Object.entries(states).flatMap(([id, { label, tone }]) => {
        const count = counts[id]
        return isCount(count) && count > 0
          ? [{ id, name: `${count} 个`, label, tone, status: id }]
          : []
      }),
    }
  })
  const options = Object.fromEntries(
    Object.entries(value.options).map(([name, list]) => {
      if (!Array.isArray(list)) throw new Error('统计筛选格式无效')
      return [
        name,
        list.map((choice: unknown) => {
          if (
            !isRecord(choice) ||
            typeof choice.key !== 'string' ||
            typeof choice.label !== 'string'
          ) {
            throw new Error('统计筛选项格式无效')
          }
          return { key: choice.key, label: choice.label }
        }),
      ]
    }),
  )
  return {
    rows,
    options,
    refreshedAt: value.refreshed_at * 1000,
    rowCount: value.groups.length,
    count: value.total,
    sourceCount: value.source_total,
  }
}

export function useDashboardInventoryPreferences(
  filters: Readonly<Ref<DashboardCardFilters>>,
  active: Readonly<Ref<boolean>>,
  refreshKey: Readonly<Ref<number>>,
) {
  const downloaders = useDashboardRead(
    computed(() => (active.value ? path : '')),
    refreshKey,
    decodeDownloaders,
    cacheAge,
    '无法读取下载器列表',
  )
  const downloader = computed(() => {
    const available = downloaders.value.data ?? []
    const configuredID = filters.value.downloader_id
    if (configuredID) return available.find(({ id }) => id === configuredID)
    return available.find(({ enabled }) => enabled)
  })

  const query = computed(() => {
    if (!active.value || !downloader.value?.enabled) return ''
    const params = new URLSearchParams({
      downloader_id: downloader.value.id,
      dimension: 'category',
    })
    for (const { id } of DASHBOARD_INVENTORY_FILTERS) {
      const selected = filters.value[id]
      if (selected) params.set(id, selected)
    }
    return path + '?' + params
  })
  const result = useDashboardRead(
    query,
    refreshKey,
    decodeInventory,
    cacheAge,
    '无法读取下载器统计',
  )
  const recent = shallowRef<{
    id: string
    options: NonNullable<typeof result.value.data>['options']
  }>()
  watch(
    result,
    ({ data }) => {
      if (data && downloader.value)
        recent.value = { id: downloader.value.id, options: data.options }
    },
    { flush: 'sync' },
  )
  const pickers = computed<DashboardPicker[]>(() => {
    const knownOptions =
      recent.value?.id === downloader.value?.id ? recent.value?.options : undefined
    const configuredID = filters.value.downloader_id
    const downloaderOptions: DashboardPicker['options'] = (downloaders.value.data ?? []).map(
      (row) => ({
        key: row.id,
        label: row.name + (row.enabled ? '' : '（已停用）'),
        disabled: !row.enabled,
      }),
    )
    if (configuredID && !downloaderOptions.some(({ key }) => key === configuredID)) {
      downloaderOptions.push({ key: configuredID, label: '已选下载器不可用', disabled: true })
    }
    if (!downloaderOptions.length) {
      downloaderOptions.push({
        key: '',
        label: downloaders.value.loading ? '正在读取…' : '请选择下载器',
      })
    }

    return [
      {
        key: 'downloader_id',
        primary: true,
        clears: ['category', 'tag', 'tracker'],
        label: '下载器',
        value: downloader.value?.id ?? configuredID ?? '',
        options: downloaderOptions,
        disabled: !downloaders.value.data?.some(({ enabled }) => enabled),
      },
      ...DASHBOARD_INVENTORY_FILTERS.map(({ id, label }) => {
        const value = filters.value[id] ?? ''
        const choices =
          id === 'status'
            ? Object.entries(states).map(([key, option]) => ({ key, label: option.label }))
            : (knownOptions?.[id] ?? [])
        const options = [{ key: '', label: '全部' }, ...choices]
        if (value && !options.some(({ key }) => key === value)) {
          options.push({ key: value, label: '上次保存的选项' })
        }
        return { key: id, label, value, options, disabled: !downloader.value?.enabled }
      }),
    ]
  })
  return { pickers, result, downloader, downloaders }
}

export function useInventoryDashboard(
  active: Readonly<Ref<boolean>>,
  filters: Readonly<Ref<DashboardCardFilters>>,
  refreshKey: Readonly<Ref<number>>,
) {
  const { pickers, result, downloader, downloaders } = useDashboardInventoryPreferences(
    filters,
    active,
    refreshKey,
  )
  return computed<DashboardCardData>(() => {
    const list = downloaders.value
    const summary = result.value
    const data = summary.data
    const unavailable = list.data && !downloader.value?.enabled
    const hasFilters = DASHBOARD_INVENTORY_FILTERS.some(({ id }) => Boolean(filters.value[id]))
    return {
      busy: list.loading || summary.loading,
      metrics: [
        {
          label: hasFilters ? '匹配种子' : '种子总数',
          value: data?.count ?? null,
          unit: '个',
        },
        ...(hasFilters
          ? [{ label: '下载器种子总数', value: data?.sourceCount ?? null, unit: '个' }]
          : []),
      ],
      details: {
        rows: data?.rows,
        total: data?.rowCount,
        loading: list.loading || summary.loading,
        empty: hasFilters ? '没有符合筛选的种子' : '此下载器暂无种子',
        error: summary.error ?? list.error,
        notice: unavailable
          ? filters.value.downloader_id
            ? '已选下载器不可用，请切换下载器。'
            : '暂无启用的下载器。'
          : undefined,
        updatedAt: data?.refreshedAt,
        freshFor: snapshotFreshness,
      },
      pickers: pickers.value,
    }
  })
}
