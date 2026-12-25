<script setup>
import {nextTick, onMounted, onUnmounted, reactive, ref} from 'vue'
import {meApi} from '../api'
import {friendlyError} from '../errors'
import EmployeeBinding from '../components/EmployeeBinding.vue'

const notice = ref('')
const profile = ref(null)
const loading = ref(false)
const saving = ref(false)
const faces = ref([])
const camera = reactive({running: false, starting: false, error: '', captured: 0})
const cameraVideo = ref(null)
let cameraStream = null
let captureTimer = null
let generation = 0
let noticeTimer, listing, mutation
let disposed = false

function setNotice(text) {
  if (disposed) return
  clearTimeout(noticeTimer)
  notice.value = text
  if (text) noticeTimer = setTimeout(() => (notice.value = ''), 5000)
}

async function load(message = '') {
  if (disposed) return
  listing?.abort()
  const controller = new AbortController()
  listing = controller
  loading.value = true
  try {
    const data = await meApi.listFaces(controller.signal)
    if (controller.signal.aborted) return
    if (data.employee) stopCamera()
    profile.value = data
    faces.value = data.data || []
    setNotice(message)
  } catch (error) {
    if (controller.signal.aborted) return
    profile.value = null
    stopCamera()
    setNotice(friendlyError(error))
  } finally {
    if (listing === controller) loading.value = false
  }
}

function onUpload(event) {
  const files = Array.from(event.target.files || [])
  event.target.value = ''
  if (!files.length) return
  uploadFile(files[0])
}

async function uploadFile(file) {
  if (saving.value || loading.value || !profile.value || profile.value.employee || disposed) return
  saving.value = true
  mutation = new AbortController()
  try {
    await meApi.addFace(file, mutation.signal)
    await load('已录入独立人脸样本')
  } catch (error) {
    setNotice(friendlyError(error))
  } finally {
    saving.value = false
  }
}

async function removeFace(face) {
  if (saving.value || loading.value) return
  if (!window.confirm('确定删除这条人脸样本？删除后该样本不再参与人脸登录。')) return
  saving.value = true
  mutation = new AbortController()
  try {
    await meApi.deleteFace(face.id, mutation.signal)
    await load('样本已删除')
  } catch (error) {
    setNotice(friendlyError(error))
  } finally {
    saving.value = false
  }
}

async function startCamera() {
  if (camera.running || camera.starting) return
  camera.starting = true
  camera.error = ''
  camera.captured = 0
  const current = ++generation
  try {
    const stream = await navigator.mediaDevices.getUserMedia({
      video: {width: {ideal: 1280}, height: {ideal: 720}},
      audio: false,
    })
    if (current !== generation) {
      stream.getTracks().forEach(track => track.stop())
      return
    }
    cameraStream = stream
    camera.running = true
    camera.starting = false
    await nextTick()
    if (current !== generation) return
    cameraVideo.value.srcObject = stream
    await cameraVideo.value.play()
    if (current === generation) captureTimer = setInterval(capture, 2500)
  } catch {
    if (current !== generation) return
    stopCamera()
    camera.error = '无法访问摄像头，请改用图片上传'
  }
}

function stopCamera() {
  generation++
  camera.starting = false
  camera.error = ''
  if (cameraVideo.value) cameraVideo.value.srcObject = null
  if (captureTimer) {
    clearInterval(captureTimer)
    captureTimer = null
  }
  if (cameraStream) {
    cameraStream.getTracks().forEach((track) => track.stop())
    cameraStream = null
  }
  camera.running = false
}

function capture() {
  const current = generation
  const element = cameraVideo.value
  if (!element || !element.videoWidth || saving.value || loading.value) return
  const canvas = document.createElement('canvas')
  canvas.width = element.videoWidth
  canvas.height = element.videoHeight
  canvas.getContext('2d').drawImage(element, 0, 0)
  canvas.toBlob((blob) => {
    if (!blob || current !== generation || saving.value || loading.value) return
    camera.captured++
    uploadFile(new File([blob], `me-${Date.now()}.jpg`, {type: 'image/jpeg'}))
  }, 'image/jpeg', 0.9)
}

