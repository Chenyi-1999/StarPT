<!--
From Uiverse.io by elijahgummer - https://uiverse.io/elijahgummer/friendly-wombat-2
MIT License, Copyright (c) Farrel Putra - https://x.com/farrelput/status/1788771619344920729

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.
-->
<template>
  <section
    class="settings-card glass-card glass-rounded glass-transparent-header glass-transparent-body layout-panel"
    :aria-labelledby="`${layoutId}-title`"
  >
    <header class="card-header">
      <div class="header-content">
        <el-icon class="header-icon"><Grid /></el-icon>
        <h2 :id="`${layoutId}-title`">{{ title }}</h2>
      </div>
      <el-button
        type="primary"
        :loading="saving"
        :disabled="loading || Boolean(loadError) || !dirty"
        @click="saveLayout"
      >
        保存布局
      </el-button>
    </header>

    <div class="card-content" :aria-busy="loading || saving">
      <p v-if="loading" class="layout-notice" role="status">正在读取布局设置…</p>
      <div v-else-if="loadError" class="layout-notice layout-notice--error" role="alert">
        <span>{{ loadError }}</span>
        <el-button link type="primary" :loading="loading" @click="loadLayout">重试</el-button>
      </div>
      <template v-else>
        <div class="layout-columns">
          <div class="layout-field">
            <span class="layout-label" :id="`${layoutId}-columns-label`">电脑端列数</span>
            <el-radio-group
              v-model="draftColumns"
              :aria-labelledby="`${layoutId}-columns-label`"
              :disabled="saving"
            >
              <el-radio-button :value="1">一列</el-radio-button>
              <el-radio-button :value="2">两列</el-radio-button>
            </el-radio-group>
          </div>
          <p class="layout-help">{{ description }}</p>
        </div>

        <p v-if="saveError" class="layout-feedback layout-feedback--error" role="alert">
          {{ saveError }}
        </p>
        <p v-else-if="savedMessage" class="layout-feedback" role="status">{{ savedMessage }}</p>

        <p
          v-if="pluginCards && home.catalogError"
          class="layout-notice layout-notice--error"
          role="alert"
        >
          暂时无法读取插件任务卡
          <el-button link type="primary" @click="home.loadCatalog()">重试</el-button>
        </p>
        <details v-if="pluginCards" class="card-library">
          <summary>插件任务卡库</summary>
          <label class="card-library__search">
            <span>搜索卡片</span>
            <el-input v-model="search" placeholder="按插件或卡片名搜索" clearable />
          </label>
          <p v-if="!home.catalogError && home.catalogReadAt && !library.length" class="layout-help">
            没有匹配的卡片。
          </p>
          <section v-for="plugin in library" :key="plugin.id" class="card-library__group">
            <h3>{{ plugin.name }} <span v-if="!plugin.enabled">已停用</span></h3>
            <ul>
              <li v-for="card in plugin.dashboard_cards" :key="card.id">
                <div>
                  <strong>{{ card.title }}</strong>
                  <p v-if="card.description">{{ card.description }}</p>
                </div>
                <el-button
                  :disabled="saving || cardLimitReached"
                  :aria-label="'添加' + card.title"
                  @click="addCard(plugin, card)"
                  >添加</el-button
                >
              </li>
            </ul>
          </section>
        </details>

        <ol class="panel-order" :aria-label="`${title}模块顺序`">
          <li
            v-for="(panel, index) in draftOrder"
            :key="panel"
            class="panel-order__row"
            :class="{ 'panel-order__row--plugin': pluginCards && cardById.has(panel) }"
          >
            <span class="panel-order__rank" aria-hidden="true">{{ index + 1 }}</span>
            <div class="panel-order__heading">
              <label class="panel-order__toggle" :class="{ 'layout-visibility': pluginCards }">
                <input
                  :id="panelControlId(panel)"
                  type="checkbox"
                  :checked="!draftHidden.includes(panel)"
                  :disabled="saving"
                  :aria-label="`显示${panelLabel(panel)}`"
                  @change="setPanelVisibility(panel, ($event.target as HTMLInputElement).checked)"
                />
                <span v-if="pluginCards" class="layout-visibility__indicator" aria-hidden="true" />
                <span class="panel-order__name" :title="panelLabel(panel)">{{
                  panelLabel(panel)
                }}</span>
              </label>
              <button
                v-if="pluginCards && cardById.has(panel)"
                class="card-preferences-toggle"
                type="button"
                :aria-label="`卡片设置：${panelLabel(panel)}`"
                :aria-expanded="openPreferences.includes(panel)"
                :aria-controls="preferencesControlId(panel)"
                @click="togglePreferences(panel)"
              >
                <el-icon aria-hidden="true"><CaretRight /></el-icon>
                卡片设置
              </button>
            </div>
            <span v-if="draftHidden.includes(panel)" class="panel-order__priority">已隐藏</span>
            <span v-else-if="panel === firstVisible" class="panel-order__priority">最高优先级</span>
            <div class="panel-order__actions" :aria-label="`${panelLabel(panel)}排序`">
              <el-button
                :icon="ArrowUp"
                :aria-label="`上移${panelLabel(panel)}`"
                :disabled="saving || index === 0"
                @click="movePanel(index, -1)"
              />
              <el-button
                :icon="ArrowDown"
                :aria-label="`下移${panelLabel(panel)}`"
                :disabled="saving || index === draftOrder.length - 1"
                @click="movePanel(index, 1)"
              />
            </div>
            <div
              v-if="pluginCards && cardById.has(panel)"
              v-show="openPreferences.includes(panel)"
              :id="preferencesControlId(panel)"
              class="card-preferences"
            >
              <DashboardCardPreferences
                v-if="openPreferences.includes(panel)"
                :card="cardById.get(panel)!"
                :definition="home.lookup(cardById.get(panel)!)"
                :disabled="saving"
                :enabled="home.plugins.get(cardById.get(panel)!.plugin_id)?.enabled === true"
                @update="updateCard"
              />
            </div>
          </li>
          <li
            v-for="{ plugin, definition } in availableCards"
            :key="plugin.id + '/' + definition.id"
            class="panel-order__row panel-order__row--available"
          >
            <label class="panel-order__toggle layout-visibility">
              <input
                type="checkbox"
                :checked="false"
                :disabled="saving || cardLimitReached"
                :aria-label="`显示${definition.title}`"
                @change="enableAvailableCard(plugin, definition)"
              />
              <span class="layout-visibility__indicator" aria-hidden="true" />
              <span class="panel-order__name">{{ definition.title }}</span>
            </label>
            <span class="panel-order__priority">已隐藏</span>
          </li>
        </ol>
        <p v-if="availableCards.length && cardLimitReached" class="layout-help">
          首页最多保存 {{ cardLimit }} 张插件任务卡。
        </p>
        <p v-if="dirty" class="layout-help layout-help--pending">有未保存的布局更改。</p>
      </template>
    </div>
  </section>
