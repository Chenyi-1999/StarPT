<script setup lang="ts">
import { ArrowRight } from '@element-plus/icons-vue'
import {
  computed,
  nextTick,
  onBeforeUnmount,
  onMounted,
  ref,
  shallowRef,
  toRef,
  useId,
  watch,
} from 'vue'
import DashboardCardDetails from './DashboardCardDetails.vue'
import { useDashboardCardData } from './adapters'
import {
  allowsDashboardFilter,
  type DashboardCardDefinition,
  type DashboardCardFilters,
  type DashboardPicker,
} from './types'

const props = defineProps<{
  definition: DashboardCardDefinition
  pluginId: string
  instanceId: string
  filters: DashboardCardFilters
  metrics?: Record<string, number | null>
  metricsReadAt?: number
  metricsReadError?: boolean
  refreshKey?: number
}>()

const emit = defineEmits<{
  'update:filters': [filters: DashboardCardFilters]
}>()

const headingId = useId()
const detailsId = useId()
const metadataId = useId()
const localFilters = shallowRef<DashboardCardFilters>(props.filters)
const selected = ref('')
const now = ref(Date.now())
const localRefreshKey = ref(0)
let timer: number | undefined

watch(
  () => props.filters,
  (value) => {
    localFilters.value = value
  },
  { deep: true },
)
watch(
  () => props.refreshKey,
  () => {
    localRefreshKey.value++
  },
)

const sourceFilters = computed(
  () =>
    Object.fromEntries(
      Object.entries(localFilters.value).filter(([key]) =>
        allowsDashboardFilter(props.definition, key as keyof DashboardCardFilters),
      ),
    ) as DashboardCardFilters,
)

const targets = {
  'task-history': { name: 'publish-logs', label: '查看任务记录' },
  sites: { name: 'sites', label: '查看做种检索' },
  downloaders: { name: 'settings-downloader', label: '查看下载器设置' },
}
const headerLink = computed(() => {
  const target = props.definition.target
  if (target && target !== 'plugin' && Object.prototype.hasOwnProperty.call(targets, target)) {
    const { name, label } = targets[target]
    return { to: { name }, label }
  }
  return { to: { name: 'plugins', query: { plugin: props.pluginId } }, label: '打开插件' }
})

const model = useDashboardCardData({
  definition: toRef(props, 'definition'),
  filters: sourceFilters,
  metrics: toRef(props, 'metrics'),
  metricsReadAt: toRef(props, 'metricsReadAt'),
  metricsReadError: toRef(props, 'metricsReadError'),
  active: ref(true),
  refreshKey: localRefreshKey,
  pluginId: props.pluginId,
})

const selectedIndicator = computed(() => {
  const options = model.value.indicators ?? []
  return (
    options.find(({ id }) => id === selected.value) ??
    options.find(({ id }) => id === model.value.preferredIndicator) ??
    options[0]
  )
})

const details = computed(() => selectedIndicator.value ?? model.value.details)
const availablePickers = computed(
  () =>
    model.value.pickers?.filter(({ key }) => allowsDashboardFilter(props.definition, key)) ?? [],
)
const primaryPicker = computed(() => availablePickers.value.find(({ primary }) => primary))
const extraFilters = computed(() => availablePickers.value.filter(({ primary }) => !primary))
const activeFilters = computed(
  () => extraFilters.value.filter(({ value }) => Boolean(value)).length,
)
const detailsComponent = ref<InstanceType<typeof DashboardCardDetails>>()
const format = new Intl.NumberFormat('zh-CN')

async function selectRing(id: string) {
  selected.value = id
  await nextTick()
  const region = detailsComponent.value?.$el.querySelector('[role="region"]') as
    | HTMLElement
    | null
    | undefined
  if (region) region.scrollTop = 0
}

function selectFilter(picker: DashboardPicker, event: Event) {
  const value = (event.target as HTMLSelectElement).value
  const next = { ...sourceFilters.value, [picker.key]: value }
  for (const key of picker.clears ?? []) delete next[key]
  localFilters.value = next
  emit('update:filters', next)
}

onMounted(() => {
  timer = window.setInterval(() => {
    now.value = Date.now()
    if (model.value.pollAutomatically && document.visibilityState === 'visible') {
      localRefreshKey.value++
    }
  }, 30_000)
})
onBeforeUnmount(() => window.clearInterval(timer))
</script>

