<template>
  <section class="settings-page" v-loading="loading">
    <div class="automation-overview">
      <div class="overview-route">
        <h3>运行概览</h3>
        <div class="route-line">
          <span>{{ siteName(savedSourceSite) }}</span>
          <span class="route-arrow" aria-label="转种到">→</span>
          <span>{{
            savedTargetSites.length ? savedTargetSites.map(siteName).join('、') : '未设置目标站'
          }}</span>
        </div>
        <el-tag :type="rulesActive ? 'success' : 'info'" effect="plain">
          {{
            savedRulesEnabled === null
              ? '规则状态未加载'
              : rulesActive
                ? '规则已开启'
                : '规则已暂停'
          }}
        </el-tag>
      </div>
      <dl class="overview-metrics">
        <div>
          <dt>本月已发布源资源</dt>
          <dd>
            {{ quota.published ?? '—' }} <small>/ {{ savedMonthlyLimit ?? '—' }}</small>
          </dd>
        </div>
        <div>
          <dt>待处理占用名额</dt>
          <dd>{{ quota.pending ?? '—' }}</dd>
        </div>
      </dl>
      <div
        v-if="pluginEnabled && rulesActive && (waitingQuotaRun || nextBatch)"
        class="cooldown-banner"
      >
        <Timer aria-hidden="true" />
        <div>
          <strong>{{ waitingQuotaRun ? '等待名额' : batchCountdown(nextBatch ?? 0) }}</strong>
          <span>
            {{
              waitingQuotaRun?.message ||
              (nextBatch ? `下批预计 ${formatPreviewTime(nextBatch)}` : '月度名额已占用')
            }}
          </span>
        </div>
        <button class="quiet-link" type="button" @click="openQuotaStatus">
          {{ waitingQuotaRun && reviewTasks.length ? '查看待核对' : '查看运行记录' }}
        </button>
      </div>
    </div>
    <div class="workflow-tabs" role="tablist" aria-label="自动转种操作区">
      <button
        v-for="tab in workflowTabs"
        :id="`automation-${tab.id}-tab`"
        :key="tab.id"
        type="button"
        role="tab"
        :aria-label="tab.label"
        :aria-selected="activeSection === tab.id"
        :aria-controls="`automation-${tab.id}-panel`"
        :tabindex="activeSection === tab.id ? 0 : -1"
        @click="selectSection(tab.id)"
        @keydown="onSectionKeydown($event, tab.id)"
      >
        <component :is="tab.icon" aria-hidden="true" />
        <span
          ><strong>{{ tab.label }}</strong
          ><small>{{ tab.summary }}</small></span
        >
      </button>
    </div>
    <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" />
    <el-card
      v-show="activeSection === 'rules'"
      id="automation-rules-panel"
      role="tabpanel"
      aria-labelledby="automation-rules-tab"
      shadow="never"
      class="panel"
      :class="{ 'panel--collapsed': !rulesExpanded }"
    >
      <template #header
        ><div class="card-head">
          <AutomationDisclosure
            title="自动化规则"
            :summary="rulesSummary"
            :expanded="rulesExpanded"
            controls="automation-rules"
            @toggle="rulesExpanded = !rulesExpanded"
          /><el-switch
            v-model="form.enabled"
            aria-label="允许执行自动转种规则"
            active-text="允许运行"
            inactive-text="暂停运行"
          /></div
      ></template>
      <div id="automation-rules" v-show="rulesExpanded">
        <el-form :model="form" label-position="top" class="rules-layout" @submit.prevent>
          <section class="rule-group" aria-labelledby="automation-route-title">
            <h4 id="automation-route-title">站点与下载</h4>
            <div class="form-grid">
              <el-form-item label="源站">
                <el-select v-model="form.source_site" filterable placeholder="选择已有站点">
                  <el-option
                    v-for="site in sites"
                    :key="site.id"
                    :label="`${site.name} (${site.id})`"
                    :value="site.id"
                  />
                </el-select>
              </el-form-item>
              <el-form-item label="目标站">
                <el-select
                  v-model="form.target_sites"
                  filterable
                  multiple
                  collapse-tags
                  collapse-tags-tooltip
                  placeholder="选择一个或多个目标站"
                  @change="syncTargetSites"
                >
                  <el-option
                    v-for="site in sites"
                    :key="site.id"
                    :label="`${site.name} (${site.id})`"
                    :value="site.id"
                    :disabled="site.id === form.source_site"
                  />
                </el-select>
              </el-form-item>
              <el-form-item label="下载器">
                <el-select
                  v-model="form.downloader_id"
                  clearable
                  placeholder="选择已配置下载器"
                  @change="clearDownloadCategory"
                >
                  <el-option
                    v-for="d in downloaders"
                    :key="d.id"
                    :label="d.name || d.id"
                    :value="d.id"
                  />
                </el-select>
              </el-form-item>
              <el-form-item label="源种下载分类">
                <el-select
                  v-model="form.source_download_category"
                  clearable
                  filterable
                  :disabled="!form.downloader_id"
                  :loading="downloadOptionsLoading"
                  :placeholder="form.downloader_id ? '不分类' : '请先选择下载器'"
                  @change="onDownloadCategoryChange"
                >
                  <el-option
                    v-for="category in downloadCategoryOptions"
                    :key="category.name"
                    :label="category.name"
                    :value="category.name"
                  />
                  <template #empty>
                    <p class="el-select-dropdown__empty">{{ downloadCategoriesEmptyText }}</p>
                  </template>
                </el-select>
                <div v-if="downloadOptionsError" class="hint download-options-feedback" role="status">
                  <span>{{ downloadOptionsError }}</span>
                  <el-button link type="primary" @click="loadDownloadOptions">重试</el-button>
                </div>
              </el-form-item>
              <el-form-item label="源种保存目录" class="full-width">
                <el-input
                  v-if="form.source_use_category_path"
                  :model-value="selectedCategoryPath"
                  :placeholder="downloadOptionsLoading ? '正在查询分类目录' : '分类目录不可用'"
                  readonly
                />
                <el-input
                  v-else
                  v-model="form.save_path"
                  clearable
                  placeholder="留空使用 qB 默认目录"
                />
                <el-checkbox
                  v-model="form.source_use_category_path"
                  :disabled="!selectedCategoryPath && !form.source_use_category_path"
                >
                  使用所选分类的保存目录
                </el-checkbox>
                <span v-if="!form.source_use_category_path" class="hint download-directory-hint">
                  {{
                    defaultSavePath
                      ? `qB 默认目录：${defaultSavePath}`
                      : '留空时使用 qB 默认目录。'
                  }}
                </span>
                <span
                  v-else-if="!selectedCategoryPath && !downloadOptionsLoading"
                  class="hint"
                  role="status"
                >
                  当前无法读取分类目录，可取消勾选并填写目录。
                </span>
              </el-form-item>
              <el-form-item label="磁盘预留空间（GiB）" class="full-width">
                <el-input-number v-model="reserveSpace" :min="0" :precision="1" />
                <span class="hint">仅在保存目录与 qB 默认目录一致时可核实可用空间。</span>
              </el-form-item>
            </div>
          </section>
          <section class="rule-group" aria-labelledby="automation-filters-title">
            <h4 id="automation-filters-title">候选筛选</h4>
            <div class="form-grid">
              <el-form-item label="单种体积范围（GiB）" class="full-width">
                <div class="range">
                  <el-input-number
                    v-model="form.min_size_gib"
                    :min="0.1"
                    :precision="1"
                    aria-label="最小体积（GiB）"
                  />
                  <span>至</span>
                  <el-input-number
                    v-model="form.max_size_gib"
                    :min="0.1"
                    :precision="1"
                    aria-label="最大体积（GiB）"
                  />
                </div>
              </el-form-item>
              <el-form-item label="最少做种人数">
                <el-input-number v-model="form.min_seeders" :min="0" />
              </el-form-item>
              <el-form-item label="最少下载人数">
                <el-input-number v-model="minLeechers" :min="0" />
              </el-form-item>
            </div>
            <details class="policy-summary">
              <summary>查看固定筛选规则</summary>
              <ul>
                <li>只选源站官方种子，按完整种子体积排序。</li>
                <li>跳过禁转、限制转载、分集或已下载的资源。</li>
                <li v-if="isZmptSource">织梦下载前检查「辅种」栏。</li>
                <li v-else>预览和下载前核对各目标站。</li>
              </ul>
            </details>
          </section>
          <section class="rule-group" aria-labelledby="automation-schedule-title">
            <h4 id="automation-schedule-title">批次与计划</h4>
            <div class="form-grid">
              <template v-if="isZmptSource">
                <el-form-item label="每批下载数量">
                  <el-input-number v-model="form.batch_size" :min="1" :max="100" />
                </el-form-item>
                <el-form-item label="批次间隔（秒）">
                  <el-input-number
                    v-model="form.batch_interval_seconds"
                    :min="0"
                    :max="2147483647"
                    :precision="0"
                    :step="1"
                  />
                </el-form-item>
                <p class="group-hint full-width">
                  织梦上一批处理结束后开始计时。0 秒表示连续处理，首批无需等待。
                </p>
              </template>
              <el-form-item label="每月源资源数上限">
                <el-input-number v-model="form.monthly_limit" :min="1" :max="100" />
                <span class="hint">按确认发布的源资源计数。</span>
              </el-form-item>
              <el-form-item label="月度计划">
                <el-switch v-model="form.schedule_enabled" aria-label="启用月度计划" />
                <span class="hint">按上海时区执行。</span>
              </el-form-item>
              <el-form-item label="每月日期">
                <el-input-number v-model="form.schedule_day" :min="1" :max="28" />
              </el-form-item>
              <el-form-item label="执行时间">
                <el-time-picker v-model="form.schedule_time" format="HH:mm" value-format="HH:mm" />
              </el-form-item>
            </div>
            <p class="group-hint">队列顺序检查，实际下载并发由 qB 控制。</p>
          </section>
          <section class="rule-group" aria-labelledby="automation-publish-title">
            <h4 id="automation-publish-title">发布与目标种子</h4>
            <div class="form-grid">
              <el-form-item label="目标种子标签" class="full-width">
                <el-select
                  v-model="selectedTargetTags"
                  multiple
                  filterable
                  allow-create
                  default-first-option
                  clearable
                  :loading="downloadOptionsLoading"
                  placeholder="选择标签或输入后按回车"
                  no-data-text="暂无标签，可手动输入"
                >
                  <el-option v-for="tag in downloadTags" :key="tag" :label="tag" :value="tag" />
                </el-select>
                <div v-if="downloadTagsError" class="hint download-options-feedback" role="status">
                  <span>{{ downloadTagsError }}</span>
                  <el-button link type="primary" @click="loadDownloadOptions">重试</el-button>
                </div>
              </el-form-item>
              <el-form-item label="目标种子分类">
                <el-input v-model="form.target_category" clearable placeholder="qB 分类，可留空" />
              </el-form-item>
              <el-form-item label="目标做种目录" class="full-width">
                <el-input
                  v-model="form.target_save_path"
                  clearable
                  placeholder="留空时使用源数据位置"
                />
                <span class="hint">填写时该目录需已有对应文件，插件不会移动文件。</span>
              </el-form-item>
              <el-form-item label="自动发布" class="full-width">
                <el-switch v-model="form.auto_publish" aria-label="启用自动发布" />
                <span class="hint">开启后，文件完整、资料齐备的种子会发布到目标站。</span>
              </el-form-item>
            </div>
            <details class="policy-summary">
              <summary>查看发布与重复项处理规则</summary>
              <ul>
                <li>NovaHD 按站点回执判定成功或重复。结果不明时等待核对，不自动重传。</li>
                <li>
                  其他目标站在发布前查重。所有选中目标都确认重复时，才移除源 qB 任务并保留文件。
                </li>
              </ul>
            </details>
          </section>
        </el-form>
        <div class="rules-footer">
          <div class="actions">
            <el-button type="primary" :loading="saving" @click="save">保存规则</el-button>
            <el-button plain :disabled="Boolean(runDisabledReason)" :loading="running" @click="run">
              运行计划
            </el-button>
            <span v-if="ruleDraftDirty" class="draft-indicator" role="status">规则未保存</span>
          </div>
          <p v-if="runDisabledReason" class="hint">{{ runDisabledReason }}</p>
          <p v-else class="hint">运行计划使用已保存的规则。</p>
        </div>
        <AutomationMonthlyCleanup :sites="sites" :plugin-enabled="pluginEnabled" />
      </div>
    </el-card>
    <el-card
      v-show="activeSection === 'candidates'"
      id="automation-candidates-panel"
      role="tabpanel"
      aria-labelledby="automation-candidates-tab"
      shadow="never"
      class="panel"
      :class="{ 'panel--collapsed': !previewExpanded }"
      ><template #header
        ><div class="card-head">
          <AutomationDisclosure
            title="候选预览"
            :summary="candidateSummary"
            :expanded="previewExpanded"
            controls="automation-candidates"
            @toggle="previewExpanded = !previewExpanded"
          />
          <el-button :loading="previewing" @click="preview">
            {{ previewing ? '预览中' : previewError ? '重试预览' : hasPreview ? '重新预览' : '预览候选' }}
          </el-button>
        </div></template
      >
      <div id="automation-candidates" v-show="previewExpanded">
        <p v-if="previewing" class="hint" role="status" aria-live="polite">
          {{ previewProgress }}{{ hasPreview ? ' · 下方为上次结果' : '' }}
        </p>
        <el-alert
          v-if="previewError"
          :title="previewError"
          type="error"
          show-icon
          :closable="false"
        />
        <div v-if="hasPreview" class="preview-toolbar">
          <div class="preview-meta">
            <strong>{{ eligibleCount }} 个可选</strong>
            <span>{{ candidates.length }} 个候选 · {{ formatPreviewTime(previewedAt) }}</span>
          </div>
          <div v-if="candidates.length" class="preview-selection">
            <span>已选 {{ selected.length }} 项</span>
            <el-button
              type="primary"
              plain
              :disabled="
                !pluginEnabled ||
                previewing ||
                !selected.length ||
                previewSitesMismatch ||
                batchIntervalDirty ||
                running
              "
              :loading="running"
              @click="enqueueSelected"
              >将选中项目加入队列</el-button
            >
          </div>
        </div>
        <p v-if="hasPreview && batchIntervalDirty" class="hint queue-hint">
          请先保存新的批次间隔，再将候选加入队列。
        </p>
        <el-alert
          v-if="previewRulesChanged"
          title="当前部分筛选规则与预览时不同，候选仅供参考；加入队列时服务端仍会按当前规则复核。"
          type="warning"
          :closable="false"
          show-icon
        />
        <el-alert
          v-if="previewSitesMismatch"
          title="候选预览的源站或目标站与当前已保存站点不同。请保存规则并重新预览后再加入队列。"
          type="error"
          :closable="false"
          show-icon
        />
        <div v-if="!hasPreview || !candidates.length" v-show="!previewing" class="empty-preview">
          <Search aria-hidden="true" />
          <div>
            <strong>{{ hasPreview ? '暂无符合条件的候选' : '等待候选预览' }}</strong>
            <p>
              {{ hasPreview ? '可调整筛选规则后重新预览。' : '预览仅查询当前规则下可转种的资源。' }}
            </p>
          </div>
        </div>
        <el-table
          v-else
          class="automation-table"
          :key="previewedAt ?? 'unknown'"
          row-key="id"
          :data="candidates"
          @selection-change="(rows: Candidate[]) => (selected = rows)"
          ><el-table-column
            type="selection"
            width="48"
            reserve-selection
            :selectable="(row: Candidate) => row.eligible"
          /><el-table-column label="候选" min-width="180"
            ><template #default="s">
              <div class="candidate-title">{{ s.row.title }}</div>
              <div class="row-meta">{{ formatSize(s.row.size) }} · {{ s.row.seeders }} 人做种</div>
              <a
                v-if="safeDetailUrl(s.row.detail_url)"
                class="candidate-detail-link"
                :href="safeDetailUrl(s.row.detail_url)"
                :aria-label="`在新标签页打开 ${s.row.title || `#${s.row.id}`} 的种子详情`"
                target="_blank"
                rel="noopener noreferrer"
                @click.stop
                >详情</a
              >
              <div class="candidate-badges">
                <el-tag v-if="s.row.official" size="small" type="success" effect="plain"
                  >官方</el-tag
                >
                <el-tag v-if="s.row.episode" size="small" type="warning" effect="plain"
                  >分集</el-tag
                >
                <el-tag v-if="s.row.previously_downloaded" size="small" type="info" effect="plain"
                  >已下载</el-tag
                >
              </div>
              <div v-if="s.row.targets?.length" class="candidate-targets">
                <el-tag
                  v-for="target in s.row.targets"
                  :key="target.site"
                  size="small"
                  effect="plain"
                  :type="candidateTargetStatus(target).type"
                >
                  {{ target.site }} · {{ candidateTargetStatus(target).label }}
                </el-tag>
              </div>
            </template></el-table-column
          ><el-table-column label="资格与原因" min-width="120"
            ><template #default="s"
              ><el-tag :type="candidateStatus(s.row).type">{{
                candidateStatus(s.row).label
              }}</el-tag>
              <div v-if="s.row.reasons?.length" class="row-meta">
                {{ s.row.reasons.join('；') }}
              </div>
            </template>
          </el-table-column></el-table
        >
      </div>
    </el-card>
    <div
      v-show="activeSection === 'records'"
      id="automation-records-panel"
      class="automation-records"
      role="tabpanel"
      aria-labelledby="automation-records-tab"
    >
      <el-card shadow="never" class="panel" :class="{ 'panel--collapsed': !recordsExpanded }"
        ><template #header>
          <div class="card-head">
            <AutomationDisclosure
              title="任务与运行记录"
              :summary="recordsSummary"
              :expanded="recordsExpanded"
              controls="automation-records"
              @toggle="recordsExpanded = !recordsExpanded"
            />
            <el-button size="small" :loading="refreshingRecords" @click="refreshRecords()"
              >刷新记录</el-button
            >
          </div>
        </template>
        <div id="automation-records" v-show="recordsExpanded">
          <el-tabs v-model="recordTab">
            <el-tab-pane label="下载任务" name="tasks">
              <el-table :data="tasks" empty-text="暂无任务" class="automation-table">
                <el-table-column label="种子与站点" min-width="170">
                  <template #default="{ row }">
                    <div class="candidate-title">{{ row.title }}</div>
                    <div class="row-meta">
                      {{ siteName(row.source) }} → {{ siteName(row.target) }}
                    </div>
                    <a
                      v-if="safeDetailUrl(row.source_detail_url)"
                      class="row-meta source-detail-link"
                      :href="safeDetailUrl(row.source_detail_url)"
                      target="_blank"
                      rel="noopener noreferrer"
                      :aria-label="`打开源站详情：${row.title || siteName(row.source)}`"
                    >
                      源站详情
                    </a>
                  </template>
                </el-table-column>
                <el-table-column label="进度与状态" min-width="145">
                  <template #default="{ row }">
                    <el-tag :type="taskStatus(row).type" effect="plain">{{
                      taskStatus(row).label
                    }}</el-tag>
                    <div v-if="row.message" class="row-meta">{{ row.message }}</div>
                  </template>
                </el-table-column>
                <el-table-column label="操作" min-width="105">
                  <template #default="{ row }">
                    <div class="record-actions">
                      <el-button
                        v-if="hasReviewTask(row)"
                        type="primary"
                        link
                        @click="openReviewTask(row.id)"
                      >
                        核对详情
                      </el-button>
                      <el-button
                        v-if="!hasReviewTask(row) && canRetry(row)"
                        :disabled="!pluginEnabled"
                        link
                        @click="retryTask(row)"
                      >
                        {{ row.state === 'waiting_target' ? '重新核对' : '重试' }}
                      </el-button>
                      <el-button
                        v-if="!hasReviewTask(row) && canReconcile(row)"
                        link
                        @click="reconcile(row)"
                        >提交核对链接</el-button
                      >
                      <el-link
                        v-if="!hasReviewTask(row) && safeDetailUrl(row.result_url)"
                        :href="safeDetailUrl(row.result_url)"
                        target="_blank"
                        rel="noopener noreferrer"
                        >目标详情</el-link
                      >
                      <el-button
                        v-if="!hasReviewTask(row) && row.can_delete"
                        :loading="deletingTaskID === row.id"
                        link
                        type="danger"
                        @click="deleteTask(row)"
                        >{{ deleteLabel(row) }}</el-button
                      >
                    </div>
                  </template>
                </el-table-column>
              </el-table>
            </el-tab-pane>
            <el-tab-pane label="运行记录" name="runs">
              <el-table :data="runs" empty-text="暂无运行" class="automation-table">
                <el-table-column label="运行" min-width="155">
                  <template #default="{ row }">
                    <div class="run-time">{{ formatRunTime(row.created_at) }}</div>
                    <div class="row-meta">{{ row.id }}</div>
                  </template>
                </el-table-column>
                <el-table-column label="状态与信息" min-width="180">
                  <template #default="{ row }">
                    <el-tag :type="runStatus(row).type" effect="plain">{{
                      runStatus(row).label
                    }}</el-tag>
                    <div v-if="row.next_retry_at && row.status === 'failed'" class="row-meta">
                      下次重试 {{ formatRunTime(row.next_retry_at) }}
                    </div>
                    <div v-if="row.next_batch_at" class="row-meta">
                      下批预计 {{ formatRunTime(row.next_batch_at) }}
                    </div>
                    <div v-if="row.message" class="row-meta">{{ row.message }}</div>
                  </template>
                </el-table-column>
              </el-table>
            </el-tab-pane>
            <el-tab-pane
              :label="reviewTasks.length ? `待核对 (${reviewTasks.length})` : '待核对'"
              name="review"
            >
              <div id="automation-review-panel" tabindex="-1" v-loading="reviewLoading">
                <el-alert
                  v-if="reviewError"
                  :title="reviewError"
                  type="error"
                  show-icon
                  :closable="false"
                />
                <ul v-if="reviewTasks.length" class="review-list">
                  <li
                    v-for="task in reviewTasks"
                    :id="`automation-review-${task.id}`"
                    :key="task.id"
                    :class="{ 'review-item--focused': focusedReviewId === task.id }"
                    class="review-item"
                    tabindex="-1"
                  >
                    <div class="review-item__content">
                      <div class="review-item__heading">
                        <strong>{{ task.title || `任务 ${task.id}` }}</strong>
                        <el-tag type="warning" effect="plain">{{ reviewLabel(task) }}</el-tag>
                      </div>
                      <p class="row-meta">
                        {{ siteName(task.source) }} → {{ siteName(task.target) }}
                      </p>
                      <p v-if="task.message" class="row-meta">{{ task.message }}</p>
                      <p v-if="reviewHint(task)" class="review-item__hint">
                        {{ reviewHint(task) }}
                      </p>
                    </div>
                    <input
                      v-if="reviewInfoHash(task)"
                      :id="`automation-review-hash-${task.id}`"
                      class="review-item__hash"
                      aria-label="qB 种子哈希"
                      spellcheck="false"
                      readonly
                      :value="reviewInfoHash(task)"
                    />
                    <div class="review-item__actions">
                      <a
                        v-if="safeDetailUrl(task.source_detail_url)"
                        :href="safeDetailUrl(task.source_detail_url)"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="review-action-link"
                      >
                        源站种子
                      </a>
                      <router-link
                        v-if="safeMaintenanceUrl(task.review_url)"
                        :to="safeMaintenanceUrl(task.review_url)"
                        class="review-action-link"
                      >
                        {{ maintenanceActionLabel(task) }}
                      </router-link>
                      <a
                        v-if="safeDetailUrl(task.result_url)"
                        :href="safeDetailUrl(task.result_url)"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="review-action-link"
                      >
                        目标站种子
                      </a>
                      <a
                        v-else-if="reviewTargetSiteUrl(task)"
                        :href="reviewTargetSiteUrl(task)"
                        target="_blank"
                        rel="noopener noreferrer"
                        class="review-action-link"
                      >
                        打开目标站
                      </a>
                      <el-button v-if="reviewInfoHash(task)" @click="copyReviewHash(task)">
                        复制哈希
                      </el-button>
                      <el-button
                        v-if="task.state === 'waiting_target' || task.state === 'media_review'"
                        :disabled="!pluginEnabled"
                        @click="retryTask(task)"
                      >
                        {{ task.state === 'media_review' ? '重试' : '重新核对' }}
                      </el-button>
                      <el-button v-if="canReconcile(task)" type="primary" @click="reconcile(task)">
                        提交核对链接
                      </el-button>
                      <el-button
                        v-if="task.can_confirm_unpublished === true"
                        :loading="confirmingUnpublishedTaskID === task.id"
                        type="warning"
                        @click="confirmUnpublished(task)"
                      >
                        确认未发布
                      </el-button>
                      <el-button
                        v-if="task.can_delete"
                        :loading="deletingTaskID === task.id"
                        class="review-delete"
                        type="danger"
                        link
                        @click="deleteTask(task)"
                      >
                        {{ deleteLabel(task) }}
                      </el-button>
                    </div>
                  </li>
                </ul>
                <p v-else-if="!reviewLoading && !reviewError" class="review-empty">
                  目前没有需要人工处理的任务。
                </p>
              </div>
            </el-tab-pane>
          </el-tabs>
        </div>
      </el-card>
    </div>
  </section>
