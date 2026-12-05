<template>
  <el-dialog
    v-model="visible"
    title="蓝光原盘报告（BDInfo）"
    :z-index="2100"
    width="min(740px, calc(100vw - 24px))"
    append-to-body
  >
    <div v-loading="loading" class="bdinfo-content" :aria-busy="loading">
      <p class="bdinfo-seed-title">{{ record?.title || seedTitle }}</p>
      <el-alert v-if="loadError" :title="loadError" type="error" :closable="false" show-icon />
      <template v-if="record">
        <div class="bdinfo-summary">
          <span>{{ record.nickname || record.site_name }}</span>
          <el-tag :type="statusType" size="small" effect="plain">{{ statusLabel }}</el-tag>
        </div>
        <el-progress
          v-if="record.progress_info?.progress_percent != null"
          :percentage="Math.min(100, Math.max(0, record.progress_info.progress_percent))"
          :stroke-width="5"
        />
        <p v-if="record.progress_info?.remaining_time" class="bdinfo-muted">
          预计剩余 {{ record.progress_info.remaining_time }}
        </p>
        <dl v-if="record.bdinfo_started_at || record.bdinfo_completed_at" class="bdinfo-timestamps">
          <div v-if="record.bdinfo_started_at">
            <dt>开始</dt>
            <dd>{{ formatTime(record.bdinfo_started_at) }}</dd>
          </div>
          <div v-if="record.bdinfo_completed_at">
            <dt>完成</dt>
            <dd>{{ formatTime(record.bdinfo_completed_at) }}</dd>
          </div>
        </dl>
        <el-alert
          v-if="record.bdinfo_error"
          :title="record.bdinfo_error"
          type="warning"
          :closable="false"
          show-icon
        />
        <el-input
          v-if="report"
          :model-value="report"
          type="textarea"
          :rows="12"
          aria-label="BDInfo 报告内容"
          readonly
          resize="none"
        />
      </template>
      <el-empty
        v-else-if="!loading && !loadError"
        description="这条种子暂无 BDInfo，可在「媒体信息」里重新获取。"
        :image-size="64"
      />
    </div>
    <template #footer>
      <el-button v-if="loadError" :loading="loading" @click="loadRecord">重试读取</el-button>
      <el-button v-if="canRetry" :loading="retrying" type="warning" plain @click="retryBDInfo">
        重新获取 BDInfo
      </el-button>
      <el-button v-if="report" @click="copyReport">复制报告</el-button>
      <el-button @click="visible = false">关闭</el-button>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import axios from 'axios'
import { redactPrivateText } from '@/utils/publishPresentation'

interface BDInfoRecord {
  seed_id: string
  title: string
  site_name: string
  nickname?: string
  mediainfo_status: string
  bdinfo_task_id?: string
  bdinfo_started_at?: string
  bdinfo_completed_at?: string
  bdinfo_error?: string
  mediainfo?: string
  is_bdinfo: boolean
  progress_info?: {
    progress_percent?: number
    remaining_time?: string
    last_progress_update?: string
  }
}

const props = defineProps<{ seedId: string; seedTitle: string }>()
const visible = defineModel<boolean>({ default: false })
const record = ref<BDInfoRecord>()
const loading = ref(false)
const loadError = ref('')
const retrying = ref(false)
let request: { controller: AbortController; pending: boolean } | undefined
let refreshTimer: ReturnType<typeof setTimeout> | undefined

const status = computed(() => record.value?.mediainfo_status || '')
const statusLabels: Record<string, string> = {
  queued: '等待中',
  processing: '获取中',
  processing_bdinfo: '获取中',
  completed: '已完成',
  failed: '失败',
}
const statusLabel = computed(() => statusLabels[status.value] || '待确认')
const isActive = computed(() => ['queued', 'processing', 'processing_bdinfo'].includes(status.value))
const statusType = computed(() => {
  if (status.value === 'failed') return 'danger'
  if (status.value === 'completed') return 'success'
  return isActive.value ? 'warning' : 'info'
})
const report = computed(() => (record.value?.is_bdinfo ? record.value.mediainfo : '') || '')