<template>
  <section
    class="dashboard-plugin-card"
    :data-dashboard-instance="instanceId"
    :data-dashboard-source="definition.source"
    :aria-labelledby="headingId"
    :aria-busy="Boolean(model.busy)"
  >
    <div class="dashboard-card__heading">
      <div>
        <h2 :id="headingId">{{ definition.title }}</h2>
        <p v-if="definition.description">{{ definition.description }}</p>
      </div>
      <RouterLink :to="headerLink.to" class="dashboard-card__link">
        {{ headerLink.label }} <ArrowRight aria-hidden="true" />
      </RouterLink>
    </div>

    <div v-if="primaryPicker || extraFilters.length" class="dashboard-card__filters">
      <label v-if="primaryPicker" class="dashboard-card__field">
        <span>{{ primaryPicker.label }}</span>
        <select
          :value="primaryPicker.value"
          :disabled="primaryPicker.disabled"
          @change="selectFilter(primaryPicker, $event)"
        >
          <option
            v-for="option in primaryPicker.options"
            :key="option.key"
            :value="option.key"
            :disabled="option.disabled"
          >
            {{ option.label }}
          </option>
        </select>
      </label>
      <details v-if="extraFilters.length" class="dashboard-card__filter-list">
        <summary>{{ activeFilters ? `筛选 · 已选 ${activeFilters} 项` : '筛选' }}</summary>
        <div class="dashboard-card__filter-options">
          <label v-for="filter in extraFilters" :key="filter.key" class="dashboard-card__field">
            <span>{{ filter.label }}</span>
            <select
              :value="filter.value"
              :disabled="filter.disabled"
              @change="selectFilter(filter, $event)"
            >
              <option
                v-for="option in filter.options"
                :key="option.key"
                :value="option.key"
                :disabled="option.disabled"
              >
                {{ option.label }}
              </option>
            </select>
          </label>
        </div>
      </details>
    </div>

    <p v-if="model.partial" class="dashboard-card__partial" role="status">{{ model.partial }}</p>
    <div class="dashboard-card__content" :class="{ 'has-details': Boolean(details) }">
      <div
        v-if="model.metrics?.length || model.indicators?.length"
        class="dashboard-card__overview"
      >
        <div
          v-if="model.indicators?.length"
          role="group"
          aria-label="按状态查看"
          class="dashboard-card__indicators"
          :style="{ '--ring-count': model.indicators.length }"
        >
          <button
            v-for="ring in model.indicators"
            :key="ring.id"
            type="button"
            class="dashboard-card__indicator"
            :data-tone="ring.tone"
            :data-section="ring.id"
            :aria-controls="detailsId"
            :aria-pressed="ring.id === selectedIndicator?.id"
            :aria-label="
              ring.label + ' ' + (ring.total === undefined ? '未知' : format.format(ring.total))
            "
            @click="selectRing(ring.id)"
          >
            <span class="dashboard-card__ring" :class="{ 'is-unknown': ring.total === undefined }">
              {{ ring.total === undefined ? '—' : format.format(ring.total) }}
            </span>
            <span>{{ ring.label }}</span>
          </button>
        </div>
        <dl v-if="model.metrics?.length" class="dashboard-card__metrics">
          <div v-for="metric in model.metrics" :key="metric.label" class="dashboard-card__metric">
            <dt>{{ metric.label }}</dt>
            <dd>
              <template v-if="metric.value !== null">
                <strong>{{ format.format(metric.value) }}</strong
                ><span v-if="metric.limit !== undefined"> / {{ format.format(metric.limit) }}</span>
                <span v-if="metric.unit"> {{ metric.unit }}</span>
              </template>
              <span v-else aria-label="未知">—</span>
            </dd>
            <progress
              v-if="metric.value !== null && metric.limit && metric.limit > 0"
              :value="Math.min(metric.value, metric.limit)"
              :max="metric.limit"
              :aria-label="metric.label + '额度'"
            />
          </div>
        </dl>
      </div>
      <DashboardCardDetails
        v-if="details"
        :id="detailsId"
        ref="detailsComponent"
        :label="selectedIndicator?.label ?? definition.title + '明细'"
        :data="details"
        :now="now"
        class="dashboard-card__detail-pane"
      />
    </div>
    <DashboardCardDetails
      v-if="model.metadata?.updatedAt || model.metadata?.error"
      :id="metadataId"
      :label="definition.title + '数据更新状态'"
      :data="model.metadata"
      :now="now"
    />
  </section>
</template>

<style scoped>
.dashboard-plugin-card {
  container: dashboard-card / inline-size;
  min-inline-size: 0;
  padding: clamp(14px, 2vw, 20px);
  border: 1px solid var(--star-data-border);
  border-radius: 14px;
  background: var(--star-data-panel);
  color: var(--star-data-ink);
}

.dashboard-card__heading {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 4px 12px;
  margin-block-end: 8px;
}

.dashboard-card__heading > div {
  min-inline-size: 0;
  flex: 1;
}

.dashboard-card__heading h2 {
  margin: 0;
  font-size: 16px;
  font-weight: 650;
  overflow-wrap: anywhere;
}

.dashboard-card__heading p {
  margin: 4px 0 0;
  color: var(--star-data-muted);
  font-size: 13px;
}

.dashboard-card__link {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-block-size: 30px;
  color: var(--star-data-accent);
  font-size: 13px;
  text-decoration: none;
}

.dashboard-card__link:hover {
  text-decoration: underline;
}

