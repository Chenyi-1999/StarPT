import type { RouteLocationRaw } from 'vue-router'

export type DashboardCardSource =
  | 'automation.overview'
  | 'downloader.inventory'
  | 'plugin.metrics'
  | 'tjupt.feed.overview'
export type DashboardCardWidth = 'normal' | 'wide'
export type DashboardCardTarget = 'plugin' | 'task-history' | 'sites' | 'downloaders'

export interface DashboardCardDefinition {
  id: string
  version: number
  title: string
  source: DashboardCardSource
  width: DashboardCardWidth
  description?: string
  filters?: (keyof DashboardCardFilters)[]
  target?: DashboardCardTarget
  metrics?: { key: string; label: string; unit?: string }[]
}

export interface DashboardPlugin {
  id: string
  name: string
  version: string
  enabled: boolean
  dashboard_cards: DashboardCardDefinition[]
}

export interface DashboardCatalog {
  items: DashboardPlugin[]
  metrics: Record<string, number | null>
}

export interface DashboardCardFilters {
  rings?: string[]
  tjupt_sections?: DashboardTjuptSection[]
  downloader_id?: string
  category?: string
  tag?: string
  tracker?: string
  status?: string
}

const sourceFilters: Record<DashboardCardSource, readonly (keyof DashboardCardFilters)[]> = {
  'automation.overview': ['rings'],
  'downloader.inventory': ['downloader_id', 'category', 'tag', 'tracker', 'status'],
  'plugin.metrics': [],
  'tjupt.feed.overview': ['tjupt_sections'],
}

export function allowsDashboardFilter(
  definition: DashboardCardDefinition,
  key: keyof DashboardCardFilters,
) {
  return (
    Boolean(sourceFilters[definition.source]?.includes(key)) &&
    (definition.filters === undefined || definition.filters.includes(key))
  )
}

export const DASHBOARD_AUTOMATION_RINGS = [
  { id: 'downloading', label: '下载中', tone: 'accent' },
  { id: 'publishing', label: '待发布', tone: 'info' },
  { id: 'review', label: '待核对', tone: 'warning' },
] as const

export const DASHBOARD_TJUPT_SECTIONS = [
  { id: 'managed', label: '在管种子' },
  { id: 'capacity', label: '容量占用' },
  { id: 'pending', label: '操作待确认' },
  { id: 'recent', label: '最近运行' },
] as const

export type DashboardTjuptSection = (typeof DASHBOARD_TJUPT_SECTIONS)[number]['id']

export const DASHBOARD_INVENTORY_FILTERS = [
  { id: 'category', label: '分类' },
  { id: 'tag', label: '标签' },
  { id: 'tracker', label: 'Tracker' },
  { id: 'status', label: '种子状态' },
] as const

export type DashboardTone =
  | 'neutral'
  | 'accent'
  | 'info'
  | 'success'
  | 'warning'
  | 'danger'
  | 'unknown'

export interface DashboardMetric {
  label: string
  value: number | null
  limit?: number
  unit?: string
}

export interface DashboardRow {
  id: string
  title: string
  hint?: string
  description?: string
  progress?: number | null
  statuses?: { id: string; name: string; label: string; tone: DashboardTone; status?: string }[]
  detail?: { to: RouteLocationRaw; label: string }
}

export interface DashboardDetails {
  rows?: DashboardRow[]
  loading?: boolean
  notice?: string
  error?: string
  total?: number
  empty?: string
  updatedAt?: number
  freshFor?: number
}

export interface DashboardIndicator extends DashboardDetails {
  id: string
  label: string
  tone: DashboardTone
}

type DashboardPickerKey = keyof Omit<DashboardCardFilters, 'rings' | 'tjupt_sections'>

export interface DashboardPicker {
  key: DashboardPickerKey
  primary?: boolean
  clears?: DashboardPickerKey[]
  label: string
  value: string
  disabled?: boolean
  options: { key: string; label: string; disabled?: boolean }[]
}

export interface DashboardCardData {
  indicators?: DashboardIndicator[]
  preferredIndicator?: string
  metrics?: DashboardMetric[]
  details?: DashboardDetails
  pickers?: DashboardPicker[]
  busy?: boolean
  partial?: string
  pollAutomatically?: boolean
  metadata?: DashboardDetails
}
