<template>
  <section class="assistant" aria-label="AI 助手">
    <button
      v-if="!open"
      class="assistant__launcher"
      type="button"
      aria-label="打开 AI 指令助手"
      aria-haspopup="dialog"
      :aria-expanded="false"
      @click="show"
    >
      <ChatDotRound aria-hidden="true" />
      <span>AI 助手</span>
    </button>

    <section
      v-else
      class="assistant__panel"
      role="dialog"
      aria-modal="false"
      aria-labelledby="assistant-title"
    >
      <header class="assistant__header">
        <div>
          <h2 id="assistant-title">AI 指令助手</h2>
          <p>用自然语言查看状态或打开对应功能</p>
        </div>
        <div class="assistant__head-actions">
          <button
            class="assistant__icon"
            type="button"
            :aria-expanded="settingsOpen"
            aria-label="助手连接设置"
            @click="settingsOpen = !settingsOpen"
          >
            <Setting aria-hidden="true" />
          </button>
          <button
            ref="closeButton"
            class="assistant__icon"
            type="button"
            aria-label="关闭 AI 助手"
            @click="close"
          >
            <Close aria-hidden="true" />
          </button>
        </div>
      </header>

      <form v-if="settingsOpen" class="assistant__settings" @submit.prevent="saveSettings">
        <label class="assistant__toggle"
          ><input v-model="settings.enabled" type="checkbox" /> 启用 AI 助手</label
        >
        <label
          >兼容接口地址
          <input
            v-model.trim="settings.base_url"
            type="url"
            autocomplete="url"
            placeholder="https://api.example.com/v1"
          />
        </label>
        <label
          >模型
          <input
            v-model.trim="settings.model"
            type="text"
            autocomplete="off"
            placeholder="模型名称"
          />
        </label>
        <label
          >API 密钥
          <input
            v-model="apiKey"
            type="password"
            autocomplete="new-password"
            :placeholder="settings.has_api_key ? '同一接口留空可保留密钥' : '输入 API 密钥'"
          />
        </label>
        <label v-if="settings.has_api_key" class="assistant__toggle"
          ><input v-model="clearApiKey" type="checkbox" /> 清除已保存的密钥</label
        >
        <p v-if="settingsError" class="assistant__error" role="alert">{{ settingsError }}</p>
        <div class="assistant__settings-footer">
          <RouterLink to="/settings/api" @click="close">API 管理</RouterLink>
          <button class="assistant__send" type="submit" :disabled="saving">
            {{ saving ? '保存中…' : '保存设置' }}
          </button>
        </div>
      </form>

      <div v-else class="assistant__body">
        <div
          ref="log"
          class="assistant__messages"
          role="log"
          aria-live="polite"
          aria-relevant="additions text"
          aria-label="对话记录"
        >
          <p v-if="messages.length === 0" class="assistant__welcome">
            例如：检查下载器中无做种记录的任务，或打开自动转种设置。
          </p>
          <article
            v-for="(message, index) in messages"
            :key="index"
            class="assistant__message"
            :class="'assistant__message--' + message.role"
          >
            <span class="assistant__speaker">{{ message.role === 'user' ? '你' : '助手' }}</span>
            <p>{{ message.content }}</p>
            <div v-if="message.result" class="assistant__result" aria-live="polite">
              <span>检查 {{ message.result.checked }}</span
              ><span>找到 {{ message.result.found }}</span>
              <span>待删除 {{ message.result.pending_delete }}</span
              ><span>未确认 {{ message.result.unknown }}</span>
              <span>剩余 {{ message.result.remaining }}</span>
            </div>
            <div v-if="message.actions?.length" class="assistant__actions">
              <button
                v-for="action in message.actions"
                :key="action.id"
                type="button"
                :disabled="!!actionBusy"
                @click="runAction(action.id, action.label)"
              >
                {{ actionBusy === action.id ? '处理中…' : action.label }}
              </button>
            </div>
          </article>
          <p v-if="error" class="assistant__error" role="alert">{{ error }}</p>
        </div>
        <form class="assistant__composer" @submit.prevent="send">
          <label class="sr-only" for="assistant-message">发送指令</label>
          <textarea
            id="assistant-message"
            v-model.trim="draft"
            rows="2"
            maxlength="2000"
            placeholder="输入指令…"
            :disabled="sending || !settings.enabled"
            @keydown.enter.exact="handlePromptEnter"
          />
          <button
            class="assistant__send"
            type="submit"
            :disabled="sending || !settings.enabled || !draft"
          >
            {{ sending ? '发送中…' : '发送' }}
          </button>
        </form>
        <p v-if="!settings.enabled" class="assistant__hint">
          AI 助手未启用。打开连接设置完成配置。
        </p>
      </div>
    </section>
  </section>