</template>
<script setup lang="ts">
import axios from 'axios'
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { Search, Setting, Tickets, Timer } from '@element-plus/icons-vue'
import { useRoute } from 'vue-router'
import AutomationDisclosure from './AutomationDisclosure.vue'
import AutomationMonthlyCleanup from './AutomationMonthlyCleanup.vue'

const props = defineProps<{ pluginEnabled: boolean }>()
const route = useRoute()

type WorkflowSection = 'rules' | 'candidates' | 'records'
const activeSection = ref<WorkflowSection>('rules')

type Site = { id: string; name: string; baseURL: string }
type DownloadCategory = { name: string; save_path: string }
type DownloadOptions = {
  categories: DownloadCategory[]
  default_save_path: string
  tags?: string[]
  tags_error?: string
  categories_error?: string
}
type Candidate = {
  id: string
  title: string
  detail_url?: string
  size: number
  seeders: number
  official?: boolean
  episode?: boolean
  previously_downloaded?: boolean
  duplicate_known?: boolean
  duplicate?: boolean
  eligible: boolean
  reasons: string[]
  targets?: { site: string; eligible: boolean; reasons?: string[] }[]
}
type PreviewSnapshot = {
  candidates: Candidate[]
  settings?: Record<string, unknown>
  previewed_at?: number
  source_digest?: string | null
  target_digest?: string | null
}
type ReviewKind =
  | 'source_add_unknown'
  | 'target_publish_unknown'
  | 'target_seeding_check'
  | 'target_duplicate_check'
  | 'screenshot_review'
  | 'media_review'
  | 'result_unknown'
