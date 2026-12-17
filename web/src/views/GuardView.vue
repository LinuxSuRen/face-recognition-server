<script setup>
import {computed, onMounted, onUnmounted, reactive, ref} from 'vue'
import {guardApi} from '../api'
import {formatScore, friendlyError} from '../errors'

// The guard page mirrors the server state: it never decides anything itself,
// it only edits the persisted configuration and renders the audit trail.
const notice = ref('')
const busy = ref(false)
// dirty keeps the 2s status poll from overwriting what the admin is typing.
const dirty = ref(false)
const status = reactive({
  enabled: false,
  running: false,
  ready: false,
  locker: '',
  detail: '',
  source: '',
  lock_after_seconds: 3,
  cooldown_seconds: 30,
  known_faces: 0,
  unknown_faces: 0,
  unusable_faces: 0,
  faces: [],
  triggering: false,
  unknown_since: '',
  last_frame_at: '',
  last_analysis_at: '',
  last_lock_at: '',
  last_lock_reason: '',
  last_error: '',
  has_frame: false,
})
const form = reactive({enabled: false, source: '', lock_after_seconds: 3, cooldown_seconds: 30})
const events = ref([])
const eventPage = reactive({page: 1, pageSize: 10, total: 0})
const frameTick = ref(0)
const frameBroken = ref(false)
let pollTimer = null
let lastSeenLockAt = ''

const stateText = computed(() => {
  if (!status.enabled) return '未启用'
  if (status.running && status.ready) return status.triggering ? '检测到陌生人，正在计时' : '守护中'
  if (status.running) return '正在连接摄像头'
  return '已启用但未运行'
})

const stateClass = computed(() => {
  if (!status.enabled || !status.running) return 'idle'
  if (!status.ready) return 'warn'
  return status.triggering ? 'warn' : 'ok'
})

const sourceHint = computed(() => {
  if (status.source.startsWith('image:')) {
    return '当前为自测模式：循环播放一张静态图片，用于在没有摄像头时验证整条链路。'
  }
  return '摄像头设备（Linux V4L2），例如 /dev/video0；没有摄像头时可填 image:/绝对路径/照片.jpg 自测。'
})

function setNotice(text) {
  notice.value = text
  if (text) setTimeout(() => (notice.value === text ? (notice.value = '') : null), 6000)
}

function applyStatus(data) {
  Object.assign(status, data)
  status.faces = data.faces || []
  if (!busy.value && !dirty.value) {
    Object.assign(form, {
      enabled: data.enabled,
      source: data.source,
      lock_after_seconds: data.lock_after_seconds,
      cooldown_seconds: data.cooldown_seconds,
    })
  }
  if (data.running && data.has_frame) {
    frameTick.value = Date.now()
    frameBroken.value = false
  }
  if (data.last_lock_at && data.last_lock_at !== lastSeenLockAt) {
    lastSeenLockAt = data.last_lock_at
    loadEvents(1)
  }
}

async function loadStatus() {
  try {
    const data = await guardApi.status()
    applyStatus(data)
  } catch (error) {
    setNotice(friendlyError(error))
  }
}

async function loadEvents(page = eventPage.page) {
  try {
    const data = await guardApi.listEvents({page, page_size: eventPage.pageSize})
    events.value = data.data || []
    eventPage.total = data.total || 0
    eventPage.page = data.page || page
  } catch (error) {
    setNotice(friendlyError(error))
  }
}

async function saveConfiguration() {
  busy.value = true
  try {
    const data = await guardApi.updateConfiguration({
      enabled: form.enabled,
      source: form.source.trim(),
      lock_after_seconds: Number(form.lock_after_seconds),
      cooldown_seconds: Number(form.cooldown_seconds),
    })
    applyStatus(data)
    dirty.value = false
    setNotice(form.enabled ? '屏幕守护已开启' : '屏幕守护已关闭')
  } catch (error) {
    setNotice(friendlyError(error))
  } finally {
    busy.value = false
  }
}

async function testLock() {
  if (!window.confirm('立即锁定本机屏幕？锁定后需要输入系统密码解锁。')) return
  busy.value = true
  try {
    await guardApi.lock()
    setNotice('已发送锁屏命令')
    await loadStatus()
  } catch (error) {
    setNotice(friendlyError(error))
  } finally {
    busy.value = false
  }
}

function eventKindText(kind) {
  return kind === 'lock_failed' ? '锁屏失败' : '已锁屏'
}

function eventReasonText(reason) {
  return reason === 'manual_test' ? '手动测试' : '未录入人脸'
}

function faceStatusText(face) {
  if (face.status === 'known') return face.name || '员工'
  if (face.status === 'unusable') return '人脸质量不足'
  return '陌生人'
}

onMounted(() => {
  loadStatus()
  loadEvents(1)
  pollTimer = setInterval(loadStatus, 2000)
})

onUnmounted(() => {
  if (pollTimer) clearInterval(pollTimer)
})
</script>

