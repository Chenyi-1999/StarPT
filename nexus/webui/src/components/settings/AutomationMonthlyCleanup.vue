<template>
  <section class="monthly-cleanup" aria-label="月度自动清理">
    <AutomationDisclosure
      title="月度自动清理"
      :summary="summary"
      :expanded="expanded"
      controls="automation-monthly-cleanup"
      @toggle="toggle"
    />
    <div v-show="expanded" id="automation-monthly-cleanup" class="cleanup-body">
      <p class="cleanup-hint">
        从开启当月起，按上海时间在每月结束后检查。下载未完成、待核对、保种不足或与其他种子共用数据的资源会整组跳过，次日复查。
      </p>
      <el-alert
        title="清理会从 qB 移除源种、目标种及独占数据，文件无法恢复。站点记录、月度计数和防重记录会保留。"
        type="warning"
        show-icon
        :closable="false"
      />
      <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
      <p v-if="loading && !saved" class="cleanup-hint" role="status">正在读取清理设置…</p>
      <el-form
        v-if="saved"
        label-position="top"
        :disabled="busy || loadFailed"
        class="cleanup-form"
        @submit.prevent="save"
      >
        <el-form-item label="月末自动清理">
          <el-switch v-model="enabled" aria-label="开启月末自动清理" />
          <span v-if="!pluginEnabled" class="cleanup-hint">插件停用期间暂停清理。</span>
        </el-form-item>
        <el-form-item label="最低实际做种天数">
          <el-input-number
            v-model="minSeedDays"
            :min="1"
            :max="3650"
            :step="1"
            :precision="0"
            :disabled="!enabled"
            aria-label="最低实际做种天数"
          />
          <span class="cleanup-hint">按下载器记录的实际做种时长计算，仍须遵守各站要求。</span>
        </el-form-item>
        <el-form-item label="额外保种站点" class="cleanup-full">
          <el-select
            v-model="protectedSites"
            multiple
            filterable
            clearable
            :disabled="!enabled"
            aria-label="额外保种站点"
            placeholder="选择需要继续保种的站点"
            no-data-text="暂无已配置的站点"
          >
            <el-option
              v-for="site in siteOptions"
              :key="site.id"
              :label="site.name"
              :value="site.id"
            />
          </el-select>
          <span class="cleanup-hint">无法确认保种要求的站点请加入保留名单。下载目录有重复挂载、软链接或其他程序共用时请勿开启。</span>
        </el-form-item>
        <div class="cleanup-actions cleanup-full">
          <el-button
            type="primary"
            native-type="submit"
            :loading="saving"
            :disabled="!dirty || !valid"
          >
            保存清理设置
          </el-button>
          <span v-if="dirty" class="cleanup-hint" role="status">清理设置未保存</span>
          <span v-if="enabled && !valid" class="cleanup-hint">请输入 1 至 3650 天。</span>
        </div>
      </el-form>
      <div class="cleanup-records">
        <div class="cleanup-records-header">
          <h4 id="automation-cleanup-records">清理记录</h4>
          <el-button plain :loading="loading" :disabled="saving" @click="refresh">
            刷新清理记录
          </el-button>
        </div>
        <div
          v-if="rows.length"
          class="cleanup-scroll"
          role="region"
          aria-labelledby="automation-cleanup-records"
          tabindex="0"
        >
          <ul class="cleanup-list">
            <li v-for="row in rows" :key="row.id">
              <div class="cleanup-record">
                <strong>{{ row.title }}</strong>
                <el-tag size="small" effect="plain" :type="statusLabels[row.state].color">
                  {{ statusLabels[row.state].label }}
                </el-tag>
              </div>
              <p class="cleanup-hint">{{ row.month }} · {{ row.message }}</p>
            </li>
          </ul>
        </div>
        <p v-else-if="saved && !loadFailed" class="cleanup-hint">暂无清理记录。</p>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import axios from 'axios'
import { ElMessage, ElMessageBox } from 'element-plus'
import { computed, ref } from 'vue'
import AutomationDisclosure from './AutomationDisclosure.vue'

const props = defineProps<{ sites: { id: string; name: string }[]; pluginEnabled: boolean }>()