type AutomationTask = {
  id: string
  state: string
  title?: string
  source?: string
  target?: string
  message?: string
  review_url?: string
  source_detail_url?: string
  review_kind?: ReviewKind
  info_hash?: string
  publish_attempted?: boolean
  can_delete?: boolean
  result_url?: string
  can_confirm_unpublished?: boolean
  updated_at: number
}
type StatusBadge = {
  label: string
  type: 'primary' | 'success' | 'warning' | 'info' | 'danger'
}
type AutomationRun = {
  id: string
  status: string
  message?: string
  created_at?: number
  next_batch_at?: number
  next_retry_at?: number
  month?: string
  scheduled?: boolean
}
const safeDetailUrl = (value?: string): string => {
  if (!value) return ''
  try {
    const url = new URL(value)
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) return ''
    return url.href
  } catch {
    return ''
  }
}
const safeMaintenanceUrl = (value?: string): string => {
  if (!value?.startsWith('/seed-maintenance?')) return ''
  try {
    const url = new URL(value, window.location.origin)
    return url.origin === window.location.origin &&
      url.pathname === '/seed-maintenance' &&
      url.searchParams.get('torrent_id') &&
      url.searchParams.get('site_name')
      ? url.pathname + url.search
      : ''
  } catch {
    return ''
  }
}
const candidateStatus = (candidate: Candidate): StatusBadge => {
  if (candidate.eligible) return { label: '可处理', type: 'success' }
  if (candidate.duplicate_known && candidate.duplicate) return { label: '目标已存在', type: 'info' }
  if (candidate.reasons?.includes('目标查重未知')) return { label: '查重待核对', type: 'warning' }
  return { label: '跳过', type: 'info' }
}
const candidateTargetStatus = (target: NonNullable<Candidate['targets']>[number]): StatusBadge => {
  if (target.eligible) return { label: '可处理', type: 'success' }
  if (target.reasons?.some((reason) => reason.includes('未知') || reason.includes('待核对')))
    return { label: '待核对', type: 'warning' }
  return { label: target.reasons?.[0] || '跳过', type: 'info' }
}
const taskBadges: Record<string, StatusBadge> = {
  reserved: { label: '待下载', type: 'info' },
  downloading: { label: '下载中', type: 'primary' },
  preparing: { label: '准备资料', type: 'primary' },
  waiting_batch: { label: '等待本批下载完成', type: 'warning' },
  duplicate_cleanup: { label: '处理重复下载', type: 'info' },
  waiting_media: { label: '待补资料', type: 'warning' },
  media_review: { label: '媒体待核对', type: 'warning' },
  waiting_target: { label: '查重待核对', type: 'warning' },
  ready: { label: '资料已齐', type: 'info' },
  queued_publish: { label: '待发布', type: 'info' },
  publishing: { label: '发布中', type: 'primary' },
  published: { label: '已发布待做种', type: 'primary' },
  seeding: { label: '做种校验中', type: 'primary' },
  reconciling: { label: '正在核对', type: 'primary' },
  succeeded: { label: '已发布并做种', type: 'success' },
  already_exists: { label: '已存在', type: 'info' },
  needs_review: { label: '结果待核对', type: 'warning' },
  cancelled: { label: '已取消', type: 'info' },
  deleting: { label: '删除待确认', type: 'warning' },
  deleted: { label: '已删除', type: 'info' },
  skipped_media: { label: '已跳过', type: 'info' },
  failed: { label: '失败', type: 'danger' },
}
const taskStatus = (task: AutomationTask): StatusBadge =>
  taskBadges[task.state] ?? { label: task.state || '未知', type: 'info' }
