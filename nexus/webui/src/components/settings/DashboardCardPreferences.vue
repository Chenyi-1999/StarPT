<template>
  <div class="card-fields">
    <label class="card-field">
      <span>宽度</span>
      <select :value="card.width" :disabled="disabled" @change="setWidth">
        <option value="normal">普通</option>
        <option value="wide">整行</option>
      </select>
    </label>

    <fieldset
      v-if="
        definition?.source === 'automation.overview' && allowsDashboardFilter(definition, 'rings')
      "
      :disabled="disabled"
    >
      <legend>状态圆环</legend>
      <label v-for="ring in rings" :key="ring.id" class="card-choice">
        <input
          type="checkbox"
          :checked="selectedRings.includes(ring.id)"
          @change="toggleRing(ring.id, ($event.target as HTMLInputElement).checked)"
        />
        {{ ring.label }}
      </label>
    </fieldset>

    <fieldset
      v-if="
        definition?.source === 'tjupt.feed.overview' &&
        allowsDashboardFilter(definition, 'tjupt_sections')
      "
      :disabled="disabled"
    >
      <legend>显示内容</legend>
      <label v-for="section in tjuptSections" :key="section.id" class="card-choice">
        <input
          type="checkbox"
          :data-tjupt-section="section.id"
          :checked="selectedTjuptSections.includes(section.id)"
          :disabled="
            selectedTjuptSections.length === 1 && selectedTjuptSections.includes(section.id)
          "
          @change="toggleTjuptSection(section.id, ($event.target as HTMLInputElement).checked)"
        />
        {{ section.label }}
      </label>
      <p v-if="selectedTjuptSections.length === 1" class="card-fields__hint">至少保留一项。</p>
    </fieldset>

    <template v-if="availableInventoryFields.length">
      <label v-for="picker in availablePickers" :key="picker.key" class="card-field">
        <span>{{ picker.label }}</span>
        <select
          :value="picker.value"
          :disabled="disabled || picker.disabled"
          @change="setFilter(picker.key, ($event.target as HTMLSelectElement).value)"
        >
          <option
            v-for="option in picker.options"
            :key="option.key"
            :value="option.key"
            :disabled="option.disabled"
          >
            {{ option.label }}
          </option>
        </select>
      </label>
      <p v-if="!enabled" class="card-fields__hint">启用插件后可更新筛选选项。</p>
      <p v-else-if="result.error || downloaders.error" class="card-fields__hint" role="status">
        暂时无法读取筛选选项，已保留当前值。
      </p>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import {
  allowsDashboardFilter,
  DASHBOARD_AUTOMATION_RINGS,
  DASHBOARD_TJUPT_SECTIONS,
  type DashboardCardDefinition,
  type DashboardCardFilters,
  type DashboardTjuptSection,
} from '@/components/dashboard/types'
import { useDashboardInventoryPreferences } from '@/components/dashboard/inventoryAdapter'
import type { HomeCardInstance } from '@/stores/homeLayout'

const props = defineProps<{
  card: HomeCardInstance
  definition?: DashboardCardDefinition
  enabled: boolean
  disabled: boolean
}>()
const emit = defineEmits<{ update: [card: HomeCardInstance] }>()
const filters = computed(() => props.card.filters)
const availableInventoryFields = computed(() =>
  props.definition?.source === 'downloader.inventory'
    ? (['downloader_id', 'category', 'tag', 'tracker', 'status'] as const).filter((key) =>
        allowsDashboardFilter(props.definition!, key),
      )
    : [],
)
const readInventory = computed(() => props.enabled && availableInventoryFields.value.length > 0)
const inventoryFilters = computed(
  () =>
    Object.fromEntries(
      availableInventoryFields.value.map((key) => [key, filters.value[key]]),
    ) as DashboardCardFilters,
)
const { pickers, result, downloaders } = useDashboardInventoryPreferences(
  inventoryFilters,
  readInventory,
  ref(0),
)
const availablePickers = computed(() =>
  pickers.value.filter(({ key }) => availableInventoryFields.value.some((field) => field === key)),
)
const rings = DASHBOARD_AUTOMATION_RINGS
const selectedRings = computed(() => filters.value.rings ?? rings.map(({ id }) => id))
const tjuptSections = DASHBOARD_TJUPT_SECTIONS
const selectedTjuptSections = computed(
  () => filters.value.tjupt_sections ?? tjuptSections.map(({ id }) => id),
)

function setWidth(event: Event) {
  const width = (event.target as HTMLSelectElement).value === 'wide' ? 'wide' : 'normal'
  emit('update', { ...props.card, width })
}

function toggleRing(id: string, checked: boolean) {
  const current = selectedRings.value
  const next = checked ? [...current, id] : current.filter((ring) => ring !== id)
  emit('update', { ...props.card, filters: { ...filters.value, rings: next } })
}

function toggleTjuptSection(id: DashboardTjuptSection, checked: boolean) {
  const selected = selectedTjuptSections.value
  const next = checked ? [...selected, id] : selected.filter((section) => section !== id)
  if (next.length === 0) return
  emit('update', { ...props.card, filters: { ...filters.value, tjupt_sections: next } })
}

function setFilter(key: keyof DashboardCardFilters, value: string) {
  const next = { ...filters.value, [key]: value }
  if (key === 'downloader_id') {
    delete next.category
    delete next.tag
    delete next.tracker
    delete next.status
  }
  emit('update', { ...props.card, filters: next })
}
</script>

<style scoped>
.card-fields {
  display: flex;
  flex-wrap: wrap;
  align-items: end;
  gap: 10px 16px;
  padding: 10px 0;
}

.card-field {
  display: grid;
  gap: 5px;
  min-width: min(100%, 118px);
  max-width: 100%;
  font-size: 12px;
}

.card-field select {
  min-width: 0;
  min-height: 34px;
  padding-inline: 8px;
  border: 1px solid var(--star-border);
  border-radius: 7px;
  color: var(--el-text-color-primary);
  background: var(--star-surface-muted);
}

.card-fields fieldset {
  display: flex;
  flex-wrap: wrap;
  gap: 6px 10px;
  min-width: 0;
  margin: 0;
  padding: 0;
  border: 0;
}

.card-fields legend {
  margin-bottom: 4px;
  font-size: 12px;
}

.card-choice {
  display: inline-flex;
  gap: 4px;
  align-items: center;
  min-height: 34px;
  color: var(--el-text-color-primary);
  font-size: 13px;
}

.card-choice input {
  accent-color: var(--star-accent);
}
.card-field select:focus-visible,
.card-choice input:focus-visible {
  outline: 2px solid var(--star-accent);
  outline-offset: 2px;
}

.card-fields__hint {
  width: 100%;
  margin: 0;
  font-size: 12px;
}
</style>