</template>

<script setup lang="ts" generic="PanelID extends string">
import { ArrowDown, ArrowUp, CaretRight, Grid } from '@element-plus/icons-vue'
import { computed, nextTick, onMounted, ref, shallowRef } from 'vue'
import type { DashboardLayout } from '@/stores/dashboardLayout'
import { newHomeCard, useHomeLayoutStore, type HomeCardInstance } from '@/stores/homeLayout'
import type { DashboardCardDefinition, DashboardPlugin } from '@/components/dashboard/types'
import DashboardCardPreferences from './DashboardCardPreferences.vue'

const props = defineProps<{
  layoutId: string
  title: string
  description: string
  labels: Readonly<Record<PanelID, string>>
  pluginCards?: boolean
  store: {
    columns: 1 | 2
    order: PanelID[]
    hidden: PanelID[]
    load(force?: boolean): Promise<void>
    save(draft: DashboardLayout<PanelID> & { cards?: HomeCardInstance[] }): Promise<void>
  }
}>()
const emit = defineEmits<{ ready: [] }>()

const home = useHomeLayoutStore()
const search = ref('')
const openPreferences = shallowRef<PanelID[]>([])
const draftCards = shallowRef<HomeCardInstance[]>([])
const savedCards = shallowRef<HomeCardInstance[]>([])
const cardById = computed(() => new Map(draftCards.value.map((card) => [card.id, card])))
const cardLimit = 40
const cardLimitReached = computed(() => draftCards.value.length >= cardLimit)
const availableCards = computed(() => {
  if (!props.pluginCards) return []
  const inLayout = new Set(draftCards.value.map((card) => card.plugin_id + '/' + card.card_id))
  return home.catalog.items.flatMap((plugin) =>
    plugin.dashboard_cards
      .filter((definition) => !inLayout.has(plugin.id + '/' + definition.id))
      .map((definition) => ({ plugin, definition })),
  )
})
const library = computed(() => {
  const query = search.value.trim().toLocaleLowerCase()
  return home.catalog.items
    .map((plugin) => ({
      ...plugin,
      dashboard_cards: plugin.dashboard_cards.filter((card) =>
        [plugin.name, plugin.id, card.title, card.description ?? ''].some((text) =>
          text.toLocaleLowerCase().includes(query),
        ),
      ),
    }))
    .filter((plugin) => plugin.dashboard_cards.length)
})

