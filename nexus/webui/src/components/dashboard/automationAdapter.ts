import { computed, type Ref } from 'vue'
import {
  DASHBOARD_AUTOMATION_RINGS,
  type DashboardCardData,
  type DashboardCardFilters,
  type DashboardIndicator,
  type DashboardRow,
  type DashboardTone,
} from './types'
import { isRecord, isCount } from './validation'
import { useDashboardRead } from './useDashboardRead'

type RingID = (typeof DASHBOARD_AUTOMATION_RINGS)[number]['id']

const previewLimit = 15
const freshness = 60_000
const sharedReadAge = 15_000
const taskPath = '/api/automation/tasks?'
const targetStatus: Record<string, { label: string; tone: DashboardTone }> = {
  published: { label: '已发布', tone: 'success' },
  duplicate: { label: '重复', tone: 'warning' },
  failed: { label: '失败', tone: 'danger' },
  unpublished: { label: '未发布', tone: 'neutral' },
  unknown: { label: '未知', tone: 'unknown' },
}

const needReviewReasons: Record<string, string> = {
  needs_review: '结果需要人工核对',
  waiting_target: '目标站查重待核对',
  waiting_media: '资料需要人工确认',
  media_review: '媒体待核对',
}

function taskDecoder(ring: RingID, pluginId: string) {
  return (payload: unknown) => {
    if (
      !isRecord(payload) ||
      payload.success !== true ||
      !Array.isArray(payload.tasks) ||
      !isCount(payload.total)
    ) {
      throw new Error('任务响应无效')
    }
    if (payload.total < payload.tasks.length) throw new Error('任务总数无效')

    const rows = payload.tasks.slice(0, previewLimit).map((task: unknown): DashboardRow => {
      if (
        !isRecord(task) ||
        typeof task.id !== 'string' ||
        !task.id ||
        typeof task.title !== 'string'
      ) {
        throw new Error('任务格式无效')
      }

      const row: DashboardRow = { id: task.id, title: task.title || task.id }
      if (ring === 'downloading') {
        const progress = task.download_progress
        row.progress =
          typeof progress === 'number' &&
          Number.isFinite(progress) &&
          progress >= 0 &&
          progress <= 1
            ? progress
            : null
      } else if (ring === 'review') {
        row.hint = typeof task.target === 'string' ? task.target : undefined
        row.description =
          (typeof task.message === 'string' && task.message) ||
          (typeof task.state === 'string' && needReviewReasons[task.state]) ||
          '需要人工核对'
        row.detail = {
          to: { path: '/plugins', query: { plugin: pluginId, review: task.id } },
          label: '去核对',
        }
      } else {
        row.statuses = Array.isArray(task.targets)
          ? task.targets.flatMap((target: unknown) => {
              if (!isRecord(target) || typeof target.id !== 'string' || !target.id) return []
              const status =
                typeof target.status === 'string' &&
                Object.prototype.hasOwnProperty.call(targetStatus, target.status)
                  ? target.status
                  : 'unknown'
              return [
                {
                  id: target.id,
                  name: typeof target.name === 'string' && target.name ? target.name : target.id,
                  status,
                  ...targetStatus[status]!,
                },
              ]
            })
          : undefined
        if (!row.statuses?.length) row.description = '目标站状态未知'
      }
      return row
    })
    return { rows, total: payload.total }
  }
}

function decodeQuota(payload: unknown) {
  if (
    !isRecord(payload) ||
    payload.success !== true ||
    !isRecord(payload.quota) ||
    !isCount(payload.quota.published) ||
    !isRecord(payload.settings) ||
    !isCount(payload.settings.monthly_limit)
  ) {
    throw new Error('配额响应无效')
  }
  return { value: payload.quota.published, limit: payload.settings.monthly_limit }
}

export function useAutomationDashboard(
  pluginId: string,
  active: Readonly<Ref<boolean>>,
  filters: Readonly<Ref<DashboardCardFilters>>,
  refreshKey: Readonly<Ref<number>>,
) {
  const shown = computed(() =>
    DASHBOARD_AUTOMATION_RINGS.filter(
      ({ id }) => !filters.value.rings || filters.value.rings.includes(id),
    ),
  )

  function ringRequest(id: RingID, query: string, label: string) {
    return useDashboardRead(
      computed(() =>
        active.value && shown.value.some((ring) => ring.id === id) ? taskPath + query : '',
      ),
      refreshKey,
      taskDecoder(id, pluginId),
      sharedReadAge,
      `无法读取${label}任务`,
    )
  }

  const readings = {
    downloading: ringRequest('downloading', 'downloading=1', '下载中'),
    publishing: ringRequest('publishing', 'publish_pending=1&preview=1', '待发布'),
    review: ringRequest('review', 'review=1&preview=1', '待核对'),
  }
  const quota = useDashboardRead(
    computed(() => (active.value ? '/api/automation/settings' : '')),
    refreshKey,
    decodeQuota,
    sharedReadAge,
    '无法读取本月发布额度',
  )

  return computed<DashboardCardData>(() => {
    const indicators = shown.value.map(({ id, label, tone }): DashboardIndicator => {
      const snapshot = readings[id].value
      return {
        id,
        label,
        tone,
        rows: snapshot.data?.rows,
        total: snapshot.data?.total,
        loading: snapshot.loading,
        updatedAt: snapshot.updatedAt,
        error: snapshot.error,
        freshFor: freshness,
        empty: `暂无${label}任务`,
      }
    })
    const preferred = (['review', 'downloading', 'publishing'] as const).find((id) =>
      indicators.some((item) => item.id === id && Boolean(item.total)),
    )
    const errors = indicators.filter((item) => item.error).map((item) => item.label)
    if (quota.value.error) errors.push('本月发布额度')
    return {
      indicators,
      pollAutomatically: true,
      preferredIndicator: preferred,
      busy: quota.value.loading || indicators.some((item) => item.loading),
      metrics: [
        {
          label: '本月发布成功',
          value: quota.value.data?.value ?? null,
          limit: quota.value.data?.limit,
          unit: '个',
        },
      ],
      details: indicators.length ? undefined : { notice: '可在首页布局中选择要显示的任务状态。' },
      partial: errors.length ? `${errors.join('、')}未能更新` : undefined,
    }
  })
}
