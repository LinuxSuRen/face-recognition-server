<script setup>
import {computed, nextTick, onBeforeUnmount, onMounted, ref} from 'vue'
import {authApi, httpsApi, meApi} from '../api'
import {friendlyError} from '../errors'
import CertificateHelp from './CertificateHelp.vue'

const props = defineProps({liveness: {type: Boolean, default: undefined}})
defineEmits(['password'])
const source = ref('auto')
const serverAvailable = ref(false)
const server = ref(false)
const preview = ref('')
const previewOk = ref(false)
const video = ref(null)
const devices = ref([])
const selected = ref('')
const facing = ref('user')
const mobile = navigator.maxTouchPoints > 0 || window.matchMedia('(pointer: coarse)').matches
const starting = ref(false)
const running = ref(false)
const hint = ref('')
const error = ref('')
const insecure = !window.isSecureContext
const https = ref(null)
const upgrade = computed(() => {
  const info = https.value
  if (location.protocol !== 'http:' || !info?.active || !Number.isInteger(info.port) || info.port < 1 || info.port > 65535) return ''
  const host = location.hostname.replace(/^\[|\]$/g, '').toLowerCase()
  if (!info.hosts?.some(name => name.toLowerCase() === host)) return ''
  const url = new URL('/login', location.origin)
  url.protocol = 'https:'
  url.port = String(info.port)
  return url.href
})

let controller, stream, previewTimer, attemptTimer
function stop() {
  controller?.abort()
  clearInterval(previewTimer)
  clearTimeout(attemptTimer)
  if (video.value) video.value.srcObject = null
  stream?.getTracks().forEach(track => track.stop())
  stream = null
  preview.value = ''
  previewOk.value = false
  starting.value = running.value = false
  hint.value = ''
}

function pause() {
  if (!running.value && !starting.value) return
  stop()
  hint.value = '页面已离开，摄像头已暂停。'
}
function visibilityChanged() {
  if (document.hidden) pause()
}

onMounted(() => {
  document.addEventListener('visibilitychange', visibilityChanged)
  window.addEventListener('pagehide', pause)
  start()
})
onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', visibilityChanged)
  window.removeEventListener('pagehide', pause)
  stop()
})

function cameraError(err) {
  switch (err.name) {
    case 'NotAllowedError': case 'SecurityError': return '摄像头权限被拒绝，请在系统和浏览器的网站设置中允许访问后重试。'
    case 'NotFoundError': case 'OverconstrainedError': return '未找到所选摄像头，请检查设备连接或切换摄像头。'
    case 'NotReadableError': case 'AbortError': return '摄像头可能正在被占用，请关闭其他使用摄像头的应用后重试。'
    default: return '无法打开摄像头，请使用系统浏览器重试或改用密码登录。'
  }
}