.dashboard-card__link svg {
  inline-size: 13px;
  block-size: 13px;
}

.dashboard-card__content {
  display: grid;
  align-items: start;
  gap: 9px;
  min-inline-size: 0;
}

.dashboard-card__overview {
  display: grid;
  gap: 8px;
  min-inline-size: 0;
}

.dashboard-card__overview + .dashboard-card__detail-pane {
  padding-block-start: 8px;
  border-block-start: 1px solid var(--star-data-border);
}

.dashboard-card__indicators {
  display: grid;
  grid-template-columns: repeat(var(--ring-count, 3), minmax(0, 1fr));
  gap: 4px;
}

.dashboard-card__indicator {
  --ring-color: var(--star-data-accent);
  display: grid;
  justify-items: center;
  gap: 5px;
  min-inline-size: 0;
  padding: 6px 2px;
  border: 1px solid transparent;
  border-radius: 9px;
  background: transparent;
  color: var(--star-data-muted);
  font: inherit;
  font-size: 13px;
  cursor: pointer;
}

.dashboard-card__indicator[data-tone='info'] {
  --ring-color: var(--star-data-blue);
}

.dashboard-card__indicator[data-tone='warning'] {
  --ring-color: var(--star-data-warning, #f3bd60);
}

.dashboard-card__indicator:hover,
.dashboard-card__indicator[aria-pressed='true'] {
  background: var(--star-data-panel-raised);
  color: var(--star-data-ink);
}

.dashboard-card__indicator[aria-pressed='true'] {
  border-color: var(--star-data-border);
  font-weight: 650;
}

.dashboard-card__ring {
  display: grid;
  place-items: center;
  inline-size: min(100%, 4.25rem);
  aspect-ratio: 1;
  border: 2px solid var(--ring-color);
  border-radius: 50%;
  color: var(--star-data-ink);
  font-size: clamp(15px, 4.8cqi, 21px);
  font-weight: 700;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.dashboard-card__ring.is-unknown {
  border-style: dashed;
  color: var(--star-data-muted);
}

.dashboard-card__metrics {
  display: grid;
  gap: 5px;
  margin: 0;
}

.dashboard-card__metric {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 3px 10px;
  min-inline-size: 0;
  padding: 5px 8px;
  border: 1px solid var(--star-data-border);
  border-radius: 7px;
  font-size: 13px;
}

.dashboard-card__metric dt,
.dashboard-card__metric dd span {
  color: var(--star-data-muted);
}

.dashboard-card__metric dd {
  margin: 0 0 0 auto;
  color: var(--star-data-ink);
  font-variant-numeric: tabular-nums;
}

.dashboard-card__metric progress {
  flex-basis: 100%;
  block-size: 5px;
  accent-color: var(--star-data-accent);
}

.dashboard-card__partial {
  margin: 0 0 7px;
  color: var(--star-data-warning, #f3bd60);
  font-size: 13px;
}

.dashboard-card__filters {
  display: grid;
  grid-template-columns: 1fr;
  gap: 6px;
  margin-block-end: 8px;
}

.dashboard-card__field {
  display: flex;
  align-items: center;
  gap: 7px;
  min-inline-size: 0;
  color: var(--star-data-muted);
  font-size: 13px;
}

.dashboard-card__field span {
  min-inline-size: 3.4rem;
  flex-shrink: 0;
}

.dashboard-card__field select {
  inline-size: 100%;
  min-inline-size: 0;
  min-block-size: 34px;
  padding-inline: 6px;
  border: 1px solid var(--star-data-border);
  border-radius: 6px;
  background: var(--star-data-panel);
  color: var(--star-data-ink);
  font: inherit;
}

.dashboard-card__filter-list {
  border: 1px solid var(--star-data-border);
  border-radius: 8px;
}

.dashboard-card__filter-list summary {
  min-block-size: 32px;
  padding: 6px 8px;
  color: var(--star-data-ink);
  font-size: 13px;
  cursor: pointer;
}

.dashboard-card__filter-options {
  display: grid;
  gap: 6px;
  padding: 0 8px 8px;
}

.dashboard-card__link:focus-visible,
.dashboard-card__indicator:focus-visible,
.dashboard-card__field select:focus-visible,
.dashboard-card__filter-list summary:focus-visible {
  outline: 2px solid var(--star-data-accent);
  outline-offset: -1px;
}

@container dashboard-card (min-width: 655px) {
  .dashboard-card__content.has-details {
    grid-template-columns: minmax(215px, 2fr) minmax(0, 3fr);
    gap: 14px;
  }

  .dashboard-card__overview + .dashboard-card__detail-pane {
    padding-block-start: 0;
    padding-inline-start: 13px;
    border-block-start: 0;
    border-inline-start: 1px solid var(--star-data-border);
  }

  .dashboard-card__detail-pane:only-child {
    grid-column: 1 / -1;
  }

  .dashboard-card__filter-options {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
</style>