const runBadges: Record<string, StatusBadge> = {
  queued: { label: '待扫描', type: 'info' },
  scanning: { label: '扫描中', type: 'primary' },
  batch_active: { label: '批次处理中', type: 'primary' },
  completed: { label: '已完成', type: 'success' },
  paused: { label: '已暂停', type: 'warning' },
  failed: { label: '失败', type: 'danger' },
  waiting_quota: { label: '等待名额', type: 'warning' },
}
const runStatus = (run: AutomationRun): StatusBadge => {
  if (run.status === 'failed' && run.next_retry_at) return { label: '等待重试', type: 'warning' }
  return run.next_batch_at && run.status === 'batch_active'
    ? { label: '批次间隔', type: 'warning' }
    : (runBadges[run.status] ?? { label: run.status || '未知', type: 'info' })
}
const deletingTaskID = ref('')
const confirmingUnpublishedTaskID = ref('')
const deleteLabel = (task: AutomationTask) => (task.state === 'deleting' ? '核对删除' : '删除')
const canRetry = (task: AutomationTask) =>
  !task.publish_attempted && (task.state === 'waiting_target' || task.state === 'failed')
const canReconcile = (task: AutomationTask) =>
  task.publish_attempted === true &&
  ['needs_review', 'published', 'seeding', 'reconciling'].includes(task.state)
const loading = ref(false),
  refreshingRecords = ref(false),
  saving = ref(false),
  previewing = ref(false),
  previewProgress = ref('正在提交预览'),
  running = ref(false),
  error = ref(''),
  previewError = ref(''),
  sites = ref<Site[]>([]),
  downloaders = ref<{ id: string; name: string }[]>([]),
  candidates = ref<Candidate[]>([]),
  hasPreview = ref(false),
  previewedAt = ref<number | null>(null),
  previewSettings = ref<Record<string, unknown> | null>(null),
  previewSourceDigest = ref<string | null | undefined>(undefined),
  previewTargetDigest = ref<string | null | undefined>(undefined),
  savedSourceSite = ref(''),
  savedTargetSite = ref(''),
  savedTargetSites = ref<string[]>([]),
  savedBatchInterval = ref(0),
  savedRulesEnabled = ref<boolean | null>(null),
  savedMonthlyLimit = ref<number | null>(null),
  savedRulePayload = ref<string | null>(null),
  selected = ref<Candidate[]>([]),
  tasks = ref<AutomationTask[]>([]),
  reviewTasks = ref<AutomationTask[]>([]),
  reviewLoading = ref(false),
  reviewError = ref(''),
  rulesExpanded = ref(true),
  previewExpanded = ref(true),
  recordsExpanded = ref(true),
  runs = ref<AutomationRun[]>([]),
  recordTab = ref<'tasks' | 'runs' | 'review'>('tasks'),
  focusedReviewId = ref(''),
  now = ref(Date.now()),
  quota = ref<Record<string, unknown>>({})
let previewRequestId = 0
let previewTimer: ReturnType<typeof setTimeout> | undefined
type PreviewJob = {
  id: string
  status: 'running' | 'succeeded' | 'failed'
  message?: string
  progress_text?: string
  previewed_at?: number
}
let reviewRequest: Promise<void> | undefined
let reviewTimer: ReturnType<typeof setInterval> | undefined
let runTimer: ReturnType<typeof setInterval> | undefined
let countdownTimer: ReturnType<typeof setInterval> | undefined
let runPolling = false
const form = reactive({
  enabled: false,
  auto_publish: false,
  schedule_enabled: false,
  schedule_day: 1,
  schedule_time: '02:00',
  timezone: 'Asia/Shanghai',
  monthly_limit: 6,
  batch_size: 20,
  batch_interval_seconds: 0,
  duplicate_action: 'keep',
  duplicate_directory: '',
  min_size_gib: 1,
  max_size_gib: 10,
  min_seeders: 3,
  prefer_official: true,
  target_absent_priority: true,
  source_site: '',
  target_site: '',
  target_sites: [] as string[],
  downloader_id: '',
  save_path: '',
  source_download_category: '',
  source_use_category_path: false,
  target_tags: '',
  target_category: '',
  target_save_path: '',
})
const minLeechers = ref(0),
  reserveSpace = ref(0)
const downloadCategories = ref<DownloadCategory[]>([])
const downloadTags = ref<string[]>([])
const downloadTagsError = ref('')
const splitTags = (value: string) => value.split(',').map((tag) => tag.trim()).filter(Boolean)
const selectedTargetTags = computed({
  get: () => splitTags(form.target_tags || ''),
  set: (tags: string[]) => {
    form.target_tags = [...new Set(tags.flatMap(splitTags))].join(',')
  },
})
const defaultSavePath = ref('')
const downloadOptionsLoading = ref(false)
const downloadOptionsError = ref('')
let downloadOptionsRequest: AbortController | undefined
const selectedCategoryPath = computed(
  () =>
    downloadCategories.value.find((category) => category.name === form.source_download_category)
      ?.save_path ?? '',
)
const downloadCategoryOptions = computed(() => {
  const saved = form.source_download_category
  if (!saved || downloadCategories.value.some((category) => category.name === saved)) {
    return downloadCategories.value
  }
  return [{ name: saved, save_path: '' }, ...downloadCategories.value]
})
const downloadCategoriesEmptyText = computed(() => {
  if (downloadOptionsLoading.value) return '正在读取 qB 分类'
  if (downloadOptionsError.value) return '无法读取 qB 分类'
  return downloadCategories.value.length ? '没有匹配的分类' : 'qB 尚未配置分类'
})
const clearDownloadCategory = () => {
  form.source_download_category = ''
  form.source_use_category_path = false
}
const onDownloadCategoryChange = (category: string) => {
  if (!category) clearDownloadCategory()
}
const loadDownloadOptions = async () => {
  downloadOptionsRequest?.abort()
  downloadOptionsRequest = undefined
  downloadOptionsError.value = ''
  downloadOptionsLoading.value = false
  downloadCategories.value = []
  downloadTags.value = []
  downloadTagsError.value = ''
  defaultSavePath.value = ''
  if (!form.downloader_id || !rulesExpanded.value || activeSection.value !== 'rules') return

  const controller = new AbortController()
  downloadOptionsRequest = controller
  downloadOptionsLoading.value = true
  try {
    const { data } = await axios.get<DownloadOptions>('/api/automation/download-options', {
      params: { downloader_id: form.downloader_id },
      signal: controller.signal,
    })
    if (downloadOptionsRequest !== controller) return
    downloadCategories.value = data.categories ?? []
    downloadTags.value = data.tags ?? []
    downloadTagsError.value = data.tags_error ?? ''
    downloadOptionsError.value = data.categories_error ?? ''
    defaultSavePath.value = data.default_save_path ?? ''
  } catch {
    if (downloadOptionsRequest === controller && !controller.signal.aborted) {
      downloadOptionsError.value = '读取 qB 下载选项失败。'
      downloadTagsError.value = '标签读取失败，可手动输入'
    }
  } finally {
    if (downloadOptionsRequest === controller) {
      downloadOptionsLoading.value = false
      downloadOptionsRequest = undefined
    }
  }
}
watch([() => form.downloader_id, rulesExpanded, activeSection], () => void loadDownloadOptions())
const isZmptSource = computed(() => {
  const source = sites.value.find((site) => site.id === form.source_site)
  if (!source?.baseURL) return form.source_site === 'zmpt'
  try {
    const url = new URL(source.baseURL)
    return url.protocol === 'https:' && url.host === 'zmpt.cc'
  } catch {
    return false
  }
})
const rulesActive = computed(() => props.pluginEnabled && savedRulesEnabled.value === true)
const batchIntervalDirty = computed(
  () => isZmptSource.value && form.batch_interval_seconds !== savedBatchInterval.value,
)
const runDisabledReason = computed(() => {
  if (!props.pluginEnabled) return '启用插件后可运行计划。'
  if (batchIntervalDirty.value) return '请先保存新的批次间隔。'
  if (!form.enabled || !savedRulesEnabled.value) return '允许运行规则并保存后可执行计划。'
  return ''
})
const syncTargetSites = () => {
  form.target_sites = [...new Set(form.target_sites.filter((site) => site !== form.source_site))]
  form.target_site = form.target_sites[0] ?? ''
}
watch(
  () => form.source_site,
  () => syncTargetSites(),
)
const formatSize = (value: unknown) => {
  const bytes = Number(value)
  if (!Number.isFinite(bytes) || bytes <= 0) return '未知'
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  const index = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1)
  const amount = bytes / 1024 ** index
  return `${amount.toFixed(index >= 3 ? 2 : 1)} ${units[index]}`
}
const formatPreviewTime = (value: number | null) => {
  if (!value || !Number.isFinite(value)) return '时间未知'
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}
const formatRunTime = (value?: number) => formatPreviewTime(value ?? null)
const nextBatch = computed(() =>
  runs.value.reduce<number | null>((earliest, run) => {
    const timestamp = run.next_batch_at
    if (run.status !== 'batch_active' || !timestamp || !Number.isFinite(timestamp) || timestamp < 0)
      return earliest
    return earliest === null ? timestamp : Math.min(earliest, timestamp)
  }, null),
)
const waitingQuotaRun = computed(() => {
  const month = String(quota.value.month ?? '')
  if (!/^\d{4}-\d{2}$/.test(month)) return null
  return (
    runs.value.find(
      (run) => run.scheduled === true && run.month === month && run.status === 'waiting_quota',
    ) ?? null
  )
})
const batchCountdown = (timestamp: number) => {
  const seconds = Math.ceil((timestamp - now.value) / 1000)
  if (seconds <= 0) return '等待下批开始'
  if (seconds >= 3600) return `批次间隔 · 剩余 ${Math.ceil(seconds / 60)} 分钟`
  if (seconds >= 60) return `批次间隔 · 剩余 ${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`
  return `批次间隔 · 剩余 ${seconds} 秒`
}
const previewSnapshotKey = (preview: PreviewSnapshot) =>
  JSON.stringify({
    candidates: preview.candidates,
    settings: preview.settings ?? null,
    source_digest: preview.source_digest,
    target_digest: preview.target_digest,
  })