async function start(browserFallback = false) {
  stop()
  error.value = ''
  if (document.hidden) return
  starting.value = true
  controller = new AbortController()
  const {signal} = controller
  const status = await authApi.cameraStatus(signal).catch(() => null)
  if (signal.aborted) return
  serverAvailable.value = status?.local === true && status?.available === true
  if (source.value === 'server' && !serverAvailable.value) {
    source.value = 'auto'
    error.value = '服务端摄像头暂不可用，请切换到当前设备或重试。'
    starting.value = false
    return
  }
  server.value = !browserFallback && source.value !== 'browser' && serverAvailable.value
  const liveness = status?.liveness_enabled ?? props.liveness
  if (server.value) {
    const refresh = () => { preview.value = `/api/v1/auth/camera/frame?t=${Date.now()}` }
    refresh()
    previewTimer = setInterval(refresh, 700)
  } else {
    if (insecure) {
      https.value = await httpsApi.info(signal).catch(() => null)
      if (!signal.aborted) starting.value = false
      return
    }
    if (!navigator.mediaDevices?.getUserMedia) {
      starting.value = false
      error.value = '此浏览器不支持摄像头访问，请使用新版系统浏览器打开。'
      return
    }
    const constraints = {width: {ideal: 1280}, height: {ideal: 720}}
    if (selected.value) constraints.deviceId = {exact: selected.value}
    else constraints.facingMode = {ideal: facing.value}
    try {
      const media = await navigator.mediaDevices.getUserMedia({video: constraints, audio: false})
      // Permission prompts may resolve after switching cameras or leaving the tab.
      if (signal.aborted) {
        media.getTracks().forEach(track => track.stop())
        return
      }
      stream = media
      const track = media.getVideoTracks()[0]
      track.onended = () => {
        if (signal.aborted) return
        stop()
        error.value = '摄像头连接已中断，请重新连接后重试。'
      }
      const settings = track.getSettings?.() || {}
      facing.value = settings.facingMode || facing.value
      selected.value = settings.deviceId || ''
      listDevices(signal)
      await nextTick()
      if (signal.aborted) return
      video.value.srcObject = media
      await video.value.play()
      if (signal.aborted) return
    } catch (err) {
      if (signal.aborted) return
      stop()
      selected.value = ''
      error.value = cameraError(err)
      return
    }
  }
  starting.value = false
  running.value = true
  hint.value = '请正对摄像头，保持画面清晰。'
  attempt(signal, liveness)
}

async function listDevices(signal) {
  try {
    const list = await navigator.mediaDevices.enumerateDevices()
    if (!signal.aborted) devices.value = list.filter(d => d.kind === 'videoinput' && d.deviceId)
  } catch {
    // Some mobile browsers allow capturing without exposing device IDs.
  }
}
function flip() {
  selected.value = ''
  facing.value = facing.value === 'user' ? 'environment' : 'user'
  chooseBrowser()
}

function chooseBrowser() {
  source.value = 'browser'
  start()
}

function captureFrame() {
  const element = video.value
  if (!element?.videoWidth || !element.videoHeight) return null
  const canvas = document.createElement('canvas')
  canvas.width = element.videoWidth
  canvas.height = element.videoHeight
  canvas.getContext('2d').drawImage(element, 0, 0)
  return new Promise(resolve => canvas.toBlob(resolve, 'image/jpeg', 0.85))
}

function waitForFrame(signal) {
  return new Promise(resolve => {
    const done = () => {
      signal.removeEventListener('abort', done)
      clearTimeout(timer)
      resolve()
    }
    const timer = setTimeout(done, 450)
    signal.addEventListener('abort', done, {once: true})
  })
}

async function attempt(signal, liveness) {
  if (signal.aborted) return
  try {
    if (server.value) {
      await authApi.serverFaceLogin(signal)
    } else {
      const primary = await captureFrame()
      if (signal.aborted) return
      if (!primary) throw new Error('画面尚未就绪，请稍候。')
      if (!liveness) {
        await meApi.faceLogin(new File([primary], 'login.jpg', {type: 'image/jpeg'}), signal)
      } else {
        hint.value = '正在采集多帧画面进行活体验证…'
        const form = new FormData()
        form.append('image', primary, 'login.jpg')
        for (let i = 0; i < 3; i++) {
          await waitForFrame(signal)
          if (signal.aborted) return
          const frame = await captureFrame()
          if (signal.aborted) return
          if (!frame) throw new Error('画面中断，正在重新采集。')
          form.append('liveness', frame, `frame${i}.jpg`)
        }
        hint.value = '正在验证…'
        await meApi.faceLoginLiveness(form, signal)
      }
    }
    if (signal.aborted) return
    stop()
    window.location.href = '/'
  } catch (err) {
    if (signal.aborted) return
    if (server.value && /仅限本机|摄像头不可用|摄像头正被|未找到摄像头|自测模式/.test(err.message)) {
      if (source.value === 'auto') return start(true)
      stop()
      error.value = '服务端摄像头暂不可用，请切换到当前设备或重试。'
      return
    }
    const reason = friendlyError(err)
    hint.value = /[\u4e00-\u9fff]/.test(reason) ? reason : '无法完成验证，请检查网络连接。'
    attemptTimer = setTimeout(() => attempt(signal, liveness), liveness ? 4500 : 2000)
  }
}
</script>

