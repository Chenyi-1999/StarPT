import axios from 'axios'
import { defineStore } from 'pinia'
import { computed, ref, shallowRef } from 'vue'
import type { DashboardLayout } from './dashboardLayout'
import type {
  DashboardCardDefinition,
  DashboardCardFilters,
  DashboardCatalog,
  DashboardPlugin,
} from '@/components/dashboard/types'

export const HOME_PANEL_LABELS: Readonly<Record<string, string>> = {
  tasks: '任务卡',
  speed: '实时速度',
  traffic: '流量趋势',
  downloaders: '下载器',
}

export interface HomeCardInstance {
  id: string
  plugin_id: string
  card_id: string
  width: 'normal' | 'wide'
  filters: DashboardCardFilters
}

export interface HomeLayout extends DashboardLayout<string> {
  cards: HomeCardInstance[]
}

const layoutURL = '/api/ui_settings/home_layout'
const catalogURL = '/api/plugins/dashboard'
const builtinOrder = Object.keys(HOME_PANEL_LABELS)
const originalAutomation: HomeCardInstance = {
  id: 'automation',
  plugin_id: 'automation',
  card_id: 'overview',
  width: 'normal',
  filters: {},
}

export function newHomeCard(
  plugin: DashboardPlugin,
  card: DashboardCardDefinition,
): HomeCardInstance {
  const id = Array.from(globalThis.crypto.getRandomValues(new Uint8Array(12)), (part) =>
    part.toString(16).padStart(2, '0'),
  ).join('')
  return { id: 'pc-' + id, plugin_id: plugin.id, card_id: card.id, width: card.width, filters: {} }
}

function normalizeLayout(data: Partial<HomeLayout> = {}): HomeLayout {
  const cards = (Array.isArray(data.cards) ? data.cards : []).map((card) => ({
    ...card,
    filters: card.filters ?? {},
  }))
  if (!cards.some(({ id }) => id === 'automation')) cards.unshift(originalAutomation)
  const defaults = [...builtinOrder, ...cards.map(({ id }) => id)]
  const known = new Set(defaults)
  const order = Array.isArray(data.order) ? data.order.filter((id) => known.has(id)) : []
  const hidden = Array.isArray(data.hidden) ? data.hidden.filter((id) => known.has(id)) : []
  if (!order.includes('automation')) hidden.push('automation')
  return {
    columns: data.columns === 1 ? 1 : 2,
    order: Array.from(new Set([...order, ...defaults])),
    hidden: Array.from(new Set(hidden)),
    cards,
  }
}

export const useHomeLayoutStore = defineStore('homeLayout', () => {
  const layout = shallowRef(normalizeLayout())
  const catalog = shallowRef<DashboardCatalog>({ items: [], metrics: {} })
  const catalogError = ref(false)
  const catalogReadAt = ref<number>()

  const columns = computed(() => layout.value.columns)
  const order = computed(() => layout.value.order)
  const hidden = computed(() => layout.value.hidden)
  const cards = computed(() => layout.value.cards)
  const visibleOrder = computed(() => order.value.filter((id) => !hidden.value.includes(id)))
  const plugins = computed(() => new Map(catalog.value.items.map((plugin) => [plugin.id, plugin])))
  const definitions = computed(() => {
    const registry = new Map<string, DashboardCardDefinition>()
    for (const plugin of catalog.value.items) {
      for (const card of plugin.dashboard_cards) registry.set(plugin.id + '/' + card.id, card)
    }
    return registry
  })

  let layoutRequest: Promise<void> | undefined
  let catalogRequest: Promise<void> | undefined
  let loaded = false
  let saveRevision = 0

  function load(force = false): Promise<void> {
    if (layoutRequest) return layoutRequest
    if (!force && loaded) return Promise.resolve()
    const revision = saveRevision
    layoutRequest = axios
      .get<HomeLayout>(layoutURL, { timeout: 10_000 })
      .then(({ data }) => {
        if (revision === saveRevision) {
          layout.value = normalizeLayout(data)
          loaded = true
        }
      })
      .finally(() => {
        layoutRequest = undefined
      })
    return layoutRequest
  }

  function loadCatalog(): Promise<void> {
    if (catalogRequest) return catalogRequest
    catalogRequest = axios
      .get<DashboardCatalog>(catalogURL, { timeout: 10_000 })
      .then(({ data }) => {
        if (!Array.isArray(data?.items) || !data.metrics) throw new Error('卡片目录格式错误')
        catalog.value = data
        catalogReadAt.value = Date.now()
        catalogError.value = false
      })
      .catch(() => {
        catalogError.value = true
      })
      .finally(() => {
        catalogRequest = undefined
      })
    return catalogRequest
  }

  async function save(draft: DashboardLayout<string> & { cards?: HomeCardInstance[] }) {
    const next = normalizeLayout({ ...draft, cards: draft.cards ?? cards.value })
    const { data } = await axios.post<{ success?: boolean; message?: string }>(layoutURL, next)
    if (data?.success !== true) throw new Error(data?.message || '布局保存失败')
    saveRevision++
    layout.value = next
    loaded = true
  }

  function lookup(card: HomeCardInstance) {
    return definitions.value.get(card.plugin_id + '/' + card.card_id)
  }

  return {
    columns,
    order,
    hidden,
    cards,
    visibleOrder,
    catalog,
    catalogError,
    catalogReadAt,
    plugins,
    load,
    loadCatalog,
    save,
    lookup,
  }
})