const applyPreview = (preview: PreviewSnapshot | null) => {
  hasPreview.value = preview !== null
  candidates.value = preview?.candidates || []
  previewedAt.value = preview?.previewed_at || null
  previewSettings.value = preview?.settings || null
  previewSourceDigest.value = preview?.source_digest
  previewTargetDigest.value = preview?.target_digest
  selected.value = []
}
const showSnapshot = (snapshot: PreviewSnapshot | null) => {
  if (!snapshot) return applyPreview(null)
  if (!Array.isArray(snapshot.candidates)) throw new Error('预览结果无效')
  const current = {
    candidates: candidates.value,
    settings: previewSettings.value ?? undefined,
    source_digest: previewSourceDigest.value,
    target_digest: previewTargetDigest.value,
  }
  if (
    hasPreview.value &&
    snapshot.previewed_at === previewedAt.value &&
    previewSnapshotKey(snapshot) === previewSnapshotKey(current)
  ) return
  applyPreview(snapshot)
}
const followPreview = (job: PreviewJob, requestId: number) => {
  previewing.value = true
  previewError.value = ''
  previewProgress.value = [job.message, job.progress_text].filter(Boolean).join(' · ') || '后台预览中'
  previewTimer = setTimeout(() => void readPreview(requestId, job.id), 3000)
}
const readPreview = async (requestId: number, expectedID?: string, failures = 0) => {
  if (requestId !== previewRequestId) return
  try {
    const { data } = await axios.get('/api/automation/preview', { timeout: 15000 })
    if (requestId !== previewRequestId) return
    if (!data?.success) throw new Error('预览读取失败')
    const job: PreviewJob | null = data.job
    const snapshot: PreviewSnapshot | null = data.preview
    if (job?.status === 'running') {
      if (!hasPreview.value && snapshot) showSnapshot(snapshot)
      followPreview(job, requestId)
      return
    }
    previewing.value = false
    if (job?.status === 'succeeded' && (!snapshot || job.previewed_at !== snapshot.previewed_at))
      throw new Error('预览结果尚未同步')
    showSnapshot(snapshot)
    if (expectedID && !job) previewError.value = '预览已中断，请重试'
    else if (job?.status === 'failed') previewError.value = job.message || '预览失败，请重试'
    else {
      previewError.value = ''
      if (expectedID && job?.id === expectedID && job.status === 'succeeded')
        ElMessage.success('预览完成，共 ' + candidates.value.length + ' 个候选')
    }
  } catch {
    if (requestId !== previewRequestId) return
    if (failures < 3) {
      previewProgress.value = '正在重新获取预览状态'
      previewTimer = setTimeout(() => void readPreview(requestId, expectedID, failures + 1), 5000)
      return
    }
    previewing.value = false
    previewError.value = '暂时无法获取预览状态，请刷新查看'
  }
}
const restorePreview = () => {
  if (!previewing.value) {
    clearTimeout(previewTimer)
    return readPreview(++previewRequestId)
  }
}
const siteName = (id?: string) => sites.value.find((site) => site.id === id)?.name || id || '未设置'
const rulesSummary = computed(() => {
  const targets = form.target_sites.map(siteName)
  return `${siteName(form.source_site)} → ${targets.length ? targets.join('、') : '未设置目标站'}`
})
const reviewTaskIds = computed(() => new Set(reviewTasks.value.map((task) => task.id)))
const hasReviewTask = (task: AutomationTask) =>
  task.state === 'needs_review' ||
  task.state === 'waiting_target' ||
  task.state === 'media_review' ||
  reviewTaskIds.value.has(task.id)
const reviewKind = (task: AutomationTask): ReviewKind => {
  if (task.review_kind) return task.review_kind
  if (task.state === 'waiting_media') return 'screenshot_review'
  if (task.state === 'media_review') return 'media_review'
  if (task.state === 'waiting_target') return 'target_duplicate_check'
  return task.publish_attempted ? 'target_publish_unknown' : 'result_unknown'
}
const reviewLabels: Record<ReviewKind, string> = {
  source_add_unknown: 'qB 添加待核对',
  target_publish_unknown: '发布结果待核对',
  target_seeding_check: '已发布 · 补种待核对',
  target_duplicate_check: '目标站查重待核对',
  screenshot_review: '截图待确认',
  media_review: '媒体待核对',
  result_unknown: '结果待核对',
}
const reviewLabel = (task: AutomationTask) =>
  reviewLabels[reviewKind(task)] || taskStatus(task).label
const maintenanceActionLabel = (task: AutomationTask) => {
  if (task.state === 'waiting_media') return '核对截图'
  if (task.state === 'media_review') return '核对资料'
  return '打开种子维护'
}
const reviewInfoHash = (task: AutomationTask) =>
  ['source_add_unknown', 'target_seeding_check', 'media_review'].includes(reviewKind(task)) &&
  /^[a-f0-9]{40}$/i.test(task.info_hash ?? '')
    ? (task.info_hash ?? '')
    : ''
const reviewTargetSiteUrl = (task: AutomationTask) =>
  ['target_duplicate_check', 'target_publish_unknown', 'target_seeding_check'].includes(
    reviewKind(task),
  )
    ? safeDetailUrl(sites.value.find((site) => site.id === task.target)?.baseURL)
    : ''
const reviewHint = (task: AutomationTask) => {
  switch (reviewKind(task)) {
    case 'source_add_unknown':
      return reviewInfoHash(task)
        ? '在 qB 里按此哈希查找任务，并核对保存目录。'
        : '在 qB 里按种名查找任务，并核对保存目录。'
    case 'target_publish_unknown':
      return safeDetailUrl(task.result_url)
        ? '打开目标站种子确认内容，也可以提交详情链接让 StarPT 核对。'
        : '在目标站按种名查找。找到后，用「提交核对链接」登记详情页。'
    case 'target_seeding_check':
      return reviewInfoHash(task)
        ? '目标站已确认发布。复制目标哈希，在 qB 核对做种任务。'
        : '目标站已确认发布。打开目标种子详情，在 qB 核对做种任务。'
    case 'target_duplicate_check':
      return '核对目标站是否已有这条种子，或用「重新核对」再次查询。'
    case 'screenshot_review':
      return safeMaintenanceUrl(task.review_url) ? '打开种子维护，核对并确认截图。' : ''
    case 'media_review':
      return '在 qB 删除前请核对其他目标。'
    default:
      return ''
  }
}
const copyReviewHash = async (task: AutomationTask) => {
  const hash = reviewInfoHash(task)
  if (!hash) return
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(hash)
      ElMessage.success('已复制种子哈希')
      return
    }
  } catch {
    // 剪贴板不可用时选中已显示的哈希。
  }
  const input = document.getElementById(`automation-review-hash-${task.id}`)
  if (!(input instanceof HTMLInputElement)) return
  input.focus({ preventScroll: true })
  input.select()
  try {
    if (document.execCommand('copy')) {
      ElMessage.success('已复制种子哈希')
      return
    }
  } catch {
    // 保留选区，供用户手动复制。
  }
  ElMessage.info('已选中哈希，可以手动复制')
}
const eligibleCount = computed(
  () => candidates.value.filter((candidate) => candidate.eligible).length,
)
const candidateSummary = computed(() =>
  hasPreview.value
    ? `${candidates.value.length} 个候选 · ${eligibleCount.value} 个可选 · 已选 ${selected.value.length} 个`
    : '暂无预览结果',
)
const recordsSummary = computed(
  () =>
    `下载任务 ${tasks.value.length} 条 · 运行记录 ${runs.value.length} 条 · 待核对 ${reviewTasks.value.length} 条`,
)
const workflowTabs = computed(() => [
  {
    id: 'rules' as const,
    icon: Setting,
    label: '自动化规则',
    summary: '调整来源、筛选与计划',
  },
  {
    id: 'candidates' as const,
    icon: Search,
    label: '候选预览',
    summary: previewing.value ? '后台预览中' : hasPreview.value ? `${eligibleCount.value} 个可选` : '查看符合条件的资源',
  },
  {
    id: 'records' as const,
    icon: Tickets,
    label: '任务与记录',
    summary: reviewTasks.value.length
      ? `${reviewTasks.value.length} 条待核对`
      : '查看任务与批次状态',
  },
])
const scrollToPanel = async (id: string, block: ScrollLogicalPosition = 'start') => {
  await nextTick()
  const target = document.getElementById(id)
  if (!target) return
  target.focus({ preventScroll: true })
  target.scrollIntoView({
    behavior: window.matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth',
    block,
  })
}
const selectSection = (section: WorkflowSection) => {
  activeSection.value = section
  if (section === 'rules') rulesExpanded.value = true
  if (section === 'candidates') previewExpanded.value = true
  if (section === 'records') recordsExpanded.value = true
}
const onSectionKeydown = (event: KeyboardEvent, section: WorkflowSection) => {
  const tabs = workflowTabs.value
  const index = tabs.findIndex((tab) => tab.id === section)
  let nextIndex: number
  switch (event.key) {
    case 'ArrowRight':
      nextIndex = (index + 1) % tabs.length
      break
    case 'ArrowLeft':
      nextIndex = (index - 1 + tabs.length) % tabs.length
      break
    case 'Home':
      nextIndex = 0
      break
    case 'End':
      nextIndex = tabs.length - 1
      break
    default:
      return
  }
  const next = tabs[nextIndex]
  if (!next) return
  event.preventDefault()
  selectSection(next.id)
  document.getElementById(`automation-${next.id}-tab`)?.focus({ preventScroll: true })
}
const showReviewTab = (id: string) => {
  selectSection('records')
  recordTab.value = 'review'
  focusedReviewId.value = id
}
const revealReview = async (id: string) => {
  await nextTick()
  const taskId = id && reviewTaskIds.value.has(id) ? `automation-review-${id}` : ''
  await scrollToPanel(taskId || 'automation-review-panel', taskId ? 'center' : 'start')
}
const openReviewTask = async (id: string) => {
  showReviewTab(id)
  if (!reviewTaskIds.value.has(id)) await loadReviewTasks()
  if (
    activeSection.value === 'records' &&
    recordTab.value === 'review' &&
    focusedReviewId.value === id
  ) {
    await revealReview(id)
  }
}
const showRunRecords = () => {
  selectSection('records')
  recordTab.value = 'runs'
}
const openQuotaStatus = async () => {
  if (waitingQuotaRun.value) await loadReviewTasks()
  if (waitingQuotaRun.value && reviewTasks.value.length) {
    showReviewTab('')
    void revealReview('')
  } else {
    showRunRecords()
    void scrollToPanel('automation-records-panel')
  }
}
const readRunSummary = () =>
  axios.get('/api/automation/runs', { params: { summary: 1 }, timeout: 15_000 })