const canRetry = computed(() => {
  const current = record.value
  if (!current?.bdinfo_task_id) return false
  if (current.mediainfo_status === 'failed') return true
  if (current.mediainfo_status !== 'processing_bdinfo') return false
  if (!current.bdinfo_started_at) return true

  const minutesSince = (value: string) => (Date.now() - new Date(value).getTime()) / 60000
  if (!(minutesSince(current.bdinfo_started_at) > 30)) return false
  const progress = current.progress_info
  if (!progress?.progress_percent) return true
  const allowedMinutes = progress.progress_percent < 10 ? 15 : progress.progress_percent < 50 ? 10 : 5
  return Boolean(progress.last_progress_update && minutesSince(progress.last_progress_update) > allowedMinutes)
})

const formatTime = (text: string) => {
  const date = new Date(text)
  return Number.isNaN(date.getTime()) ? text : date.toLocaleString('zh-CN', { hour12: false })
}

const loadRecord = async () => {
  const session = request
  if (!session || session.pending) return
  session.pending = true
  clearTimeout(refreshTimer)
  const { signal } = session.controller
  const seedId = props.seedId
  loading.value = !record.value
  loadError.value = ''
  try {
    const { data } = await axios.get<{ success: boolean; data?: BDInfoRecord[]; message?: string }>(
      '/api/migrate/bdinfo_records',
      { params: { seed_id: seedId }, signal },
    )
    if (signal.aborted) return
    if (!data.success) throw new Error(data.message || '获取 BDInfo 失败')
    record.value = data.data?.find((entry) => entry.seed_id === seedId)
  } catch (error) {
    if (!signal.aborted) {
      loadError.value = redactPrivateText(error instanceof Error ? error.message : '获取 BDInfo 失败')
    }
  } finally {
    session.pending = false
    if (!signal.aborted) {
      loading.value = false
      if (isActive.value && !loadError.value) refreshTimer = setTimeout(loadRecord, 5000)
    }
  }
}

watch(
  [visible, () => props.seedId],
  ([isOpen, seedId], _previous, onCleanup) => {
    record.value = undefined
    loading.value = false
    loadError.value = ''
    retrying.value = false
    if (!isOpen || !seedId) return
    const session = { controller: new AbortController(), pending: false }
    request = session
    onCleanup(() => {
      session.controller.abort()
      request = undefined
      clearTimeout(refreshTimer)
    })
    void loadRecord()
  },
  { immediate: true },
)

const retryBDInfo = async () => {
  const session = request
  const seedId = record.value?.seed_id
  if (!session || !seedId || seedId !== props.seedId || retrying.value) return
  const { signal } = session.controller
  retrying.value = true
  try {
    try {
      await axios.post('/api/migrate/cleanup_bdinfo_process', { seed_id: seedId })
    } catch {
      // 重试接口仍会核对这条种子的任务状态。
    }
    const { data } = await axios.post('/api/migrate/restart_bdinfo', { seed_id: seedId })
    if (signal.aborted) return
    if (!data.success) throw new Error(data.message || '启动 BDInfo 失败')
    ElMessage.success('已开始重新获取 BDInfo')
    await loadRecord()
  } catch (error) {
    if (!signal.aborted) {
      ElMessage.error(redactPrivateText(error instanceof Error ? error.message : '启动 BDInfo 失败'))
    }
  } finally {
    if (!signal.aborted) retrying.value = false
  }
}

const copyReport = async () => {
  if (!report.value) return
  try {
    await navigator.clipboard.writeText(report.value)
    ElMessage.success('已复制报告')
  } catch {
    ElMessage.error('复制失败，可在报告中选中文字复制')
  }
}
</script>

<style scoped>
.bdinfo-content {
  display: grid;
  gap: 12px;
  min-height: 88px;
  max-height: 62dvh;
  overflow: auto;
}

.bdinfo-seed-title {
  margin: 0;
  font-weight: 600;
  overflow-wrap: anywhere;
}

.bdinfo-summary,
.bdinfo-timestamps {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
}

.bdinfo-timestamps,
.bdinfo-muted {
  margin: 0;
  font-size: 0.8125rem;
  color: var(--el-text-color-secondary);
}

.bdinfo-timestamps div {
  display: flex;
  gap: 6px;
}

.bdinfo-timestamps dd {
  margin: 0;
}

.bdinfo-content :deep(.el-textarea__inner) {
  font-family: ui-monospace, monospace;
  white-space: pre;
}
</style>