type CleanupSettings = {
  enabled: boolean
  min_seed_days: number
  start_month: string
  updated_at: number
  protected_sites: string[]
}

const statusLabels = {
  skipped: { label: '已跳过', color: 'warning' },
  checking: { label: '核对中', color: 'info' },
  unknown: { label: '结果待核对', color: 'danger' },
  archived: { label: '已归档', color: 'success' },
} as const

type CleanupRow = {
  id: string
  month: string
  title: string
  state: keyof typeof statusLabels
  message: string
  updated_at: number
}

type CleanupResponse = { success: boolean; settings: CleanupSettings; rows: CleanupRow[] }

const endpoint = '/api/automation/monthly-cleanup'
const expanded = ref(false)
const loading = ref(false)
const saving = ref(false)
const loadFailed = ref(false)
const error = ref('')
const saved = ref<CleanupSettings>()
const rows = ref<CleanupRow[]>([])
const enabled = ref(false)
const minSeedDays = ref<number>()
const protectedSites = ref<string[]>([])

const summary = computed(() => {
  const settings = saved.value
  if (!settings) return '展开查看开关与清理记录'
  if (!settings.enabled) return '已关闭'
  if (!props.pluginEnabled) return '已开启 · 插件已停用'
  return settings.start_month
    ? `自 ${settings.start_month} 起 · 实际做种至少 ${settings.min_seed_days} 天`
    : `实际做种至少 ${settings.min_seed_days} 天`
})

const siteOptions = computed(() => {
  const options = new Map(props.sites.map((site) => [site.id, site]))
  for (const id of saved.value?.protected_sites ?? []) {
    if (!options.has(id)) options.set(id, { id, name: id })
  }
  return [...options.values()]
})

const busy = computed(() => loading.value || saving.value)
const valid = computed(
  () =>
    !enabled.value ||
    (minSeedDays.value !== undefined &&
      Number.isInteger(minSeedDays.value) &&
      minSeedDays.value >= 1 &&
      minSeedDays.value <= 3650),
)
const dirty = computed(() => {
  const settings = saved.value
  if (!settings) return false
  return (
    enabled.value !== settings.enabled ||
    (enabled.value &&
      ((minSeedDays.value ?? 0) !== settings.min_seed_days ||
        protectedSites.value.length !== settings.protected_sites.length ||
        settings.protected_sites.some((id) => !protectedSites.value.includes(id))))
  )
})

function applyResponse(result: CleanupResponse, replaceDraft: boolean) {
  if (
    result?.success !== true ||
    typeof result.settings?.enabled !== 'boolean' ||
    !Number.isSafeInteger(result.settings.updated_at) ||
    !Number.isInteger(result.settings.min_seed_days) ||
    typeof result.settings.start_month !== 'string' ||
    (result.settings.protected_sites != null && !Array.isArray(result.settings.protected_sites)) ||
    !Array.isArray(result.rows)
  ) {
    throw new Error('清理设置响应异常，请刷新后重试。')
  }
  const settings = { ...result.settings, protected_sites: result.settings.protected_sites ?? [] }
  saved.value = settings
  rows.value = result.rows.filter(
    (row) => row && Object.prototype.hasOwnProperty.call(statusLabels, row.state),
  )
  if (replaceDraft) {
    enabled.value = settings.enabled
    minSeedDays.value = settings.min_seed_days || undefined
    protectedSites.value = [...settings.protected_sites]
  }
}

function errorMessage(cause: unknown, fallback: string): string {
  if (axios.isAxiosError<{ message?: string }>(cause)) {
    const message = cause.response?.data?.message
    return typeof message === 'string' && message ? message : fallback
  }
  return cause instanceof Error ? cause.message : fallback
}

async function refresh() {
  if (busy.value) return
  loading.value = true
  error.value = ''
  try {
    const { data } = await axios.get<CleanupResponse>(endpoint, { timeout: 15_000 })
    const changed = saved.value?.updated_at !== data?.settings?.updated_at
    const draftWasDirty = dirty.value
    applyResponse(data, changed || !draftWasDirty)
    loadFailed.value = false
    if (changed && draftWasDirty) error.value = '清理设置已在另一处更新，请核对最新值后重新编辑。'
  } catch (cause) {
    loadFailed.value = true
    error.value = errorMessage(cause, '无法读取清理设置和记录，请刷新重试。')
  } finally {
    loading.value = false
  }
}