function panelLabel(panel: PanelID) {
  const card = cardById.value.get(panel)
  if (!card) return props.labels[panel] ?? panel
  const definition = home.lookup(card)
  const title =
    definition?.title ??
    home.plugins.get(card.plugin_id)?.name ??
    (card.id === 'automation' ? '自动转种' : card.plugin_id + ' / ' + card.card_id)
  const siblings = draftCards.value.filter(
    (item) => item.plugin_id === card.plugin_id && item.card_id === card.card_id,
  )
  return siblings.length > 1 ? title + ' · ' + (siblings.indexOf(card) + 1) : title
}

const draftColumns = ref<1 | 2>(2)
const draftOrder = shallowRef<PanelID[]>([])
const draftHidden = shallowRef<PanelID[]>([])
const saved = shallowRef<DashboardLayout<PanelID>>({ columns: 2, order: [], hidden: [] })
const loading = ref(true)
const saving = ref(false)
const loadError = ref('')
const saveError = ref('')
const savedMessage = ref('')

const dirty = computed(
  () =>
    draftColumns.value !== saved.value.columns ||
    draftOrder.value.length !== saved.value.order.length ||
    (props.pluginCards && JSON.stringify(draftCards.value) !== JSON.stringify(savedCards.value)) ||
    draftOrder.value.some((panel, index) => panel !== saved.value.order[index]) ||
    draftHidden.value.length !== saved.value.hidden.length ||
    draftHidden.value.some((panel) => !saved.value.hidden.includes(panel)),
)
const firstVisible = computed(() =>
  draftOrder.value.find((panel) => !draftHidden.value.includes(panel)),
)

function syncFromStore() {
  if (props.pluginCards) {
    savedCards.value = [...home.cards]
    draftCards.value = [...savedCards.value]
  }
  saved.value = {
    columns: props.store.columns,
    order: [...props.store.order],
    hidden: [...props.store.hidden],
  }
  draftColumns.value = saved.value.columns
  draftOrder.value = [...saved.value.order]
  draftHidden.value = [...saved.value.hidden]
}

function clearSaveFeedback() {
  saveError.value = ''
  savedMessage.value = ''
}

async function loadLayout() {
  loading.value = true
  loadError.value = ''
  clearSaveFeedback()
  if (props.pluginCards) void home.loadCatalog()
  try {
    await props.store.load(true)
    syncFromStore()
  } catch (error) {
    loadError.value =
      error instanceof Error ? `布局设置读取失败：${error.message}` : '布局设置读取失败，请重试。'
  } finally {
    loading.value = false
  }
  await nextTick()
  emit('ready')
}

function movePanel(index: number, direction: -1 | 1) {
  const target = index + direction
  if (target < 0 || target >= draftOrder.value.length || saving.value) return
  const next = [...draftOrder.value]
  ;[next[index], next[target]] = [next[target], next[index]]
  draftOrder.value = next
  clearSaveFeedback()
}

function setPanelVisibility(panel: PanelID, visible: boolean) {
  draftHidden.value = visible
    ? draftHidden.value.filter((id) => id !== panel)
    : [...draftHidden.value, panel]
  clearSaveFeedback()
}

function panelControlId(panel: PanelID) {
  return props.layoutId + '-visible-' + panel
}

function addCard(plugin: DashboardPlugin, definition: DashboardCardDefinition) {
  if (saving.value || cardLimitReached.value) return
  if (
    plugin.id === 'automation' &&
    definition.id === 'overview' &&
    draftHidden.value.includes('automation' as PanelID)
  ) {
    setPanelVisibility('automation' as PanelID, true)
    return
  }
  const card = newHomeCard(plugin, definition)
  draftCards.value = [...draftCards.value, card]
  draftOrder.value = [...draftOrder.value, card.id as PanelID]
  clearSaveFeedback()
  return card.id as PanelID
}