<template>
  <section class="login-camera" aria-label="人脸登录">
    <label>摄像头来源
      <select v-model="source" @change="start()">
        <option value="auto">自动选择</option>
        <option value="browser">当前设备摄像头</option>
        <option v-if="serverAvailable" value="server">服务端摄像头</option>
      </select>
    </label>
    <template v-if="insecure && !server && !starting">
      <div class="guidance">
        <strong>当前连接不支持摄像头访问</strong>
        <p>浏览器需要受信任的 HTTPS 连接才能使用当前设备的摄像头。</p>
        <a v-if="upgrade" :href="upgrade">切换到 HTTPS 访问</a>
        <p v-else>请向管理员获取可用的 HTTPS 地址，或使用密码登录。</p>
        <CertificateHelp v-if="https?.active && https.local_ca && https.ca_fingerprint" :fingerprint="https.ca_fingerprint" />
      </div>
      <button type="button" @click="$emit('password')">使用密码登录</button>
    </template>
    <template v-else>
      <div v-if="running || starting" class="camera">
        <template v-if="server">
          <img v-if="preview" v-show="previewOk" :src="preview" alt="服务端摄像头画面" @load="previewOk = true" @error="previewOk = false" />
          <span v-if="!previewOk">正在等待服务端画面…</span>
        </template>
        <template v-else>
          <video ref="video" playsinline muted autoplay></video>
          <span v-if="starting">正在打开摄像头…</span>
        </template>
      </div>
      <div v-if="running" class="actions">
        <span>{{ server ? '服务端摄像头' : '当前设备摄像头' }}</span>
        <button v-if="!server && mobile" type="button" @click="flip">{{ facing === 'user' ? '切换后置' : '切换前置' }}</button>
        <button type="button" @click="stop">停止</button>
      </div>
      <select v-if="!server && devices.length > 1" v-model="selected" aria-label="选择设备摄像头" @change="chooseBrowser">
        <option value="">默认摄像头</option>
        <option v-for="(item, index) in devices" :key="item.deviceId" :value="item.deviceId">{{ item.label || `摄像头 ${index + 1}` }}</option>
      </select>
      <p v-if="error" role="alert">{{ error }}</p>
      <p v-else-if="hint" role="status">{{ hint }}</p>
      <button v-if="!running && !starting" type="button" class="primary" @click="start()">{{ error ? '重试' : '启动摄像头' }}</button>
    </template>
    <p class="muted">未绑定人脸的账号请先用密码登录，再前往“我的人脸”录入。</p>
  </section>
</template>

<style scoped>
.login-camera { display: grid; width: 100%; grid-template-columns: minmax(0, 1fr); gap: 10px; font-size: 14px; overflow-wrap: anywhere; }
label, .actions { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
label select { flex: 1 1 130px; }
select { min-width: 0; width: 100%; }
.actions span { margin-right: auto; font-size: 13px; color: var(--muted); }
.actions button { padding-inline: 10px; }
.camera { position: relative; aspect-ratio: 4 / 3; background: var(--text); color: var(--line); border-radius: 8px; display: grid; place-items: center; overflow: hidden; }
.camera video, .camera img { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: contain; }
p { margin: 0; line-height: 1.6; }
[role="alert"] { color: var(--danger); }
.guidance { display: grid; grid-template-columns: minmax(0, 1fr); gap: 10px; border-radius: 8px; background: var(--bg); padding: 14px; }
a { color: var(--primary); font-weight: 600; }
@media (max-width: 600px) {
  select, button, a { min-height: 44px; }
  select { font-size: 16px; }
  a { display: flex; align-items: center; }
}
</style>