<template>
  <div class="guard-page">
    <p v-if="notice" class="notice">{{ notice }}</p>

    <section class="panel">
      <header class="head">
        <div>
          <h3>屏幕守护</h3>
          <p class="muted">
            摄像头识别到未录入人脸、且画面中没有已录入人员时，本机自动锁屏。锁屏由服务器进程调用系统命令完成，关闭浏览器后仍然生效。
          </p>
        </div>
        <span class="state" :class="stateClass">
          <i class="dot"></i>{{ stateText }}
        </span>
      </header>
      <p v-if="status.detail" class="muted">状态：{{ status.detail }}</p>
      <p v-if="status.last_error" class="error">{{ status.last_error }}</p>

      <div class="actions">
        <button class="primary" :disabled="busy" @click="testLock">立即测试锁屏</button>
        <span class="muted">用于验证锁屏命令是否可用，不需要摄像头。</span>
      </div>
    </section>

    <section class="panel">
      <header class="head">
        <h3>守护设置</h3>
      </header>
      <div class="setting-row">
        <div>
          <strong>启用屏幕守护</strong>
          <p class="muted">开启后服务器后台持续分析摄像头画面；识别引擎未加载时无法开启。</p>
        </div>
        <label class="switch">
          <input v-model="form.enabled" type="checkbox" @change="dirty = true" />
          <span class="slider"></span>
        </label>
      </div>

      <div class="field">
        <label for="guard-source">视频源</label>
        <input
          id="guard-source"
          v-model="form.source"
          placeholder="/dev/video0"
          spellcheck="false"
          @input="dirty = true"
        />
        <p class="muted">{{ sourceHint }}</p>
      </div>

      <div class="field-row">
        <div class="field">
          <label for="guard-delay">触发延迟（秒）</label>
          <input
            id="guard-delay"
            v-model.number="form.lock_after_seconds"
            type="number"
            min="1"
            max="60"
            @input="dirty = true"
          />
          <p class="muted">未录入人脸需要持续出现这么久才锁屏，可避免路人一掠而过。</p>
        </div>
        <div class="field">
          <label for="guard-cooldown">冷却时间（秒）</label>
          <input
            id="guard-cooldown"
            v-model.number="form.cooldown_seconds"
            type="number"
            min="5"
            max="3600"
            @input="dirty = true"
          />
          <p class="muted">锁屏后的静默期，防止陌生人停留在镜头前时反复锁屏。</p>
        </div>
      </div>

      <div class="actions">
        <button class="primary" :disabled="busy" @click="saveConfiguration">{{ busy ? '正在保存…' : '保存设置' }}</button>
        <span class="muted">锁屏方式：{{ status.locker || '未检测到可用的锁屏命令' }}</span>
      </div>
    </section>

    <section class="panel">
      <header class="head">
        <h3>当前画面</h3>
        <span class="muted">
          <template v-if="status.last_analysis_at">最近分析 {{ status.last_analysis_at }}</template>
          <template v-else>尚无分析结果</template>
        </span>
      </header>
      <div class="viewer">
        <div class="stage">
          <img
            v-if="status.running && status.has_frame && !frameBroken"
            :src="`/api/v1/guard/frame?t=${frameTick}`"
            alt="守护摄像头画面"
            @error="frameBroken = true"
          />
          <div v-else class="placeholder muted">
            {{ status.running ? '正在等待摄像头画面…' : '启用屏幕守护后这里显示摄像头画面。' }}
          </div>
        </div>
        <aside class="faces">
          <p class="muted">
            员工 {{ status.known_faces }} · 陌生人 {{ status.unknown_faces }} · 质量不足 {{ status.unusable_faces }}
          </p>
          <p v-if="status.triggering" class="warning">
            已连续检测到未录入人脸<template v-if="status.unknown_since">（自 {{ status.unknown_since }} 起）</template>，达到触发延迟后会立即锁屏。
          </p>
          <ul>
            <li v-for="(face, index) in status.faces" :key="index" :class="face.status">
              <span class="dot"></span>
              <div class="copy">
                <strong>{{ faceStatusText(face) }}</strong>
                <small>{{ face.status === 'known' ? '已录入人脸' : face.status === 'unknown' ? '未录入人脸' : '无法比对' }}</small>
              </div>
              <span class="score">{{ face.status === 'unusable' ? '—' : formatScore(face.similarity) }}</span>
            </li>
          </ul>
          <p v-if="!status.faces.length" class="muted">画面中没有检测到人脸。</p>
        </aside>
      </div>
    </section>

    <section class="panel">
      <header class="head">
        <h3>锁屏记录</h3>
        <span class="muted">触发锁屏时保存了一张画面，便于回溯是谁触发的</span>
      </header>
      <table v-if="events.length">
        <thead>
          <tr><th>时间</th><th>结果</th><th>原因</th><th>画面人数</th><th>最相似度</th><th>照片</th></tr>
        </thead>
        <tbody>
          <tr v-for="event in events" :key="event.id">
            <td>{{ event.created_at }}</td>
            <td :class="event.kind === 'lock_failed' ? 'failed' : 'locked'">{{ eventKindText(event.kind) }}</td>
            <td>{{ eventReasonText(event.reason) }}</td>
            <td>员工 {{ event.known_count }} / 陌生人 {{ event.unknown_count }}</td>
            <td>{{ formatScore(event.best_similarity) }}</td>
            <td>
              <img
                v-if="event.image_mime_type"
                :src="event.image_mime_type"
                alt="触发画面"
                class="snapshot"
                loading="lazy"
              />
              <span v-else class="muted">—</span>
            </td>
          </tr>
        </tbody>
      </table>
      <p v-else class="muted">还没有锁屏记录。</p>
      <div v-if="eventPage.total > eventPage.pageSize" class="pager">
        <button :disabled="eventPage.page <= 1" @click="loadEvents(eventPage.page - 1)">上一页</button>
        <span class="muted">{{ eventPage.page }} / {{ Math.ceil(eventPage.total / eventPage.pageSize) }}</span>
        <button :disabled="eventPage.page * eventPage.pageSize >= eventPage.total" @click="loadEvents(eventPage.page + 1)">下一页</button>
      </div>
    </section>
  </div>