function toggle() {
  expanded.value = !expanded.value
  if (expanded.value && !saved.value) void refresh()
}

async function save() {
  const settings = saved.value
  if (!settings || busy.value || loadFailed.value || !dirty.value || !valid.value) return
  const next = {
    enabled: enabled.value,
    min_seed_days: enabled.value ? (minSeedDays.value ?? 0) : settings.min_seed_days,
    protected_sites: enabled.value ? [...protectedSites.value] : [...settings.protected_sites],
    updated_at: settings.updated_at,
  }
  const removedSiteCount = settings.protected_sites.filter(
    (id) => !next.protected_sites.includes(id),
  ).length
  const needsConfirmation =
    next.enabled &&
    (!settings.enabled || next.min_seed_days < settings.min_seed_days || removedSiteCount > 0)
  saving.value = true
  error.value = ''
  try {
    if (needsConfirmation) {
      try {
        const protectionChange = removedSiteCount
          ? `将解除 ${removedSiteCount} 个站点的保留保护。`
          : ''
        const impact = `按新设置执行时，实际做种达到 ${next.min_seed_days} 天的资源可能进入自动清理。`
        await ElMessageBox.confirm(
          `${protectionChange}${impact}qB 中的独占数据一旦删除便无法恢复。请确认未保留的站点没有其他保种要求，下载目录没有通过别名、其他下载器或程序共享。`,
          settings.enabled ? '确认放宽自动清理条件？' : '确认开启月度自动清理？',
          {
            autofocus: false,
            confirmButtonText: '确认保存',
            cancelButtonText: '返回编辑',
            confirmButtonClass: 'el-button--danger',
            type: 'warning',
          },
        )
      } catch {
        return
      }
    }
    const { data } = await axios.put<CleanupResponse>(
      endpoint,
      { ...next, confirmed: needsConfirmation },
      { timeout: 15_000 },
    )
    applyResponse(data, true)
    ElMessage.success('已保存清理设置')
  } catch (cause) {
    loadFailed.value = true
    error.value = errorMessage(cause, '无法确认设置已保存，请刷新核对。')
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.monthly-cleanup {
  min-width: 0;
  margin-top: 16px;
  padding-top: 14px;
  border-top: 1px solid var(--star-border);
}

.cleanup-body,
.cleanup-records {
  display: grid;
  gap: 10px;
  margin-top: 10px;
}

.cleanup-form {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  align-items: start;
  gap: 10px 16px;
}

.cleanup-form :deep(.el-form-item) {
  margin-bottom: 0;
}

.cleanup-form :deep(.el-form-item__content) {
  gap: 4px 8px;
}

.cleanup-form :deep(.el-input-number),
.cleanup-form :deep(.el-select) {
  max-width: 100%;
}

.cleanup-full {
  grid-column: 1 / -1;
}

.cleanup-actions,
.cleanup-record,
.cleanup-records-header {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 12px;
}

.cleanup-records-header {
  justify-content: space-between;
}

.cleanup-records-header h4 {
  margin: 0;
  font-size: 0.9rem;
  font-weight: 650;
}

.cleanup-hint {
  margin: 0;
  color: var(--star-muted, var(--el-text-color-secondary));
  font-size: 0.8125rem;
  line-height: 1.5;
  overflow-wrap: anywhere;
}

.cleanup-scroll {
  max-height: 22rem;
  overflow: auto;
  border: 1px solid var(--star-border);
  border-radius: 8px;
}

.cleanup-scroll:focus-visible {
  outline: 2px solid var(--el-color-primary);
  outline-offset: 2px;
}

.cleanup-list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.cleanup-list li {
  padding: 8px 10px;
}

.cleanup-list li + li {
  border-top: 1px solid var(--star-border);
}

.cleanup-record strong {
  min-width: 0;
  font-size: 0.875rem;
  overflow-wrap: anywhere;
}

@container automation (max-width: 500px) {
  .cleanup-form {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