async function enableAvailableCard(plugin: DashboardPlugin, definition: DashboardCardDefinition) {
  const panel = addCard(plugin, definition)
  if (!panel) return
  await nextTick()
  document.getElementById(panelControlId(panel))?.focus()
}

function preferencesControlId(panel: PanelID) {
  return props.layoutId + '-preferences-' + panel
}

function togglePreferences(panel: PanelID) {
  openPreferences.value = openPreferences.value.includes(panel)
    ? openPreferences.value.filter((id) => id !== panel)
    : [...openPreferences.value, panel]
}

function updateCard(updated: HomeCardInstance) {
  draftCards.value = draftCards.value.map((card) => (card.id === updated.id ? updated : card))
  clearSaveFeedback()
}

async function saveLayout() {
  if (!dirty.value || saving.value) return
  saving.value = true
  clearSaveFeedback()
  try {
    await props.store.save({
      columns: draftColumns.value,
      order: [...draftOrder.value],
      hidden: [...draftHidden.value],
      ...(props.pluginCards && { cards: [...draftCards.value] }),
    })
    syncFromStore()
    savedMessage.value = `${props.title}已保存。`
  } catch (error) {
    saveError.value =
      error instanceof Error ? `保存失败：${error.message}` : '保存失败，请稍后重试。'
  } finally {
    saving.value = false
  }
}

onMounted(loadLayout)
</script>

<style scoped>
.layout-panel {
  min-width: 0;
}

.card-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 16px;
  border-bottom: 1px solid var(--star-border);
}

