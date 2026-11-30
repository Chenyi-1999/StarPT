<script setup lang="ts">
import { ArrowRight } from '@element-plus/icons-vue'
import { computed } from 'vue'
import type { DashboardDetails } from './types'

const props = defineProps<{
  id: string
  label: string
  data: DashboardDetails
  now: number
}>()

const time = computed(() => (props.data.updatedAt ? new Date(props.data.updatedAt) : undefined))
const stale = computed(() =>
  Boolean(
    time.value &&
      (props.data.error ||
        (props.data.freshFor && props.now - time.value.getTime() > props.data.freshFor)),
  ),
)
const formatter = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' })
const number = new Intl.NumberFormat('zh-CN')
</script>

<template>
  <div class="dashboard-details">
    <div
      v-if="data.rows || data.loading || data.notice || data.error"
      :id="id"
      class="dashboard-details__scroll"
      role="region"
      :aria-label="label"
      :tabindex="data.rows?.length ? 0 : undefined"
      :aria-busy="Boolean(data.loading)"
    >
      <p
        v-if="data.error"
        class="dashboard-details__notice dashboard-details__notice--error"
        role="status"
      >
        {{ data.error }}<span v-if="data.updatedAt">，显示上次结果</span>
      </p>
      <ul v-if="data.rows?.length" class="dashboard-details__list">
        <li v-for="row in data.rows" :key="row.id" class="dashboard-details__row">
          <div class="dashboard-details__body">
            <div class="dashboard-details__heading">
              <span class="dashboard-details__title" :title="row.title">{{ row.title }}</span>
              <span v-if="row.hint" class="dashboard-details__hint" :title="row.hint">{{
                row.hint
              }}</span>
            </div>
            <ul v-if="row.statuses?.length" class="dashboard-details__statuses" aria-label="状态">
              <li
                v-for="status in row.statuses"
                :key="status.id"
                :data-status="status.status"
                :data-tone="status.tone"
              >
                {{ status.name }} <span>· {{ status.label }}</span>
              </li>
            </ul>
            <div v-if="typeof row.progress === 'number'" class="dashboard-details__progress">
              <progress :value="row.progress" max="1" :aria-label="row.title + '进度'" />
              <span>{{ Math.floor(row.progress * 100) }}%</span>
            </div>
            <p v-else-if="row.progress === null" class="dashboard-details__description">
              下载进度未知
            </p>
            <p
              v-if="row.description"
              class="dashboard-details__description"
              :title="row.description"
            >
              {{ row.description }}
            </p>
          </div>
          <RouterLink
            v-if="row.detail"
            :to="row.detail.to"
            class="dashboard-details__action"
            :aria-label="row.detail.label + ' ' + row.title"
          >
            {{ row.detail.label }} <ArrowRight aria-hidden="true" />
          </RouterLink>
        </li>
      </ul>
      <p v-else-if="data.notice" class="dashboard-details__notice" role="status">
        {{ data.notice }}
      </p>
      <p v-else-if="data.loading && !data.rows" class="dashboard-details__notice" role="status">
        正在读取…
      </p>
      <p v-else-if="data.rows" class="dashboard-details__notice" role="status">
        {{ data.empty || '暂无记录' }}
      </p>
    </div>
    <div
      v-if="time || (data.total && data.total > (data.rows?.length ?? 0))"
      class="dashboard-details__footer"
    >
      <span v-if="data.total && data.total > (data.rows?.length ?? 0)">
        显示 {{ number.format(data.rows?.length ?? 0) }} / {{ number.format(data.total) }} 条
      </span>
      <time v-if="time" :datetime="time.toISOString()">
        {{ stale ? '上次更新' : '更新于' }} {{ formatter.format(time)
        }}<span v-if="stale"> · 数据陈旧</span>
      </time>
    </div>
  </div>
</template>

<style scoped>
.dashboard-details {
  min-inline-size: 0;
}