</template>

<script setup lang="ts">
import { nextTick, onMounted, onUnmounted, reactive, ref } from 'vue'
import { useRoute, useRouter, RouterLink } from 'vue-router'
import { ChatDotRound, Close, Setting } from '@element-plus/icons-vue'
import axios from 'axios'

type AssistantAction = { id: string; label: string }
type RecheckResult = {
  checked: number
  found: number
  pending_delete: number
  unknown: number
  remaining: number
}
type Message = {
  role: 'user' | 'assistant'
  content: string
  actions?: AssistantAction[]
  result?: RecheckResult
}
const route = useRoute()
const router = useRouter()
const open = ref(false)
const settingsOpen = ref(false)
const saving = ref(false)
const sending = ref(false)
const actionBusy = ref('')
const error = ref('')
const settingsError = ref('')
const draft = ref('')
const apiKey = ref('')
const clearApiKey = ref(false)
const log = ref<HTMLElement>()
const closeButton = ref<HTMLButtonElement>()
const messages = ref<Message[]>([])
const settings = reactive({ enabled: false, base_url: '', model: '', has_api_key: false })

const loadSettings = async () => {
  settingsError.value = ''
  try {
    const { data } = await axios.get('/api/assistant/settings')
    if (data?.success !== true || !data.settings)
      throw new Error(data?.message || '无法读取助手设置')
    Object.assign(settings, {
      enabled: data.settings.enabled === true,
      base_url: String(data.settings.base_url || ''),
      model: String(data.settings.model || ''),
      has_api_key: data.settings.has_api_key === true,
    })
  } catch (cause) {
    settingsError.value = cause instanceof Error ? cause.message : '无法读取助手设置'
  }
}
const show = async () => {
  open.value = true
  await loadSettings()
  await scrollLog()
  document.getElementById('assistant-message')?.focus()
}
const close = () => {
  open.value = false
  settingsOpen.value = false
}
const saveSettings = async () => {
  saving.value = true
  settingsError.value = ''
  try {
    const body: Record<string, unknown> = {
      enabled: settings.enabled,
      base_url: settings.base_url,
      model: settings.model,
      api_key: apiKey.value || undefined,
    }
    if (clearApiKey.value) body.clear_api_key = true
    const { data } = await axios.put('/api/assistant/settings', body)
    if (data?.success !== true) throw new Error(data?.message || '保存助手设置失败')
    if (data.settings) Object.assign(settings, { ...settings, ...data.settings })
    else
      settings.has_api_key = clearApiKey.value ? false : apiKey.value ? true : settings.has_api_key
    apiKey.value = ''
    clearApiKey.value = false
    settingsOpen.value = false
    messages.value.push({ role: 'assistant', content: '助手设置已保存。' })
  } catch (cause) {
    settingsError.value = cause instanceof Error ? cause.message : '保存助手设置失败'
  } finally {
    saving.value = false
  }
}
const scrollLog = async () => {
  await nextTick()
  if (log.value) log.value.scrollTop = log.value.scrollHeight
}
const send = async () => {
  if (!draft.value || sending.value || !settings.enabled) return
  const text = draft.value
  draft.value = ''
  error.value = ''
  messages.value.push({ role: 'user', content: text })
  await scrollLog()
  sending.value = true
  try {
    const { data } = await axios.post('/api/assistant/chat', {
      message: text,
      page: route.path,
    })
    if (data?.success !== true) throw new Error(data?.message || '助手暂时无法处理该指令')
    const actions = Array.isArray(data.actions)
      ? data.actions.filter(
          (a: AssistantAction) => typeof a?.id === 'string' && typeof a?.label === 'string',
        )
      : []
    messages.value.push({ role: 'assistant', content: String(data.reply || ''), actions })
  } catch (cause) {
    error.value = axios.isAxiosError(cause)
      ? String(cause.response?.data?.message || '发送失败，请检查助手设置和连接')
      : cause instanceof Error
        ? cause.message
        : '发送失败'
  } finally {
    sending.value = false
    await scrollLog()
  }
}
const navigateAction = async (path: string) => {
  close()
  await router.push(path)
}
const handlePromptEnter = (event: KeyboardEvent) => {
  if (event.isComposing || event.keyCode === 229) return
  event.preventDefault()
  void send()
}
const runAction = async (id: string, label: string) => {
  const routes: Record<string, string> = {
    open_maintenance: '/seed-maintenance',
    open_automation: '/plugins?plugin=automation',
    open_downloaders: '/settings/downloader',
  }
  if (routes[id]) return navigateAction(routes[id])
  if (id !== 'recheck_missing') return
  actionBusy.value = id
  error.value = ''
  try {
    // This potentially state-changing recheck is never automatic; it only runs after an explicit click.
    const { data } = await axios.post('/api/cross-seed-data/recheck-missing', {})
    if (data?.success !== true) throw new Error(data?.error || '重新核对失败')
    const result = Object.fromEntries(
      ['checked', 'found', 'pending_delete', 'unknown', 'remaining'].map((key) => [
        key,
        Number(data[key] || 0),
      ]),
    ) as RecheckResult
    messages.value.push({ role: 'assistant', content: label + '已完成。', result })
    window.dispatchEvent(new Event('starpt:seeding-rechecked'))
  } catch (cause) {
    error.value = axios.isAxiosError(cause)
      ? String(cause.response?.data?.error || '重新核对失败')
      : cause instanceof Error
        ? cause.message
        : '重新核对失败'
  } finally {
    actionBusy.value = ''
    await scrollLog()
  }
}
const onKeydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && open.value) {
    close()
    closeButton.value?.blur()
  }
}
onMounted(() => {
  window.addEventListener('keydown', onKeydown)
})
onUnmounted(() => {
  window.removeEventListener('keydown', onKeydown)
})
</script>