const load = async () => {
  loading.value = true
  error.value = ''
  void restorePreview()
  try {
    const [s, t, r, p, d] = await Promise.all([
      axios.get('/api/automation/settings'),
      axios.get('/api/automation/tasks'),
      readRunSummary(),
      axios.get('/api/site-profiles'),
      axios.get('/api/settings'),
    ])
    Object.assign(form, s.data.settings || {})
    form.source_download_category = s.data.settings?.source_download_category ?? ''
    form.source_use_category_path = s.data.settings?.source_use_category_path ?? false
    form.batch_interval_seconds = s.data.settings?.batch_interval_seconds ?? 0
    savedBatchInterval.value = form.batch_interval_seconds
    savedMonthlyLimit.value = s.data.settings?.monthly_limit ?? null
    savedRulesEnabled.value = s.data.settings?.enabled ?? false
    const configuredTargets = s.data.settings?.target_sites
    form.target_sites = Array.isArray(configuredTargets)
      ? configuredTargets.map(String)
      : s.data.settings?.target_site
        ? [String(s.data.settings.target_site)]
        : []
    syncTargetSites()
    savedSourceSite.value = String(s.data.settings?.source_site ?? '')
    savedTargetSite.value = String(s.data.settings?.target_site ?? '')
    savedTargetSites.value = [...form.target_sites]
    minLeechers.value = s.data.settings?.min_leechers ?? 0
    reserveSpace.value = s.data.settings?.reserve_space_gib ?? 0
    savedRulePayload.value = JSON.stringify(payload())
    quota.value = s.data.quota || {}
    tasks.value = t.data.tasks || []
    await loadReviewTasks()
    runs.value = r.data.runs || []
    sites.value = (p.data.sites || []).map((x: Record<string, unknown>) => ({
      id: String(x.id ?? ''),
      name: String(x.name ?? x.id ?? ''),
      baseURL: String(x.base_url ?? ''),
    }))
    downloaders.value = (d.data.downloaders || []).map((x: Record<string, unknown>) => ({
      id: String(x.id ?? ''),
      name: String(x.name ?? x.id ?? ''),
    }))
  } catch (e) {
    error.value = axios.isAxiosError(e)
      ? e.response?.data?.message || e.response?.data?.error || e.message
      : '加载设置失败'
  } finally {
    loading.value = false
  }
}
const refreshRecords = async (refreshReview = false) => {
  refreshingRecords.value = true
  try {
    const [t, r] = await Promise.all([axios.get('/api/automation/tasks'), readRunSummary()])
    tasks.value = t.data.tasks || []
    await loadReviewTasks(refreshReview)
    runs.value = r.data.runs || []
    quota.value = t.data.quota || quota.value
    void restorePreview()
  } catch (e) {
    ElMessage.error(
      axios.isAxiosError(e)
        ? e.response?.data?.message || e.response?.data?.error || e.message
        : '刷新记录失败',
    )
  } finally {
    refreshingRecords.value = false
  }
}
const pollRuns = async () => {
  if (
    document.hidden ||
    !props.pluginEnabled ||
    runPolling ||
    loading.value ||
    refreshingRecords.value ||
    running.value
  )
    return
  runPolling = true
  const previous = runs.value
  const waiting = waitingQuotaRun.value?.id
  try {
    const response = await readRunSummary()
    if (runs.value === previous && Array.isArray(response.data?.runs)) {
      runs.value = response.data.runs
      quota.value = response.data.quota ?? quota.value
      now.value = Date.now()
      if (waiting !== waitingQuotaRun.value?.id) await loadReviewTasks()
    }
  } catch {
    // Keep the most recent records on incidental polling errors.
  } finally {
    runPolling = false
  }
}
const loadReviewTasks = (force = false): Promise<void> => {
  if (reviewRequest && !force) return reviewRequest
  if (reviewRequest && force) return reviewRequest.then(() => loadReviewTasks())
  reviewLoading.value = true
  reviewError.value = ''
  reviewRequest = axios
    .get('/api/automation/tasks', { params: { review: 1 }, timeout: 15_000 })
    .then((response) => {
      if (!Array.isArray(response.data?.tasks)) throw new Error('待核对任务格式无效')
      reviewTasks.value = response.data.tasks
    })
    .catch((e) => {
      reviewError.value = axios.isAxiosError(e)
        ? e.response?.data?.message || e.response?.data?.error || e.message
        : '待核对任务加载失败'
    })
    .finally(() => {
      reviewLoading.value = false
      reviewRequest = undefined
    })
  return reviewRequest
}
const payload = () => ({
  ...form,
  target_site: form.target_sites[0] ?? '',
  target_sites: [...form.target_sites],
  min_leechers: minLeechers.value,
  reserve_space_gib: reserveSpace.value,
})
const ruleDraftDirty = computed(
  () => savedRulePayload.value !== null && JSON.stringify(payload()) !== savedRulePayload.value,
)
const previewRulesChanged = computed(() => {
  const previous = previewSettings.value
  if (!previous) return false
  const current = {
    source_site: form.source_site,
    target_site: form.target_site,
    target_sites: [...form.target_sites],
    min_size_gib: form.min_size_gib,
    max_size_gib: form.max_size_gib,
    min_seeders: form.min_seeders,
    min_leechers: minLeechers.value,
    monthly_limit: form.monthly_limit,
    downloader_id: form.downloader_id,
  }
  return Object.entries(current).some(([key, value]) => {
    const oldValue = previous[key]
    if (oldValue === undefined || oldValue === null) return false
    return String(oldValue) !== String(value)
  })
})
const previewSitesMismatch = computed(() => {
  const previous = previewSettings.value
  if (!previous?.source_site || !previous?.target_site) return true
  const previewTargets = Array.isArray(previous.target_sites)
    ? previous.target_sites.map(String)
    : [String(previous.target_site)]
  return (
    String(previous.source_site) !== savedSourceSite.value ||
    String(previous.target_site) !== savedTargetSite.value ||
    JSON.stringify(previewTargets) !== JSON.stringify(savedTargetSites.value)
  )
})
const save = async () => {
  if (!form.source_site || !form.target_sites.length)
    return ElMessage.warning('请选择不同的源站和目标站')
  if (form.target_sites.includes(form.source_site))
    return ElMessage.warning('目标站不能包含所选源站')
  if (form.enabled && !form.downloader_id)
    return ElMessage.warning('启用模块前请选择下载器')
  if (form.source_use_category_path && !form.source_download_category)
    return ElMessage.warning('请先选择源种下载分类')
  if (
    form.source_use_category_path &&
    !selectedCategoryPath.value &&
    downloadCategories.value.some((category) => category.name === form.source_download_category)
  )
    return ElMessage.warning('所选分类没有可用的保存目录，请取消使用分类目录或选择其他分类')
  if (form.min_size_gib <= 0 || form.max_size_gib <= 0)
    return ElMessage.warning('单种体积范围必须大于零')
  if (form.min_size_gib > form.max_size_gib) return ElMessage.warning('最小体积不能大于最大体积')
  const interval = form.batch_interval_seconds
  if (!Number.isInteger(interval) || interval < 0 || interval > 2147483647)
    return ElMessage.warning('批次间隔须为非负整数秒')
  saving.value = true
  try {
    await axios.put('/api/automation/settings', payload())
    ElMessage.success('规则已保存')
    await load()
  } catch (e) {
    ElMessage.error(
      axios.isAxiosError(e)
        ? e.response?.data?.message || e.response?.data?.error || e.message
        : '保存失败',
    )
  } finally {
    saving.value = false
  }
}
const preview = async () => {
  if (previewing.value) return
  previewExpanded.value = true
  previewError.value = ''
  previewProgress.value = '正在提交预览'
  previewing.value = true
  const requestId = ++previewRequestId
  try {
    const { data } = await axios.post('/api/automation/preview', payload(), { timeout: 15000 })
    if (requestId !== previewRequestId) return
    if (!data?.success || !data.job?.id) throw new Error(data?.message || '预览提交失败')
    if (data.job.status === 'running') followPreview(data.job, requestId)
    else await readPreview(requestId, data.job.id)
  } catch (e) {
    if (requestId !== previewRequestId) return
    if (axios.isAxiosError(e) && e.response?.status === 409 && e.response.data?.job?.id) {
      previewing.value = false
      previewError.value = '其他规则正在预览，完成后可重试'
      return
    }
    previewing.value = false
    previewError.value = axios.isAxiosError(e)
      ? e.response?.data?.message || e.response?.data?.error || e.message
      : e instanceof Error ? e.message : '预览提交失败'
  }
}
const runRequest = async (
  ids?: string[],
  previewSites?: {
    source_site: string
    target_site: string
    source_digest?: string | null
    target_digest?: string | null
  },
) => {
  if (!props.pluginEnabled || running.value) return
  if (batchIntervalDirty.value) return ElMessage.warning('请先保存新的批次间隔')
  running.value = true
  try {
    const r = await axios.post(
      '/api/automation/runs',
      ids
        ? {
            selected_ids: ids,
            enqueue: true,
            preview_source_site: previewSites?.source_site,
            preview_target_site: previewSites?.target_site,
            preview_source_digest: previewSites?.source_digest,
            preview_target_digest: previewSites?.target_digest,
          }
        : {},
    )
    tasks.value = [...(r.data.tasks || []), ...tasks.value]
    runs.value = [r.data.run, ...runs.value].filter(Boolean)
    ElMessage.success(r.data.run?.message || '已提交')
    await load()
    showRunRecords()
  } catch (e) {
    ElMessage.error(
      axios.isAxiosError(e)
        ? e.response?.data?.message || e.response?.data?.error || e.message
        : '提交失败',
    )
  } finally {
    running.value = false
  }
}
const run = () => runRequest()
const enqueueSelected = () => {
  const snapshotSettings = previewSettings.value
  if (previewing.value || running.value || !selected.value.length || previewSitesMismatch.value || !snapshotSettings)
    return
  return runRequest(
    selected.value.map((x) => x.id),
    {
      source_site: String(snapshotSettings.source_site),
      target_site: String(snapshotSettings.target_site),
      source_digest: previewSourceDigest.value,
      target_digest: previewTargetDigest.value,
    },
  )
}
const retryTask = async (task: AutomationTask) => {
  if (!props.pluginEnabled || deletingTaskID.value === task.id) return
  try {
    await axios.post(`/api/automation/tasks/${encodeURIComponent(task.id)}/retry`)
    ElMessage.success(task.state === 'waiting_target' ? '已请求核对' : '已请求重试')
    await refreshRecords()
  } catch (e) {
    ElMessage.error(
      axios.isAxiosError(e)
        ? e.response?.data?.message || e.response?.data?.error || e.message
        : '操作失败',
    )
  }
}
const deleteTask = async (task: AutomationTask) => {
  if (!task.can_delete || deletingTaskID.value) return
  deletingTaskID.value = task.id
  try {
    if (task.state !== 'deleting') {
      try {
        await ElMessageBox.confirm(
          '将删除下载器中的源种和数据，自动转种记录会标记为已删除，后续扫描会跳过该种。',
          '删除源种和数据？',
          {
            confirmButtonText: '删除种子和数据',
            cancelButtonText: '返回',
            confirmButtonClass: 'el-button--danger',
            type: 'warning',
          },
        )
      } catch {
        return
      }
    }
    await axios.delete(`/api/automation/tasks/${encodeURIComponent(task.id)}`)
    ElMessage.success('已删除')
    await refreshRecords()
  } catch (e) {
    ElMessage.error(
      axios.isAxiosError(e)
        ? e.response?.data?.message || e.response?.data?.error || '删除未确认'
        : '删除未确认',
    )
    await refreshRecords()
  } finally {
    deletingTaskID.value = ''
  }
}
const reconcile = async (task: AutomationTask) => {
  try {
    const seededCheck = reviewKind(task) === 'target_seeding_check'
    const receipt = safeDetailUrl(task.result_url)
    const result = await ElMessageBox.prompt(
      seededCheck
        ? '确认目标站详情页。插件启用时，StarPT 会核对载荷，并尝试补加缺失的做种任务。'
        : '粘贴目标站详情页，StarPT 会核对是否已发布这条种子。',
      seededCheck ? '核对目标做种' : '核对目标站详情',
      {
        inputValue: receipt.startsWith('https://') ? receipt : '',
        inputPattern: /^https:\/\//,
        inputErrorMessage: '请输入 HTTPS 链接',
      },
    )
    const value =
      typeof result === 'string'
        ? result
        : typeof result === 'object' && result !== null && 'value' in result
          ? String(result.value ?? '')
          : ''
    if (!value) return ElMessage.warning('请输入目标站详情页链接')
    await axios.post(`/api/automation/tasks/${String(task.id ?? '')}/reconcile`, { url: value })
    ElMessage.success('已登记核对')
    await refreshRecords()
  } catch (e) {
    if (e !== 'cancel')
      ElMessage.error(
        axios.isAxiosError(e)
          ? e.response?.data?.message || e.response?.data?.error || e.message
          : '对账失败',
      )
  }
}
const confirmUnpublished = async (task: AutomationTask) => {
  if (task.can_confirm_unpublished !== true || confirmingUnpublishedTaskID.value) return
  confirmingUnpublishedTaskID.value = task.id
  try {
    const target = siteName(task.target)
    try {
      await ElMessageBox.confirm(
        `请先在 ${target} 的本人发布记录中核对「${task.title || task.id}」。确认未发布后，原任务会保留且不会重传。名额释放后，月度计划可能自动选择其他资源。`,
        '确认未发布？',
        {
          confirmButtonText: '确认未发布',
          cancelButtonText: '返回核对',
          autofocus: false,
          type: 'warning',
        },
      )
    } catch {
      return
    }
    await axios.post(`/api/automation/tasks/${encodeURIComponent(task.id)}/confirm-unpublished`, {
      confirmed: true,
      updated_at: task.updated_at,
    })
    ElMessage.success('已确认未发布，原任务保留且不会重传')
    await refreshRecords(true)
  } catch (e) {
    ElMessage.error(
      axios.isAxiosError(e)
        ? e.response?.data?.message || e.response?.data?.error || e.message
        : '确认未发布失败',
    )
    await refreshRecords(true)
  } finally {
    confirmingUnpublishedTaskID.value = ''
  }
}
watch(
  () => route.query.review,
  async (value) => {
    if (value === undefined || value === null || value === '') return
    const taskId = typeof value === 'string' && value !== 'all' ? value : ''
    showReviewTab(taskId)
    await loadReviewTasks()
    if (
      route.query.review === value &&
      activeSection.value === 'records' &&
      recordTab.value === 'review'
    ) {
      await revealReview(taskId)
    }
  },
  { immediate: true },
)
onMounted(() => {
  void load()
  reviewTimer = setInterval(() => void loadReviewTasks(), 60_000)
  runTimer = setInterval(() => void pollRuns(), 15_000)
  countdownTimer = setInterval(() => {
    if (nextBatch.value) now.value = Date.now()
  }, 1000)
})
onUnmounted(() => {
  ++previewRequestId
  clearTimeout(previewTimer)
  downloadOptionsRequest?.abort()
  if (reviewTimer) clearInterval(reviewTimer)
  if (runTimer) clearInterval(runTimer)
  if (countdownTimer) clearInterval(countdownTimer)
})
</script>
<style scoped>
.settings-page {
  container: automation / inline-size;
  display: grid;
  min-width: 0;
  gap: 14px;
}