.dashboard-details__scroll {
  max-block-size: 12.5rem;
  overflow: auto;
  overscroll-behavior-y: contain;
  scrollbar-width: thin;
  scrollbar-gutter: stable;
}

.dashboard-details__list,
.dashboard-details__statuses {
  margin: 0;
  padding: 0;
  list-style: none;
}

.dashboard-details__list {
  display: grid;
  gap: 5px;
}

.dashboard-details__row {
  display: flex;
  align-items: center;
  min-inline-size: 0;
  min-block-size: 43px;
  gap: 8px;
  padding: 7px 9px;
  border-radius: 8px;
  background: var(--star-data-panel-raised);
}

.dashboard-details__body {
  flex: 1;
  min-inline-size: 0;
}

.dashboard-details__heading {
  display: flex;
  align-items: baseline;
  gap: 8px;
  min-inline-size: 0;
}

.dashboard-details__title,
.dashboard-details__hint,
.dashboard-details__description {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.dashboard-details__title {
  color: var(--star-data-ink);
  font-size: 13px;
  font-weight: 600;
}

.dashboard-details__hint {
  max-inline-size: 38%;
  color: var(--star-data-muted);
  font-size: 12px;
  flex-shrink: 0;
}

.dashboard-details__description {
  margin: 3px 0 0;
  color: var(--star-data-muted);
  font-size: 12px;
}

.dashboard-details__statuses {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  margin-block-start: 4px;
}

.dashboard-details__statuses li {
  display: inline-block;
  overflow-wrap: anywhere;
  max-inline-size: 100%;
  padding: 1px 6px;
  border: 1px solid color-mix(in srgb, currentColor 56%, transparent);
  border-radius: 5px;
  color: var(--star-data-muted);
  font-size: 12px;
}

.dashboard-details__statuses span {
  white-space: nowrap;
}

.dashboard-details__statuses [data-tone='success'] {
  color: var(--star-data-success, #75e8b5);
}

.dashboard-details__statuses [data-tone='warning'] {
  color: var(--star-data-warning, #f3bd60);
}

.dashboard-details__statuses [data-tone='danger'] {
  color: var(--star-danger, #f1848f);
}

.dashboard-details__statuses [data-tone='info'] {
  color: var(--star-data-blue, #8cc5ff);
}

.dashboard-details__statuses [data-tone='accent'] {
  color: var(--star-data-accent, #beabff);
}

.dashboard-details__statuses [data-tone='unknown'] {
  border-style: dashed;
  color: var(--star-data-blue, #8cc5ff);
}

.dashboard-details__progress {
  display: flex;
  align-items: center;
  gap: 6px;
  color: var(--star-data-muted);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
}

.dashboard-details__progress progress {
  inline-size: min(60%, 10rem);
  block-size: 6px;
  accent-color: var(--star-data-accent);
}

.dashboard-details__action {
  display: inline-flex;
  align-items: center;
  flex: none;
  gap: 2px;
  min-block-size: 32px;
  color: var(--star-data-warning, #f3bd60);
  font-size: 12px;
  text-decoration: none;
}

.dashboard-details__action:hover {
  text-decoration: underline;
}

.dashboard-details__action svg {
  inline-size: 12px;
  block-size: 12px;
}

.dashboard-details__notice {
  margin: 5px 0 6px;
  color: var(--star-data-muted);
  font-size: 13px;
}

.dashboard-details__notice--error {
  color: var(--star-data-warning, #f3bd60);
}

.dashboard-details__footer {
  display: flex;
  flex-wrap: wrap;
  gap: 2px 10px;
  margin-block-start: 6px;
  color: var(--star-data-muted);
  font-size: 12px;
}

.dashboard-details__footer time {
  margin-inline-start: auto;
}

.dashboard-details__scroll:focus-visible,
.dashboard-details__action:focus-visible {
  outline: 2px solid var(--star-data-accent);
  outline-offset: -2px;
}
</style>