<style scoped>
.assistant {
  position: fixed;
  z-index: 1200;
  right: max(20px, env(safe-area-inset-right));
  bottom: max(20px, env(safe-area-inset-bottom));
  color: var(--star-ink, var(--el-text-color-primary));
  font: inherit;
}
.assistant__launcher,
.assistant__icon,
.assistant__send,
.assistant__actions button {
  border: 1px solid var(--star-border, var(--el-border-color));
  color: var(--star-ink, var(--el-text-color-primary));
  background: var(--star-surface, var(--el-bg-color));
  cursor: pointer;
}
.assistant__launcher {
  display: flex;
  align-items: center;
  gap: 9px;
  white-space: nowrap;
  border-radius: 999px;
  padding: 12px 17px;
  box-shadow: var(--star-shadow, 0 8px 24px #0004);
}
.assistant__launcher svg {
  color: var(--star-accent, var(--el-color-primary));
}
.assistant__panel {
  width: min(420px, calc(100vw - 32px));
  height: min(640px, calc(100dvh - 108px));
  min-height: 330px;
  display: flex;
  flex-direction: column;
  overflow: hidden;
  border: 1px solid var(--star-border, var(--el-border-color));
  border-radius: 18px;
  background: var(--star-canvas, var(--el-bg-color-page));
  box-shadow: 0 16px 48px #0006;
}
.assistant__header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 12px;
  padding: 16px;
  border-bottom: 1px solid var(--star-border, var(--el-border-color));
  background: var(--star-surface, var(--el-bg-color));
}
.assistant__header h2 {
  margin: 0;
  font-size: 16px;
}
.assistant__header p,
.assistant__hint {
  margin: 5px 0 0;
  font-size: 12px;
  color: var(--star-muted, var(--el-text-color-secondary));
}
.assistant__head-actions {
  display: flex;
  gap: 8px;
}
.assistant__icon {
  display: grid;
  place-items: center;
  width: 36px;
  height: 36px;
  border-radius: 10px;
}
.assistant__body {
  min-height: 0;
  flex: 1;
  display: flex;
  flex-direction: column;
  padding: 14px;
}
.assistant__messages {
  min-height: 0;
  flex: 1;
  overflow: auto;
  display: flex;
  flex-direction: column;
  gap: 12px;
  overscroll-behavior: contain;
}
.assistant__welcome {
  margin: auto 12px;
  color: var(--star-muted, var(--el-text-color-secondary));
  font-size: 14px;
  line-height: 1.6;
}
.assistant__message {
  max-width: 90%;
  padding: 10px 12px;
  border: 1px solid var(--star-border, var(--el-border-color));
  border-radius: 14px;
  background: var(--star-surface, var(--el-bg-color));
  overflow-wrap: anywhere;
}
.assistant__message--user {
  align-self: flex-end;
  background: var(--star-accent-soft, var(--el-color-primary-light-9));
}
.assistant__speaker {
  display: block;
  margin-bottom: 4px;
  color: var(--star-muted, var(--el-text-color-secondary));
  font-size: 11px;
}
.assistant__message p {
  margin: 0;
  white-space: pre-wrap;
  line-height: 1.5;
  font-size: 14px;
}
.assistant__actions,
.assistant__result {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  margin-top: 10px;
}
.assistant__actions button {
  border-radius: 9px;
  padding: 7px 9px;
  color: var(--star-accent, var(--el-color-primary));
  font-size: 12px;
}
.assistant__result span {
  border-radius: 8px;
  padding: 5px 7px;
  background: var(--star-surface-muted, var(--el-fill-color-light));
  font-size: 11px;
}
.assistant__composer {
  display: flex;
  align-items: flex-end;
  gap: 8px;
  padding-top: 12px;
}
.assistant__composer textarea,
.assistant__settings input:not([type='checkbox']) {
  box-sizing: border-box;
  width: 100%;
  resize: vertical;
  border: 1px solid var(--star-border, var(--el-border-color));
  border-radius: 10px;
  padding: 10px;
  color: var(--star-ink, var(--el-text-color-primary));
  background: var(--star-surface, var(--el-bg-color));
  font: inherit;
}
.assistant__composer textarea {
  min-height: 44px;
  max-height: 120px;
}
.assistant__send {
  flex: none;
  border: 0;
  border-radius: 10px;
  padding: 11px 14px;
  color: white;
  background: var(--star-action, var(--el-color-primary));
}
.assistant__send:disabled {
  opacity: 0.55;
  cursor: not-allowed;
}
.assistant__hint {
  margin-top: 8px;
}
.assistant__error {
  margin: 8px 0 0;
  color: var(--star-danger, var(--el-color-danger));
  font-size: 13px;
}
.assistant__settings {
  display: flex;
  flex-direction: column;
  gap: 12px;
  overflow: auto;
  padding: 16px;
}
.assistant__settings label:not(.assistant__toggle) {
  display: grid;
  gap: 6px;
  font-size: 13px;
}
.assistant__settings input:not([type='checkbox']) {
  font-size: 14px;
}
.assistant__toggle {
  display: flex;
  gap: 8px;
  align-items: center;
  font-size: 13px;
}
.assistant__settings-footer {
  display: flex;
  justify-content: space-between;
  align-items: center;
  margin-top: 4px;
}
.assistant__settings-footer a {
  color: var(--star-accent, var(--el-color-primary));
  font-size: 13px;
}
.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: nowrap;
  border: 0;
}
button:focus-visible,
input:focus-visible,
textarea:focus-visible,
a:focus-visible {
  outline: 2px solid var(--star-accent, var(--el-color-primary));
  outline-offset: 2px;
}
@media (max-width: 600px) {
  .assistant {
    right: max(12px, env(safe-area-inset-right));
    bottom: max(12px, env(safe-area-inset-bottom));
  }
  .assistant__panel {
    width: calc(100vw - 24px);
    height: min(78dvh, 620px);
    min-height: 300px;
  }
  .assistant__launcher {
    padding: 11px 14px;
  }
}
@media (prefers-reduced-motion: reduce) {
  *,
  *::before,
  *::after {
    scroll-behavior: auto !important;
    transition: none !important;
    animation: none !important;
  }
}
</style>