.automation-overview {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: center;
  gap: 14px 24px;
  padding: 19px 20px;
  border: 1px solid var(--star-border);
  border-radius: var(--star-radius);
  background: linear-gradient(110deg, var(--star-surface-muted), var(--star-surface) 76%);
}

.overview-route {
  display: grid;
  min-width: 0;
  justify-items: start;
  gap: 8px;
}

.overview-route h3,
.rule-group h4 {
  margin: 0;
  color: var(--star-ink);
  font-size: 0.9375rem;
  font-weight: 650;
}

.route-line {
  display: flex;
  min-width: 0;
  align-items: baseline;
  gap: 8px;
  color: var(--star-ink);
  font-size: clamp(1.05rem, 2vw, 1.35rem);
  font-weight: 650;
  line-height: 1.4;
  overflow-wrap: anywhere;
}

.route-arrow {
  flex: none;
  color: var(--star-accent);
}

.overview-metrics {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  min-width: 0;
  margin: 0;
}

.overview-metrics > div {
  padding: 4px 15px;
  border-inline-start: 1px solid var(--star-border);
}

.overview-metrics dt,
.hint,
.group-hint,
.row-meta,
.preview-meta span,
.preview-selection span,
.cooldown-banner span,
.empty-preview p {
  color: var(--star-muted);
  font-size: 0.8125rem;
  line-height: 1.5;
}

