import { computed, type Ref } from 'vue'
import {
  DASHBOARD_TJUPT_SECTIONS,
  type DashboardCardData,
  type DashboardCardFilters,
  type DashboardMetric,
  type DashboardTjuptSection,
} from './types'
import { useDashboardRead } from './useDashboardRead'
import { isCount, isRecord } from './validation'

const gibibyte = 1024 ** 3
const formatRunTime = new Intl.DateTimeFormat('zh-CN', {
  timeZone: 'Asia/Shanghai',
  month: 'numeric',
  day: 'numeric',
  hour: '2-digit',
  minute: '2-digit',
  hour12: false,
})

function decodeInventory(inventory: unknown) {
  if (inventory == null) return null
  if (
    !isRecord(inventory) ||
    !isCount(inventory.managed) ||
    !isCount(inventory.pending) ||
    !isCount(inventory.used_bytes) ||
    inventory.pending > inventory.managed
  ) {
    throw new Error('北洋园台账数据无效')
  }
  return { managed: inventory.managed, pending: inventory.pending, usedBytes: inventory.used_bytes }
}

function decodeFeedOverview(payload: unknown) {
  if (
    !isRecord(payload) ||
    !isRecord(payload.settings) ||
    typeof payload.running !== 'boolean' ||
    typeof payload.enabled !== 'boolean' ||
    typeof payload.rss_configured !== 'boolean'
  ) {
    throw new Error('北洋园运行状态无效')
  }
  const limit = payload.settings.total_limit_gib
  const activeLimit = payload.settings.active_limit
  const lastRun =
    typeof payload.last_run_at === 'string' ? Date.parse(payload.last_run_at) : Number.NaN
  return {
    inventory: decodeInventory(payload.inventory),
    activeLimit: isCount(activeLimit) && activeLimit > 0 ? activeLimit : undefined,
    totalLimit:
      typeof limit === 'number' && Number.isFinite(limit) && limit > 0 ? limit : undefined,
    enabled: payload.enabled,
    running: payload.running,
    configured: payload.rss_configured && Boolean(payload.settings.downloader_id),
    lastRun: Number.isFinite(lastRun) ? formatRunTime.format(lastRun) : undefined,
    lastMessage: typeof payload.last_message === 'string' ? payload.last_message.trim() : '',
  }
}

export function useTjuptFeedDashboard(
  active: Readonly<Ref<boolean>>,
  filters: Readonly<Ref<DashboardCardFilters>>,
  refreshKey: Readonly<Ref<number>>,
) {
  const reading = useDashboardRead(
    computed(() => (active.value ? '/api/plugins/tjupt/feed' : '')),
    refreshKey,
    decodeFeedOverview,
    15_000,
    '无法读取北洋园状态',
  )

  return computed<DashboardCardData>(() => {
    const { data, loading, error, updatedAt } = reading.value
    const shown = filters.value.tjupt_sections ?? DASHBOARD_TJUPT_SECTIONS.map(({ id }) => id)
    const showRecent = shown.includes('recent')
    const inventory = data?.inventory
    const metrics: (DashboardMetric & { id: DashboardTjuptSection })[] = [
      {
        id: 'managed',
        label: '在管种子',
        value: inventory?.managed ?? null,
        limit: data?.activeLimit,
        unit: '个',
      },
      {
        id: 'capacity',
        label: '容量占用',
        value: inventory ? Number((inventory.usedBytes / gibibyte).toFixed(2)) : null,
        limit: data?.totalLimit,
        unit: 'GiB',
      },
      { id: 'pending', label: '操作待确认', value: inventory?.pending ?? null, unit: '个' },
    ]
    const state = data?.running
      ? data.enabled
        ? '正在处理'
        : '正在结束本轮'
      : data?.enabled
        ? '循环运行中'
        : data?.configured
          ? '已停止'
          : '待配置'
    return {
      busy: loading,
      pollAutomatically: true,
      metrics: metrics.filter(({ id }) => shown.includes(id)),
      partial: !showRecent && loading && !data ? '正在读取北洋园状态…' : undefined,
      metadata: showRecent ? undefined : { error, updatedAt, freshFor: 90_000 },
      details: showRecent
        ? {
            loading,
            error,
            updatedAt,
            freshFor: 90_000,
            rows: data
              ? [
                  {
                    id: 'rss-cycle',
                    title: state,
                    hint: data.lastRun && '最近运行 ' + data.lastRun,
                    description:
                      data.lastMessage ||
                      (!data.configured ? '在插件中配置 RSS 和下载器' : '暂无运行记录'),
                  },
                ]
              : undefined,
          }
        : undefined,
    }
  })
}
