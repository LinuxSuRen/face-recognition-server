<script setup>
import {computed, nextTick, onMounted, onUnmounted, reactive, ref} from 'vue'
import {api, authApi, meApi} from '../api'
import {friendlyError} from '../errors'

const tab = ref('password') // password | face
const form = reactive({username: '', password: ''})
const busy = ref(false)
const error = ref('')
const hint = ref('')
const session = reactive({authEnabled: true, oidcConfigured: false, livenessEnabled: false})

const face = reactive({starting: false, running: false, reason: '', livenessFrames: 0})
const cameraVideo = ref(null)
let cameraStream = null
let faceTimer = null
let faceBusy = false
// server camera reuse: while the screen guard owns the device the browser
// cannot open it, so login asks the server for frames instead
const serverCamera = reactive({available: false, reason: '', tick: 0})
const usingServerCamera = ref(false)
const previewOk = ref(false)
let serverPreviewTimer = null
const previewUrl = computed(() => `/api/v1/auth/camera/frame?t=${serverCamera.tick}`)

onMounted(async () => {
  try {
    const data = await api.request('/api/v1/auth/session')
    session.authEnabled = data.auth_enabled !== false
    session.oidcConfigured = Boolean(data.oidc_configured)
    session.livenessEnabled = Boolean(data.liveness_enabled)
  } catch {
    // ignore: stay on the login form
  }
  loadCameraStatus()
})

async function loadCameraStatus() {
  try {
    const data = await authApi.cameraStatus()
    serverCamera.available = Boolean(data.available)
    serverCamera.reason = data.reason || ''
  } catch {
    serverCamera.available = false
  }
}

onUnmounted(stopFaceLogin)

async function submit() {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    await api.request('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({username: form.username.trim(), password: form.password}),
    })
    window.location.href = '/'
  } catch (err) {
    error.value = friendlyError(err)
  } finally {
    busy.value = false
  }
}

function switchTab(name) {
  tab.value = name
  error.value = ''
  hint.value = ''
  if (name === 'face') {
    startFaceLogin()
  } else {
    stopFaceLogin()
  }
}

async function startFaceLogin() {
  if (face.running || face.starting) return
  if (serverCamera.available) {
    startServerFaceLogin()
    return
  }
  startBrowserFaceLogin()
}

function startServerFaceLogin() {
  usingServerCamera.value = true
  previewOk.value = false
  face.starting = false
  face.running = true
  face.reason = ''
  hint.value = '正在通过本机摄像头识别人脸…'
  serverCamera.tick = Date.now()
  serverPreviewTimer = setInterval(() => {
    serverCamera.tick = Date.now()
  }, 700)
  const interval = session.livenessEnabled ? 4500 : 2000
  faceTimer = setInterval(attemptServerFaceLogin, interval)
  attemptServerFaceLogin()
}

async function attemptServerFaceLogin() {
  if (faceBusy) return
  faceBusy = true
  try {
    await authApi.serverFaceLogin()
    stopFaceLogin()
    window.location.href = '/'
  } catch (err) {
    const message = String((err && err.message) || '')
    if (/仅限本机|摄像头不可用|摄像头正被|未找到摄像头|识别引擎|自测模式/.test(message)) {
      // the server camera cannot serve this login: fall back to the browser
      serverCamera.available = false
      stopFaceLogin()
      startBrowserFaceLogin()
      face.reason = '本机摄像头不可用，已切换为浏览器摄像头'
      return
    }
    hint.value = friendlyError(err)
  } finally {
    faceBusy = false
  }
}

async function startBrowserFaceLogin() {
  face.starting = true
  face.reason = ''
  usingServerCamera.value = false
  try {
    cameraStream = await navigator.mediaDevices.getUserMedia({
      video: {width: {ideal: 1280}, height: {ideal: 720}},
      audio: false,
    })
  } catch {
    face.starting = false
    face.reason = '无法访问摄像头，请改用密码登录'
    return
  }
  face.running = true
  face.starting = false
  await nextTick()
  const element = cameraVideo.value
  if (element) {
    element.srcObject = cameraStream
    try {
      await element.play()
    } catch {
      // muted + playsinline should prevent this
    }
  }
  hint.value = '正在通过人脸识别登录…'
  const interval = session.livenessEnabled ? 4500 : 2000
  faceTimer = setInterval(attemptFaceLogin, interval)
}

function stopFaceLogin() {
  if (faceTimer) {
    clearInterval(faceTimer)
    faceTimer = null
  }
  if (serverPreviewTimer) {
    clearInterval(serverPreviewTimer)
    serverPreviewTimer = null
  }
  usingServerCamera.value = false
  if (cameraStream) {
    cameraStream.getTracks().forEach((track) => track.stop())
    cameraStream = null
  }
  face.running = false
}

function captureFrame(element) {
  const canvas = document.createElement('canvas')
  canvas.width = element.videoWidth
  canvas.height = element.videoHeight
  canvas.getContext('2d').drawImage(element, 0, 0)
  return new Promise((resolve) => {
    canvas.toBlob((blob) => resolve(blob), 'image/jpeg', 0.85)
  })
}

