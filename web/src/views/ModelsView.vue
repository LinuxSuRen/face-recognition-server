<script setup>
import {computed, onMounted, onUnmounted, reactive, ref} from 'vue'
import {modelsApi} from '../api'
import {friendlyError} from '../errors'

const state = reactive({
  status: 'idle',
  dir: '',
  total: 0,
  done: 0,
  bytes_written: 0,
  bytes_total: 0,
  error: '',
  files: [],
})
const error = ref('')
let pollTimer = null
let disposed = false

const statusText = computed(() => {
  switch (state.status) {
    case 'ready':
      return '模型已就绪'
    case 'downloading':
      return '正在后台下载模型'
    case 'disabled':
      return '自动下载已关闭'
    case 'error':
      return '下载出错'
    default:
      return '等待下载'
  }
})

const statusClass = computed(() => {
  if (state.status === 'ready') return 'ok'
  if (state.status === 'error') return 'warn'
  return 'warn'
})

const overallPercent = computed(() => {
  if (!state.bytes_total) return 0
  const percent = Math.floor((state.bytes_written * 100) / state.bytes_total)
  return Math.max(0, Math.min(100, percent))
})

function bytesText(value) {
  if (value == null || value < 0) return '—'
  if (value < 1024) return `${value} B`
  if (value < 1024 * 1024) return `${(value / 1024).toFixed(1)} KB`
  if (value < 1024 * 1024 * 1024) return `${(value / 1024 / 1024).toFixed(1)} MB`
  return `${(value / 1024 / 1024 / 1024).toFixed(2)} GB`
}

function fileStatusText(status) {
  switch (status) {
    case 'ready':
      return '已就绪'
    case 'downloading':
      return '下载中'
    case 'error':
      return '失败'
    default:
      return '等待中'
  }
}

async function load() {
  if (disposed) return
  try {
    const data = await modelsApi.status()
    Object.assign(state, data)
    state.files = data.files || []
    error.value = ''
  } catch (err) {
    error.value = friendlyError(err)
  }
}

onMounted(() => {
  load()
  pollTimer = setInterval(load, 1500)
})

onUnmounted(() => {
  disposed = true
  if (pollTimer) clearInterval(pollTimer)
})
</script>

<template>
  <div class="models-page">
    <h2>模型下载</h2>
    <p v-if="error" class="notice">{{ error }}</p>

    <section class="panel">
      <header class="head">
        <h3>总体进度</h3>
        <span class="muted">{{ state.dir }}</span>
      </header>
      <div class="summary">
        <span class="status" :class="statusClass">{{ statusText }}</span>
        <span class="muted">已完成 {{ state.done }} / {{ state.total }} 个文件</span>
      </div>
      <div class="meter">
        <div class="meter-fill" :style="{width: overallPercent + '%'}"></div>
      </div>
      <p class="muted">
        {{ bytesText(state.bytes_written) }} / {{ bytesText(state.bytes_total) }}（{{ overallPercent }}%）
      </p>
      <p v-if="state.error" class="warning">最近错误：{{ state.error }}</p>
    </section>

    <section class="panel">
      <header class="head">
        <h3>模型文件</h3>
      </header>
      <table v-if="state.files.length">
        <thead>
          <tr>
            <th>文件</th>
            <th>状态</th>
            <th>大小</th>
            <th>已下载</th>
            <th>进度</th>
            <th>路径</th>
            <th>错误</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="file in state.files" :key="file.file">
            <td class="file-name">{{ file.file }}</td>
            <td>{{ fileStatusText(file.status) }}</td>
            <td>{{ bytesText(file.size) }}</td>
            <td>{{ bytesText(file.written) }}</td>
            <td>
              <div class="meter">
                <div class="meter-fill" :style="{width: (file.percent || 0) + '%'}"></div>
              </div>
              <span class="muted">{{ file.percent || 0 }}%</span>
            </td>
            <td class="path" :title="file.path">{{ file.path }}</td>
            <td class="error-cell" :title="file.error">{{ file.error }}</td>
          </tr>
        </tbody>
      </table>
      <p v-else class="muted">没有模型文件信息。</p>
    </section>
  </div>
</template>

<style scoped>
.models-page {
  max-width: 960px;
}
.summary {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 8px;
}
.status {
  font-weight: 600;
}
.status.ok {
  color: var(--primary, #2f6fed);
}
.status.warn {
  color: #c08a00;
}
.meter {
  height: 8px;
  border-radius: 4px;
  background: var(--line, #e5e7eb);
  overflow: hidden;
  min-width: 120px;
}
.meter-fill {
  height: 100%;
  background: var(--primary, #2f6fed);
  transition: width 0.3s ease;
}
.file-name {
  font-weight: 600;
  white-space: nowrap;
}
.path,
.error-cell {
  max-width: 220px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 12px;
  color: var(--muted, #6b7280);
}
.warning {
  color: #c08a00;
  margin: 8px 0 0;
}
table {
  width: 100%;
  border-collapse: collapse;
}
th,
td {
  text-align: left;
  padding: 8px 10px;
  border-bottom: 1px solid var(--line, #e5e7eb);
  vertical-align: top;
  font-size: 13px;
}
</style>