.overview-metrics dd {
  margin: 4px 0 0;
  color: var(--star-ink);
  font-size: 1.35rem;
  font-weight: 650;
  font-variant-numeric: tabular-nums;
}

.overview-metrics dd small {
  color: var(--star-muted);
  font-size: 0.875rem;
  font-weight: 500;
}

.cooldown-banner {
  display: flex;
  min-width: 0;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
  border-radius: 8px;
  background: var(--star-warning-soft);
  color: var(--star-warning);
  font-size: 0.875rem;
}

.cooldown-banner {
  grid-column: 1 / -1;
  padding: 9px 11px;
}

.cooldown-banner svg {
  flex: none;
  width: 20px;
  height: 20px;
}

.cooldown-banner > div {
  display: flex;
  flex: auto;
  min-width: 0;
  flex-wrap: wrap;
  gap: 2px 12px;
}

.cooldown-banner strong {
  font-variant-numeric: tabular-nums;
}

.quiet-link {
  min-height: 32px;
  padding: 0 2px;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: var(--star-accent);
  font: inherit;
  text-align: start;
  text-decoration: underline;
  text-underline-offset: 3px;
  cursor: pointer;
}

.quiet-link:hover,
.candidate-detail-link:hover {
  color: var(--star-accent-hover);
}

.quiet-link:focus-visible,
.workflow-tabs button:focus-visible,
.panel:focus-visible,
.policy-summary summary:focus-visible {
  outline: 2px solid var(--star-accent);
  outline-offset: 3px;
}

.workflow-tabs {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 8px;
}

.workflow-tabs button {
  display: flex;
  min-width: 0;
  min-height: 52px;
  align-items: center;
  gap: 9px;
  padding: 8px 12px;
  border: 1px solid var(--star-border);
  border-radius: 10px;
  background: var(--star-surface);
  color: var(--star-ink);
  font: inherit;
  text-align: start;
  cursor: pointer;
}

.workflow-tabs button:hover {
  border-color: var(--star-border-strong);
  background: var(--star-surface-muted);
}

.workflow-tabs button[aria-selected='true'] {
  border-color: var(--star-accent);
  background: var(--star-accent-soft);
}

.workflow-tabs button:focus-visible {
  outline: 2px solid var(--star-accent);
  outline-offset: 2px;
}

.workflow-tabs button svg,
.empty-preview svg {
  flex: none;
  width: 18px;
  height: 18px;
  color: var(--star-accent);
}

.workflow-tabs button span,
.preview-meta {
  display: grid;
  min-width: 0;
  gap: 2px;
}

.workflow-tabs strong {
  font-size: 0.875rem;
  line-height: 1.35;
}

.workflow-tabs small {
  color: var(--star-muted);
  font-size: 0.75rem;
  line-height: 1.4;
}

.automation-records {
  display: grid;
  min-width: 0;
  gap: 14px;
}

.card-head,
.actions,
.preview-toolbar,
.preview-selection,
.record-actions {
  display: flex;
  min-width: 0;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px 12px;
}

.card-head,
.preview-toolbar {
  justify-content: space-between;
}

.panel {
  min-width: 0;
  border-radius: 12px;
  scroll-margin: 96px;
}

.panel--collapsed :deep(.el-card__body) {
  display: none;
}

.panel--collapsed :deep(.el-card__header) {
  border-bottom: 0;
}

.rules-layout,
.form-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  align-items: start;
}

.rules-layout {
  gap: 12px;
}

.form-grid {
  gap: 0 12px;
}

.rule-group {
  min-width: 0;
  padding: 12px;
  border: 1px solid var(--star-border);
  border-radius: 10px;
}

.rule-group h4 {
  margin-bottom: 12px;
}

.form-grid :deep(.el-form-item) {
  min-width: 0;
  margin-bottom: 12px;
}

.form-grid :deep(.el-form-item__label) {
  line-height: 1.35;
}

.form-grid :deep(.el-input-number),
.form-grid :deep(.el-select),
.form-grid :deep(.el-date-editor) {
  width: 100%;
}

.full-width {
  grid-column: 1 / -1;
}

.range {
  display: grid;
  width: 100%;
  grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr);
  align-items: center;
  gap: 6px;
}

.hint {
  flex-basis: 100%;
  margin: 4px 0 0;
}

.download-options-feedback {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 4px 8px;
}

.download-directory-hint {
  overflow-wrap: anywhere;
}

.group-hint {
  margin: 0 0 12px;
}

.rule-group > .group-hint {
  margin-bottom: 0;
}

.rules-footer {
  margin-top: 14px;
  padding-top: 13px;
  border-top: 1px solid var(--star-border);
}

.actions > .el-button,
.card-head > .el-button,
.record-actions > .el-button {
  margin-left: 0;
}

.policy-summary {
  color: var(--star-muted);
  font-size: 0.8125rem;
  line-height: 1.55;
}

.policy-summary summary {
  padding-block: 4px;
  color: var(--star-accent);
  cursor: pointer;
}

.policy-summary ul {
  margin: 5px 0 0;
  padding-left: 20px;
}

.preview-toolbar {
  margin-bottom: 12px;
}

.preview-toolbar .preview-meta {
  color: var(--star-ink);
  font-size: 0.875rem;
}

.preview-selection,
.record-actions {
  gap: 5px 8px;
}

.queue-hint {
  margin-bottom: 8px;
  color: var(--star-warning);
}

.draft-indicator {
  color: var(--star-warning);
  font-size: 0.8125rem;
}

.empty-preview {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 14px 12px;
  border: 1px dashed var(--star-border-strong);
  border-radius: 8px;
  color: var(--star-ink);
  font-size: 0.875rem;
}

.empty-preview p {
  margin: 2px 0 0;
}

.automation-table {
  width: 100%;
  min-width: 0;
}

.automation-table :deep(.el-table__cell) {
  vertical-align: top;
}

.automation-table :deep(.cell) {
  overflow-wrap: anywhere;
}

.candidate-title,
.run-time {
  color: var(--star-ink);
  font-weight: 600;
}

.row-meta {
  margin-top: 3px;
}

.source-detail-link {
  display: inline-block;
  text-decoration: none;
}

.source-detail-link:hover {
  color: var(--star-accent);
  text-decoration: underline;
  text-underline-offset: 2px;
}

.candidate-detail-link {
  display: inline-block;
  margin-top: 4px;
  color: var(--star-accent);
  font-size: 0.8125rem;
  text-decoration: underline;
  text-underline-offset: 3px;
}

.candidate-badges,
.candidate-targets {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
  margin-top: 5px;
}

.candidate-badges:empty {
  display: none;
}

.candidate-targets :deep(.el-tag) {
  height: auto;
  min-height: 20px;
  padding-block: 2px;
  line-height: 1.3;
  white-space: normal;
}

#automation-review-panel {
  min-height: 56px;
  scroll-margin: 96px;
}

#automation-review-panel > .el-alert {
  margin-bottom: 10px;
}

.review-list {
  display: grid;
  gap: 10px;
  margin: 0;
  padding: 0;
  list-style: none;
}

.review-item {
  display: grid;
  min-width: 0;
  justify-items: start;
  gap: 9px;
  padding: 12px;
  border: 1px solid var(--star-border);
  border-radius: 8px;
  background: var(--star-surface-muted);
  scroll-margin: 96px;
}

.review-item--focused {
  border-color: var(--star-accent);
}

.review-item__content {
  display: grid;
  min-width: 0;
  gap: 4px;
  overflow-wrap: anywhere;
}

.review-item__content p {
  margin: 0;
}

.review-item__heading,
.review-item__actions {
  display: flex;
  min-width: 0;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px 8px;
}

.review-item__hint {
  color: var(--el-text-color-regular);
  font-size: 0.8125rem;
  line-height: 1.5;
}

.review-empty {
  color: var(--star-muted);
  font-size: 0.875rem;
}

.review-item__hash {
  box-sizing: border-box;
  width: min(100%, 48ch);
  padding: 6px 8px;
  border: 1px solid var(--star-border);
  border-radius: 6px;
  background: var(--star-surface);
  color: var(--star-ink);
  font:
    0.8125rem ui-monospace,
    Consolas,
    monospace;
}

.review-item__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.review-action-link {
  display: inline-flex;
  min-height: 32px;
  align-items: center;
  padding: 0 10px;
  border: 1px solid var(--star-border-strong);
  border-radius: 6px;
  background: var(--star-surface);
  color: var(--star-accent);
  font-size: 0.875rem;
  text-decoration: none;
}

.review-action-link:hover {
  border-color: var(--star-accent);
  background: var(--star-accent-soft);
}

.review-action-link:focus-visible,
.review-item__hash:focus-visible {
  outline: 2px solid var(--star-accent);
  outline-offset: 2px;
}

.review-delete {
  margin-inline-start: 4px;
}

@container automation (max-width: 41rem) {
  .rules-layout {
    grid-template-columns: minmax(0, 1fr);
  }
}

@container automation (max-width: 34rem) {
  .automation-overview {
    grid-template-columns: minmax(0, 1fr);
    gap: 10px;
    padding: 13px;
  }

  .overview-metrics {
    padding-top: 9px;
    border-top: 1px solid var(--star-border);
  }

  .overview-metrics > div:first-child {
    padding-inline-start: 0;
    border-inline-start: 0;
  }

  .workflow-tabs {
    gap: 5px;
  }

  .workflow-tabs button {
    min-height: 44px;
    justify-content: center;
    padding: 6px;
    text-align: center;
  }

  .workflow-tabs small,
  .workflow-tabs button svg {
    display: none;
  }

  .panel :deep(.el-card__body),
  .panel :deep(.el-card__header) {
    padding: 10px;
  }

  .review-action-link,
  .review-item__actions :deep(.el-button) {
    min-height: 38px;
  }
}

@container automation (max-width: 25rem) {
  .rule-group .form-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