async function attemptFaceLogin() {
  const element = cameraVideo.value
  if (!element || !element.videoWidth || faceBusy) return
  faceBusy = true
  try {
    if (!session.livenessEnabled) {
      const blob = await captureFrame(element)
      if (!blob) return
      await meApi.faceLogin(new File([blob], 'login.jpg', {type: 'image/jpeg'}))
      stopFaceLogin()
      window.location.href = '/'
      return
    }

    // liveness mode: capture 1 primary + 3 liveness frames with natural
    // spacing so facial micro-movement is detectable
    hint.value = '正在采集多帧画面进行活体验证…'
    const form = new FormData()
    const primary = await captureFrame(element)
    if (!primary) return
    form.append('image', primary, 'login.jpg')
    for (let i = 0; i < 3; i++) {
      await new Promise((resolve) => setTimeout(resolve, 450))
      const frame = await captureFrame(element)
      if (frame) {
        form.append('liveness', frame, `frame${i}.jpg`)
        face.livenessFrames = i + 1
      }
    }
    hint.value = '正在验证…'
    await meApi.faceLoginLiveness(form)
    stopFaceLogin()
    window.location.href = '/'
  } catch (err) {
    hint.value = friendlyError(err)
  } finally {
    faceBusy = false
  }
}
</script>

<template>
  <div class="login-wrap">
    <form class="panel login" @submit.prevent="tab === 'password' ? submit() : null">
      <img src="/logo.svg" alt="logo" class="logo" />
      <h2>人脸识别服务</h2>
      <div class="tabs" role="tablist">
        <button type="button" :class="{active: tab === 'password'}" role="tab" @click="switchTab('password')">密码登录</button>
        <button type="button" :class="{active: tab === 'face'}" role="tab" @click="switchTab('face')">人脸登录</button>
      </div>

      <template v-if="tab === 'password'">
        <div class="field">
          <label for="username">用户名</label>
          <input id="username" v-model="form.username" autocomplete="username" spellcheck="false" />
        </div>
        <div class="field">
          <label for="password">密码</label>
          <input id="password" v-model="form.password" type="password" autocomplete="current-password" />
        </div>
        <p v-if="error" class="error">{{ error }}</p>
        <button class="primary block" type="submit" :disabled="busy">
          {{ busy ? '正在登录…' : '登录' }}
        </button>
        <a v-if="session.oidcConfigured" class="sso" href="/api/v1/auth/oauth/start">
          使用 SSO 登录
        </a>
      </template>

      <template v-else>
        <div class="camera">
          <div v-if="usingServerCamera && face.running" class="server-camera">
            <img
              v-show="previewOk"
              :src="previewUrl"
              alt="本机摄像头画面"
              @load="previewOk = true"
              @error="previewOk = false"
            />
            <span v-if="!previewOk" class="muted">正在打开本机摄像头…</span>
          </div>
          <video v-else-if="face.running" ref="cameraVideo" playsinline muted></video>
          <div v-else class="camera-off muted">
            {{ face.starting ? '正在打开摄像头…' : (face.reason || '摄像头未启动') }}
          </div>
        </div>
        <p v-if="hint || face.reason" class="hint">{{ face.reason || hint }}</p>
        <p v-if="serverCamera.available && !face.running" class="muted small">
          将使用本机（服务端）摄像头刷脸，无需浏览器摄像头授权。
        </p>
        <p class="muted small">未绑定人脸的账号需先在登录后前往“我的人脸”录入。</p>
      </template>
    </form>
  </div>
</template>

<style scoped>
.login-wrap {
  min-height: 70vh;
  display: flex;
  align-items: center;
  justify-content: center;
}

.login {
  width: min(380px, calc(100vw - 32px));
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
}

.logo {
  width: 56px;
  height: 56px;
}

.login h2 {
  margin: 8px 0 0;
}

.tabs {
  display: flex;
  gap: 8px;
  margin: 10px 0 4px;
}

.tabs button {
  padding: 6px 16px;
  border-radius: 999px;
  border: 1px solid var(--line);
  background: var(--bg);
  color: var(--muted);
  font-size: 14px;
}

.tabs button.active {
  background: rgba(37, 99, 235, 0.1);
  border-color: var(--primary);
  color: var(--primary);
  font-weight: 600;
}

.field {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin: 10px 0 0;
}

.field label {
  font-size: 13px;
  color: var(--muted);
}

.field input {
  width: 100%;
}

.block {
  width: 100%;
  margin-top: 16px;
}

.error {
  width: 100%;
  color: var(--danger);
  background: rgba(239, 68, 68, 0.08);
  border-radius: 8px;
  padding: 8px 12px;
  font-size: 14px;
  margin: 8px 0 0;
}

.camera {
  width: 100%;
  aspect-ratio: 4 / 3;
  border-radius: 8px;
  overflow: hidden;
  background: #101827;
  margin-top: 10px;
  display: flex;
  align-items: center;
  justify-content: center;
}

.camera video,
.camera img {
  width: 100%;
  height: 100%;
  object-fit: cover;
}

.server-camera {
  width: 100%;
  height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
}

.hint {
  font-size: 13px;
  color: var(--muted);
  margin: 8px 0 0;
}

.small {
  font-size: 12px;
  margin-top: 4px;
}

.sso {
  margin-top: 12px;
  font-size: 14px;
  color: var(--primary);
  text-decoration: none;
}
</style>