.header-content {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.header-content h2 {
  margin: 0;
  color: var(--el-text-color-primary);
  font-size: 16px;
  font-weight: 600;
}

.header-icon {
  color: var(--el-color-primary);
}

.card-content {
  display: grid;
  gap: 14px;
  min-width: 0;
  padding: 16px;
}

.layout-columns {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 16px 24px;
}

.layout-field {
  display: grid;
  gap: 8px;
}

.layout-label {
  color: var(--star-ink);
  font-size: 13px;
  font-weight: 600;
}

.layout-help,
.layout-notice,
.layout-feedback {
  margin: 0;
  color: var(--el-text-color-secondary);
  font-size: 13px;
  line-height: 1.6;
}

.layout-feedback {
  color: var(--star-success, #63c7a5);
}

.layout-notice--error,
.layout-feedback--error {
  color: var(--el-color-danger);
}

.layout-notice--error {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}

.layout-help--pending {
  color: var(--el-color-warning);
}

.panel-order {
  display: grid;
  gap: 8px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.panel-order__row {
  display: grid;
  grid-template-columns: 34px minmax(0, 1fr) auto auto;
  align-items: center;
  gap: 10px;
  min-width: 0;
  padding: 9px 10px;
  border: 1px solid var(--star-border);
  border-radius: 10px;
  background: color-mix(in srgb, var(--star-surface-muted) 72%, transparent);
}

.panel-order__rank {
  display: grid;
  width: 28px;
  height: 28px;
  place-items: center;
  border-radius: 8px;
  background: var(--star-accent-soft, rgba(145, 103, 255, 0.16));
  color: var(--el-color-primary-light-3);
  font-size: 13px;
  font-weight: 700;
}

.panel-order__heading {
  display: flex;
  grid-column: 2;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.panel-order__heading .panel-order__name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.panel-order__toggle {
  display: flex;
  align-items: center;
  gap: 9px;
  min-width: 0;
  min-height: 32px;
  cursor: pointer;
}

.panel-order__toggle input {
  flex: none;
  width: 16px;
  height: 16px;
  margin: 0;
  accent-color: var(--star-accent);
}

.panel-order__toggle input:focus-visible {
  outline: 2px solid var(--star-accent);
  outline-offset: 3px;
}

.layout-visibility {
  position: relative;
}

.layout-visibility input {
  position: absolute;
  inset-inline-start: 0;
  z-index: 1;
  opacity: 0;
  cursor: inherit;
}

.layout-visibility__indicator {
  position: relative;
  flex: none;
  width: 16px;
  height: 16px;
  overflow: hidden;
  box-sizing: border-box;
  border: 1px solid #6e8dbb;
  border-radius: 4px;
  background: var(--star-surface);
}

.layout-visibility__indicator::before {
  position: absolute;
  inset: 0;
  background: #234479;
  box-shadow:
    inset 0 1px 2px #496eab,
    inset 0 -2px 3px #142c54;
  content: '';
  transform: translateY(100%);
  transition: transform 0.3s ease-in-out;
}

.layout-visibility__indicator::after {
  position: absolute;
  inset: 1px auto auto 4px;
  width: 4px;
  height: 8px;
  border: solid white;
  border-width: 0 2px 2px 0;
  box-sizing: content-box;
  content: '';
  opacity: 0;
  transform: rotate(45deg);
  transition: opacity 0.15s ease-in-out;
}

.layout-visibility input:checked + .layout-visibility__indicator::before {
  transform: translateY(0);
}

.layout-visibility input:checked + .layout-visibility__indicator::after {
  opacity: 1;
  transition-delay: 0.1s;
}

.layout-visibility input:focus-visible + .layout-visibility__indicator {
  outline: 2px solid var(--star-accent);
  outline-offset: 3px;
}

.layout-visibility input:disabled + .layout-visibility__indicator {
  opacity: 0.55;
}

@media (prefers-reduced-motion: reduce) {
  .layout-visibility .layout-visibility__indicator::before,
  .layout-visibility .layout-visibility__indicator::after {
    transition: none;
  }
}

.panel-order__row--available .panel-order__toggle {
  grid-column: 2;
}

.panel-order__name {
  min-width: 0;
  color: var(--el-text-color-primary);
  font-size: 14px;
}

.panel-order__priority {
  color: var(--el-text-color-secondary);
  font-size: 12px;
  white-space: nowrap;
}

.panel-order__actions {
  grid-column: -2;
  grid-row: 1;
  display: flex;
  gap: 4px;
}

.panel-order__actions :deep(.el-button) {
  margin: 0;
}

.card-library,
.card-preferences {
  min-width: 0;
  color: var(--el-text-color-primary);
}

.card-library {
  padding: 12px;
  border: 1px solid var(--star-border);
  border-radius: 10px;
}

.card-preferences {
  grid-column: 2 / -1;
  color: var(--el-text-color-secondary);
}

.card-preferences-toggle {
  display: inline-flex;
  flex: none;
  align-items: center;
  gap: 3px;
  min-height: 26px;
  padding: 0 2px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--el-text-color-secondary);
  font: inherit;
  font-size: 13px;
  white-space: nowrap;
  cursor: pointer;
}

.card-preferences-toggle:hover,
.card-preferences-toggle[aria-expanded='true'] {
  color: var(--el-color-primary);
}

.card-preferences-toggle:focus-visible {
  outline: 2px solid var(--star-accent);
  outline-offset: 2px;
}

.card-preferences-toggle[aria-expanded='true'] .el-icon {
  transform: rotate(90deg);
}

.card-library summary {
  padding: 4px 0;
  cursor: pointer;
  font-size: 13px;
}

.card-library__search {
  display: grid;
  gap: 6px;
  margin: 10px 0;
  font-size: 13px;
}

.card-library__group h3 {
  margin: 12px 0 6px;
  font-size: 13px;
  color: var(--el-text-color-secondary);
}

.card-library__group h3 span {
  font-weight: normal;
}

.card-library__group ul {
  list-style: none;
  padding: 0;
  margin: 0;
}

.card-library__group li {
  display: flex;
  gap: 12px;
  align-items: center;
  justify-content: space-between;
  padding: 8px 0;
  border-top: 1px solid var(--star-border);
  font-size: 14px;
}

.card-library__group p {
  margin: 3px 0 0;
  font-size: 12px;
  color: var(--el-text-color-secondary);
}

@media (max-width: 600px) {
  .card-header,
  .card-content {
    padding-inline: 12px;
  }

  .panel-order__row {
    grid-template-columns: 30px minmax(0, 1fr) auto;
    gap: 8px;
    padding-inline: 8px;
  }

  .panel-order__rank {
    width: 26px;
    height: 26px;
  }

  .panel-order__priority {
    grid-column: 2;
    grid-row: 2;
  }

  .panel-order__actions {
    grid-column: 3;
  }

  .panel-order__row:has(.panel-order__priority) .panel-order__actions {
    grid-row: 1 / span 2;
  }

  .panel-order__row--plugin .panel-order__actions :deep(.el-button) {
    width: 34px;
    padding-inline: 0;
  }
}

@media (max-width: 360px) {
  .panel-order__row--plugin .panel-order__heading {
    grid-column: 2 / -1;
    grid-row: 1;
  }

  .panel-order__row.panel-order__row--plugin .panel-order__actions {
    grid-row: 2;
  }
}
</style>