</template>

<style scoped>
.guard-page {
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

.head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  margin-bottom: 12px;
}

.head h3 {
  margin: 0 0 4px;
}

.head .muted {
  margin: 0;
  max-width: 720px;
}

.state {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
  font-size: 13px;
  padding: 4px 10px;
  border-radius: 999px;
  color: var(--muted);
  background: var(--bg);
}

.state .dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: #94a3b8;
}

.state.ok {
  color: #047857;
  background: rgba(16, 185, 129, 0.1);
}

.state.ok .dot {
  background: var(--ok);
}

.state.warn {
  color: #b45309;
  background: rgba(245, 158, 11, 0.12);
}

.state.warn .dot {
  background: #f59e0b;
}

.error {
  color: var(--danger);
  background: rgba(239, 68, 68, 0.08);
  border-radius: 8px;
  padding: 8px 12px;
  font-size: 14px;
}

.warning {
  color: #b45309;
  background: rgba(245, 158, 11, 0.12);
  border-radius: 8px;
  padding: 8px 12px;
  font-size: 13px;
}

.actions {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-top: 16px;
}

.setting-row {
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 12px 0;
  border-bottom: 1px solid var(--line);
}

.setting-row > div {
  flex: 1;
}

.setting-row strong {
  display: block;
  margin-bottom: 4px;
}

.setting-row p {
  margin: 0;
}

.field {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-top: 16px;
}

.field-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 16px;
}

.field label {
  font-size: 14px;
  font-weight: 600;
}

.field p {
  margin: 0;
}

.viewer {
  display: grid;
  grid-template-columns: minmax(320px, 1.6fr) minmax(240px, 1fr);
  gap: 16px;
  margin-top: 12px;
}

.stage {
  position: relative;
  border-radius: 8px;
  overflow: hidden;
  background: #101827;
  aspect-ratio: 16 / 9;
}

.stage img {
  width: 100%;
  height: 100%;
  object-fit: contain;
  display: block;
}

.placeholder {
  position: absolute;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
}

.faces ul {
  list-style: none;
  margin: 8px 0 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.faces li {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 8px;
}

.faces li .dot {
  width: 10px;
  height: 10px;
  border-radius: 50%;
  flex-shrink: 0;
  background: #94a3b8;
}

.faces li.known .dot {
  background: var(--ok);
}

.faces li.unknown .dot {
  background: var(--danger);
}

.faces li.unusable .dot {
  background: #94a3b8;
}

.faces .copy {
  display: flex;
  flex-direction: column;
  min-width: 0;
  flex: 1;
}

.faces .copy small {
  color: var(--muted);
}

.faces .score {
  font-variant-numeric: tabular-nums;
  color: var(--muted);
}

table {
  width: 100%;
  border-collapse: collapse;
  font-size: 14px;
}

th, td {
  text-align: left;
  padding: 8px 10px;
  border-bottom: 1px solid var(--line);
}

th {
  color: var(--muted);
  font-weight: 600;
  font-size: 13px;
}

td.locked {
  color: #047857;
}

td.failed {
  color: var(--danger);
}

.snapshot {
  width: 96px;
  height: 54px;
  object-fit: cover;
  border-radius: 4px;
  border: 1px solid var(--line);
}

.pager {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 12px;
  margin-top: 12px;
}

.switch {
  position: relative;
  display: inline-block;
  width: 44px;
  height: 24px;
  flex-shrink: 0;
}

.switch input {
  opacity: 0;
  width: 0;
  height: 0;
}

.switch .slider {
  position: absolute;
  cursor: pointer;
  inset: 0;
  background: var(--line);
  border-radius: 24px;
  transition: 0.3s;
}

.switch .slider::before {
  position: absolute;
  content: "";
  height: 18px;
  width: 18px;
  left: 3px;
  bottom: 3px;
  background: #fff;
  border-radius: 50%;
  transition: 0.3s;
}

.switch input:checked + .slider {
  background: var(--primary);
}

.switch input:checked + .slider::before {
  transform: translateX(20px);
}

@media (max-width: 900px) {
  .viewer {
    grid-template-columns: 1fr;
  }

  .field-row {
    grid-template-columns: 1fr;
  }
}
</style>
