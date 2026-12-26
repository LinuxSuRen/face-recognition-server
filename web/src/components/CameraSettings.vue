<script setup>
import {computed, onMounted, onUnmounted, ref} from 'vue'
import {cameraApi} from '../api'

const snapshot = ref(null)
const draft = ref(null)
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const saved = ref(false)
let pending

const configured = computed(() => snapshot.value?.configured)
const remoteGuard = computed(() => /^agent:/i.test(configured.value?.source || ''))
const actual = computed(() => snapshot.value?.actual)
const devices = computed(() => snapshot.value?.devices || [])
const modes = computed(() => snapshot.value?.modes || [])
const device = computed(() => devices.value.find(item => item.value === draft.value?.source))
const changed = computed(() => draft.value && Object.keys(draft.value).some(key => draft.value[key] !== configured.value[key]))
const busy = computed(() => loading.value || saving.value)
const autoMode = {width: 0, height: 0, format: '', capture_fps: 0}

function resolution(mode) {
  return mode.width && mode.height ? `${mode.width} × ${mode.height}` : ''
}

function modeText(mode) {
  return [resolution(mode) || '分辨率未知', mode.format || '格式未知',
    mode.capture_fps ? `${mode.capture_fps} FPS` : '帧率未知'].join(' · ')
}

// Deduplicate dimensions across pixel formats. Preserve fractional frame rates.
const resolutions = computed(() => [...new Set(modes.value.map(resolution).filter(Boolean))])
const bySize = computed(() => modes.value.filter(mode => !draft.value.width || resolution(mode) === resolution(draft.value)))
const formats = computed(() => [...new Set(bySize.value.map(mode => mode.format).filter(Boolean))])
const byFormat = computed(() => bySize.value.filter(mode => !draft.value.format || mode.format === draft.value.format))
const rates = computed(() => [...new Set(byFormat.value.map(mode => mode.capture_fps).filter(rate => rate > 0))].sort((a, b) => b - a))
const maxOutput = computed(() => Math.min(30, Math.floor(draft.value?.capture_fps || 30)))
const invalid = computed(() => {
  if (!draft.value || !device.value) return ''
  const {width, format, capture_fps: fps, output_fps: output} = draft.value
  if ((width || format || fps) && !byFormat.value.some(mode => !fps || mode.capture_fps === fps)) {
    return '此设备未列出已保存的采集规格，请重新选择或恢复自动。'
  }
  if (maxOutput.value < 1) return '采集帧率低于 1 FPS，请选择其他帧率。'
  if (!Number.isInteger(output) || output < 1 || output > maxOutput.value) {
    return `输出帧率须为 1 至 ${maxOutput.value} 之间的整数，且不能高于采集帧率。`
  }
  return ''
})
const canSave = computed(() => device.value && changed.value && !busy.value && !invalid.value)

function chooseSize(value) {
  const mode = modes.value.find(item => resolution(item) === value) || autoMode
  Object.assign(draft.value, autoMode, {width: mode.width, height: mode.height})
}

function clearFeedback() {
  saved.value = false
  error.value = ''
}

function resetMode() {
  Object.assign(draft.value, autoMode)
  clearFeedback()
}

function accept(data) {
  snapshot.value = data
  const config = data.configured
  draft.value = data.source === config.source
    ? {...config}
    : {...autoMode, source: data.source, output_fps: config.output_fps}
}

async function inspect(source = '') {
  if (saving.value) return
  pending?.abort()
  const controller = new AbortController()
  pending = controller
  loading.value = true
  clearFeedback()
  const timer = setTimeout(() => controller.abort(), 15000)
  try {
    const data = await cameraApi.settings(source, controller.signal)
    if (pending === controller) accept(data)
  } catch {
    if (pending === controller) error.value = '无法读取摄像头信息，请检查设备连接后刷新。'
  } finally {
    clearTimeout(timer)
    if (pending === controller) loading.value = false
  }
}

async function apply() {
  if (!canSave.value) return
  const config = {...draft.value}
  const summary = [device.value.label, resolution(config) || '自动分辨率', config.format || '自动格式',
    config.capture_fps ? `采集 ${config.capture_fps} FPS` : '自动帧率', `输出 ${config.output_fps} FPS`].join(' · ')
  const warning = remoteGuard.value ? '这会停用远程视频源，将守护和锁屏目标切换为服务器本机。' : '应用后，守护和锁屏目标为服务器本机。'
  if (!window.confirm(`确认应用以下摄像头设置？\n\n${summary}\n\n${warning}屏幕守护和人脸登录可能短暂中断。`)) return
  const controller = new AbortController()
  pending = controller
  saving.value = true
  clearFeedback()
  const timer = setTimeout(() => controller.abort(), 45000)
  try {
    const data = await cameraApi.apply(config, controller.signal)
    if (pending !== controller) return
    accept(data)
    saved.value = true
  } catch (err) {
    if (pending !== controller) return
    error.value = /[\u4e00-\u9fff]/.test(err.message) ? err.message : '未能确认设置是否生效，请刷新并检查设备。'
  } finally {
    clearTimeout(timer)
    if (pending === controller) saving.value = false
  }
}