function visibilityChanged() {
  if (document.hidden) stopCamera()
}
onMounted(() => {
  load()
  document.addEventListener('visibilitychange', visibilityChanged)
})
onUnmounted(() => {
  disposed = true
  document.removeEventListener('visibilitychange', visibilityChanged)
  listing?.abort()
  mutation?.abort()
  clearTimeout(noticeTimer)
  stopCamera()
})
</script>

<template>
  <div class="me">
    <p v-if="notice" class="notice">{{ notice }}</p>
    <section class="panel" :aria-busy="loading">
      <h3>我的人脸</h3>
      <p v-if="!profile && loading" class="muted">正在读取人脸信息…</p>
      <button v-else-if="!profile" @click="load()">重新加载</button>
      <template v-else>
        <p v-if="profile.employee" class="muted">刷脸登录使用以下员工的最新人脸样本，无需重复录入。解除关联或删除员工后，原有独立样本将恢复使用。</p>
        <p v-else-if="profile.can_bind" class="muted">已有员工档案？直接使用员工人脸登录，样本随档案同步，无需重新录入。</p>
        <EmployeeBinding :user-id="profile.user_id" :employee="profile.employee" :can-bind="profile.can_bind"
          :disabled="loading || saving" @editing="stopCamera" @changed="load" />
        <p v-if="profile.employee && faces.length" class="muted">已保留 {{ faces.length }} 张独立样本，关联期间暂停使用。</p>
      </template>
    </section>
    <section v-if="profile && !profile.employee" class="panel">
      <header class="row">
        <div>
          <h3>独立录入</h3>
          <p class="muted">不关联员工时，可上传照片或使用摄像头录入 3～5 张不同姿态的人脸。</p>
        </div>
        <div class="actions">
          <label class="primary upload">
            上传人脸照片
            <input type="file" accept="image/jpeg,image/png,image/webp" :disabled="saving || loading" hidden @change="onUpload" />
          </label>
          <button v-if="!camera.running && !camera.starting" :disabled="loading" @click="startCamera">摄像头录入</button>
          <button v-else class="danger" @click="stopCamera">{{ camera.starting ? '取消打开' : `停止（已采 ${camera.captured} 张）` }}</button>
        </div>
      </header>
      <div v-if="camera.running || camera.error" class="camera">
        <video v-if="camera.running" ref="cameraVideo" playsinline muted></video>
        <p v-if="camera.error" class="muted">{{ camera.error }}</p>
      </div>
      <p v-if="!faces.length" class="muted empty">暂无独立样本。</p>
      <div v-else class="samples">
        <div v-for="face in faces" :key="face.id" class="sample">
          <strong>样本 {{ face.id }}</strong>
          <span class="muted">
            质量 {{ face.quality_score ? Math.round(face.quality_score * 100) + '%' : '—' }}
            · {{ face.created_at }}
          </span>
          <button class="link danger" :disabled="loading || saving" @click="removeFace(face)">删除</button>
        </div>
      </div>
    </section>
  </div>
</template>

<style scoped>
.me {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.notice {
  border-radius: 8px;
  padding: 10px 14px;
  background: rgba(37, 99, 235, 0.08);
  color: var(--primary-dark);
}

.row {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
}

h3 {
  margin: 0 0 4px;
}

.actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

label.upload {
  display: inline-block;
  padding: 8px 16px;
  border-radius: 8px;
  background: var(--primary);
  color: #fff;
  font-size: 14px;
  cursor: pointer;
  white-space: nowrap;
}

button.danger {
  border-color: var(--danger);
  color: var(--danger);
}

.camera {
  margin-top: 12px;
  border-radius: 8px;
  overflow: hidden;
  background: #101827;
}

.camera video {
  width: 100%;
  max-height: 280px;
  object-fit: contain;
  display: block;
}

.samples {
  margin-top: 12px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.sample {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 8px;
  font-size: 14px;
}

.sample strong {
  min-width: 64px;
}

.sample span {
  flex: 1;
  overflow-wrap: anywhere;
  font-size: 13px;
}

.link {
  border: none;
  background: none;
  padding: 0;
  font-size: 13px;
  cursor: pointer;
  color: var(--danger);
}

.empty {
  padding: 14px 0;
  margin: 8px 0 0;
}
.row, .actions, .sample { flex-wrap: wrap; }
@media (max-width: 600px) {
  button, label.upload { min-height: 44px; }
  label.upload { padding-block: 12px; }
}
</style>
