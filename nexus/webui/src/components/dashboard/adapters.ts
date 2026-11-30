import { computed, type Ref } from 'vue'
import { useAutomationDashboard } from './automationAdapter'
import { useInventoryDashboard } from './inventoryAdapter'
import { useTjuptFeedDashboard } from './tjuptFeedAdapter'
import type { DashboardCardData, DashboardCardDefinition, DashboardCardFilters } from './types'

interface AdapterContext {
  definition: Readonly<Ref<DashboardCardDefinition>>
  filters: Readonly<Ref<DashboardCardFilters>>
  metrics: Readonly<Ref<Record<string, number | null> | undefined>>
  metricsReadAt: Readonly<Ref<number | undefined>>
  metricsReadError: Readonly<Ref<boolean | undefined>>
  active: Readonly<Ref<boolean>>
  refreshKey: Readonly<Ref<number>>
  pluginId: string
}

type Adapter = (context: AdapterContext) => Readonly<Ref<DashboardCardData>>

const adapters: Record<DashboardCardDefinition['source'], Adapter> = {
  'automation.overview': ({ pluginId, active, filters, refreshKey }) =>
    useAutomationDashboard(pluginId, active, filters, refreshKey),
  'downloader.inventory': ({ active, filters, refreshKey }) =>
    useInventoryDashboard(active, filters, refreshKey),
  'tjupt.feed.overview': ({ active, filters, refreshKey }) =>
    useTjuptFeedDashboard(active, filters, refreshKey),
  'plugin.metrics': ({ definition, metrics, metricsReadAt, metricsReadError }) =>
    computed(() => ({
      metadata: {
        updatedAt: metricsReadAt.value,
        error: metricsReadError.value ? '无法更新指标' : undefined,
        freshFor: 120_000,
      },
      metrics: definition.value.metrics?.map(({ key, label, unit }) => {
        const value = metrics.value?.[key]
        return {
          label,
          unit,
          value: typeof value === 'number' && Number.isFinite(value) ? value : null,
        }
      }),
    })),
}

export function useDashboardCardData(context: AdapterContext) {
  const sources = new Map<DashboardCardDefinition['source'], Readonly<Ref<DashboardCardData>>>()
  for (const [key, adapter] of Object.entries(adapters)) {
    const source = key as DashboardCardDefinition['source']
    sources.set(
      source,
      adapter({
        ...context,
        active: computed(() => context.active.value && context.definition.value.source === source),
      }),
    )
  }
  return computed(
    () =>
      sources.get(context.definition.value.source)?.value ?? {
        details: { notice: '这张卡片的数据源需要更新 StarPT。' },
      },
  )
}