onMounted(() => inspect())
onUnmounted(() => {
  pending?.abort()
  pending = null
})
</script>

<template>
  <section class="panel camera" aria-labelledby="camera-heading" :aria-busy="busy">
    <header>
      <h3 id="camera-heading">服务器摄像头</h3>
      <button type="button" :disabled="busy" @click="inspect()">{{ loading ? '读取中…' : '刷新设备' }}</button>
    </header>
    <p v-if="remoteGuard" class="muted">当前守护远程桌面。保存本机摄像头设置会将守护和锁屏目标切换为服务器本机。</p>
    <p v-else class="muted">屏幕守护、人脸登录和实时识别可共用此设备。浏览器摄像头和 RTSP 不受影响。</p>
    <form v-if="draft" @submit.prevent="apply" @input="clearFeedback">
      <div class="source">
        <label>摄像头设备
          <select :value="draft.source" :disabled="busy || !devices.length" @change="inspect($event.target.value)">
            <option v-if="!device" :value="draft.source" disabled>{{ draft.source || '暂无可用设备' }}</option>
            <option v-for="item in devices" :key="item.value" :value="item.value">{{ item.label }}</option>
          </select>
        </label>
        <div class="actual" aria-live="polite">
          <span class="muted">所选设备实际参数<span v-if="snapshot.streaming" class="streaming">采集中</span></span>
          <strong>{{ actual ? modeText(actual) : '暂无可用参数' }}</strong>
        </div>
      </div>
      <p v-if="snapshot.message" class="muted">{{ snapshot.message }}</p>
      <p v-if="draft.source !== configured.source" class="muted">当前视频源为 {{ configured.source }}，保存后才会切换。</p>
      <p v-if="!device" class="muted">{{ devices.length ? '当前视频源不是可配置的摄像头，请选择设备后再设置采集参数。' : '未发现摄像头，请连接设备后刷新。' }}</p>
      <template v-else>
        <div class="fields">
          <label>采集分辨率
            <select :value="resolution(draft)" :disabled="busy || !resolutions.length" @change="chooseSize($event.target.value)">
              <option value="">自动</option>
              <option v-for="size in resolutions" :key="size" :value="size">{{ size }}</option>
            </select>
          </label>
          <label>像素格式
            <select v-model="draft.format" :disabled="busy || !formats.length" @change="draft.capture_fps = 0">
              <option value="">自动</option>
              <option v-for="format in formats" :key="format" :value="format">{{ format }}</option>
            </select>
          </label>
          <label>采集帧率（FPS）
            <select v-model.number="draft.capture_fps" :disabled="busy || !rates.length">
              <option :value="0">自动</option>
              <option v-for="fps in rates" :key="fps" :value="fps">{{ fps }}</option>
            </select>
          </label>
          <label>输出帧率（FPS）
            <input v-model.number="draft.output_fps" type="number" inputmode="numeric" min="1" :max="maxOutput" step="1" required :disabled="busy" />
          </label>
        </div>
        <footer>
          <p class="muted">{{ modes.length ? '前三项均为自动时，沿用驱动默认设置。' : '未读取到支持的规格，只能使用自动采集。' }}输出帧率决定服务端取帧频率。</p>
          <button type="button" :disabled="busy" @click="resetMode">恢复自动</button>
          <button class="primary" type="submit" :disabled="!canSave">{{ saving ? '正在验证画面…' : '保存并应用' }}</button>
        </footer>
      </template>
    </form>
    <p v-if="error || invalid" role="alert">{{ error || invalid }}</p>
    <p v-else-if="saved" role="status">已保存摄像头设置并确认收到画面。</p>
  </section>
</template>

<style scoped>
.camera { display: grid; gap: 10px; font-size: 14px; overflow-wrap: anywhere; }
h3, p { margin: 0; }
h3 { font-size: 18px; }
p { line-height: 1.6; }
header, footer { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
header { justify-content: space-between; }
form, .source, .fields, label, .actual { display: grid; min-width: 0; gap: 16px; }
.source { grid-template-columns: repeat(2, minmax(0, 1fr)); align-items: end; }
.fields { grid-template-columns: repeat(4, minmax(0, 1fr)); }
label, .actual { gap: 7px; }
.actual { font-variant-numeric: tabular-nums; padding: 10px 14px; border-radius: 8px; background: var(--bg); }
.streaming { margin-left: 12px; color: var(--primary-dark); }
.streaming::before { content: ''; display: inline-block; width: 7px; height: 7px; margin-right: 6px; border-radius: 50%; background: var(--ok); }
select, input { width: 100%; min-width: 0; height: 38px; }
:disabled { opacity: .6; cursor: not-allowed; }
footer { border-top: 1px solid var(--line); padding-top: 14px; }
footer p { flex: 1 1 300px; }
[role="alert"] { color: var(--danger); }
[role="status"] { color: var(--primary-dark); }
@media (max-width: 780px) {
  .fields { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .source { grid-template-columns: minmax(0, 1fr); }
  select, input, button { min-height: 44px; }
}
@media (max-width: 440px) {
  .fields { grid-template-columns: minmax(0, 1fr); }
  footer button { flex: 1; padding-inline: 8px; }
}
</style>
