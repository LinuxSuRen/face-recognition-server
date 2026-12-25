<script setup>
import {computed, onMounted, onUnmounted, reactive, ref} from 'vue'
import {facesApi, guardApi} from '../api'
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
  present_multiplier: 2,
  trusted_grace_seconds: 10,
  person_detection: true,
  person_reid: true,
  reid_threshold: 0.5,
  trigger: 'unknown_face',
  trust_mode: 'all',
  trusted_employee_ids: [],
  wake_on_trusted: false,
  wake_delay_seconds: 2,
  wake_cooldown_seconds: 30,
  require_eyes_open: false,
  eyes_idle_seconds: 60,
  eyes_confirm_seconds: 8,
  eyes_open_supported: false,
  waker: '',
  last_wake_at: '',
  known_faces: 0,
  unknown_faces: 0,
  unusable_faces: 0,
  faces: [],
  triggering: false,
  triggering_since: '',
  last_frame_at: '',
  last_analysis_at: '',
  last_lock_at: '',
  last_lock_reason: '',
  last_error: '',
  has_frame: false,
  trusted_present: false,
  session_active: false,
  trusted_name: '',
  reid_similarity: 0,
  present: false,
  motion: 0,
  persons: [],
})
const form = reactive({
  enabled: false,
  source: '',
  lock_after_seconds: 3,
  cooldown_seconds: 30,
  present_multiplier: 2,
  trusted_grace_seconds: 10,
  trigger: 'unknown_face',
  trust_mode: 'all',
  trusted_employee_ids: [],
  wake_on_trusted: false,
  wake_delay_seconds: 2,
  wake_cooldown_seconds: 30,
  require_eyes_open: false,
  eyes_idle_seconds: 60,
  eyes_confirm_seconds: 8,
  person_detection: true,
  person_reid: true,
  reid_threshold: 0.5,
})
// employees available for the trust allowlist
const employees = ref([])
const employeeTotal = ref(0)
const trustSearch = ref('')
const filteredEmployees = computed(() => {
  const keyword = trustSearch.value.trim().toLowerCase()
  if (!keyword) return employees.value
  return employees.value.filter((employee) => {
    const haystack = `${employee.name} ${employee.employee_no} ${employee.department || ''}`.toLowerCase()
    return haystack.includes(keyword)
  })
})
const trustedNames = computed(() => {
  const names = new Map(employees.value.map((employee) => [employee.id, employee.name]))
  return form.trusted_employee_ids.map((id) => names.get(id) || `#${id}`)
})
// the camera list comes from the server (V4L2 discovery); a still-picture
// self-test path or a hand-typed spec stays selectable as "自定义"
const sources = ref([])
const customSource = ref(false)
const sourceChoices = computed(() => {
  const choices = sources.value.slice()
  if (form.source && !choices.some((option) => option.value === form.source)) {
    choices.push({value: form.source, label: `当前配置：${form.source}`, kind: 'custom'})
  }
  return choices
})
const sourceSelection = computed({
  get() {
    return customSource.value ? '__custom__' : form.source
  },
  set(value) {
    dirty.value = true
    if (value === '__custom__') {
      customSource.value = true
      return
    }
    customSource.value = false
    form.source = value
  },
})
const triggerOptions = [
  {value: 'unknown_face', label: '出现未授信的人（陌生人）'},
  {value: 'no_known_face', label: '画面中没有授信的人（人离开或来了陌生人）'},
  {value: 'no_face', label: '画面里完全没有脸'},
]
const trustOptions = [
  {value: 'all', label: '全部已录入人员（员工库 + 平台账号人脸）'},
  {value: 'allowlist', label: '仅限指定的员工清单'},
]
const triggerText = computed(() => triggerOptions.find((option) => option.value === status.trigger)?.label || '检测到未录入的人')
const events = ref([])
const eventPage = reactive({page: 1, pageSize: 10, total: 0})
const frameTick = ref(0)
const frameBroken = ref(false)
let pollTimer = null
let lastSeenLockAt = ''

const stateText = computed(() => {
  if (!status.enabled) return '未启用'
  if (status.running && status.ready) return status.triggering ? '正在计时' : '守护中'
  if (status.running) return '正在连接摄像头'
  return '已启用但未运行'
})

const stateClass = computed(() => {
  if (!status.enabled || !status.running) return 'idle'
  if (!status.ready) return 'warn'
  return status.triggering ? 'warn' : 'ok'
})

// decisionRows explains, in human terms, why the guard is or is not locking.
const decisionRows = computed(() => {
  if (!status.enabled || !status.running) return []
  const personCount = (status.persons || []).length
  const similarity = status.session_active && status.reid_similarity > 0
    ? `${(status.reid_similarity * 100).toFixed(0)}%`
    : '—'
  return [
    {label: '受信人', value: status.session_active ? (status.trusted_name || '已识别') : '无（未见受信人脸）'},
    {label: '在场会话', value: status.session_active ? '已建立' : '未建立'},
    {label: '人体检测', value: `${personCount} 人`},
    {label: '外貌相似度', value: similarity},
    {label: '结论', value: status.trusted_present ? '受信人在场，不锁屏' : '无受信人在场，计时锁定', highlight: true},
  ]
})

// reidSimilarityText renders the live body-vs-session similarity, or a dash
// when there is no session or no body to compare.
const reidSimilarityText = computed(() => {
  if (!status.session_active || status.reid_similarity < 0) return '—'
  return `${(status.reid_similarity * 100).toFixed(0)}%`
})

// reidVerdictText explains the re-identification decision step by step.
const reidVerdictText = computed(() => {
  if (!status.session_active) return '尚未识别到受信人，无法比对'
  if (status.known_faces > 0) return '正脸在场，无需依赖外貌比对'
  if (!status.persons || !status.persons.length) return '身体已离开画面，准备锁定'
  if (status.reid_similarity < 0) return '正在比对…'
  if (status.reid_similarity >= (status.reid_threshold || 0.5)) return '外貌一致：还是同一个人'
  return '外貌不一致：疑似换人'
})

const sourceHint = computed(() => {
  if (form.source.startsWith('image:')) {
    return '静态图片自测模式：循环播放这张图片，用于没有摄像头时验证整条链路。'
  }
  if (!sources.value.length) {
    return '本机没有发现可用的摄像头（V4L2 仅 Linux 支持）；可改用「自定义」填 image:/绝对路径/照片.jpg 自测，或填 RTSP 地址。'
  }
  return '下拉框里是本机检测到的摄像头；需要设备路径或图片自测时选「自定义」。'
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
      present_multiplier: data.present_multiplier ?? 2,
      trusted_grace_seconds: data.trusted_grace_seconds ?? 10,
      person_detection: data.person_detection ?? true,
      person_reid: data.person_reid ?? true,
      reid_threshold: data.reid_threshold ?? 0.5,
      trigger: data.trigger,
      trust_mode: data.trust_mode || 'all',
      trusted_employee_ids: data.trusted_employee_ids || [],
      wake_on_trusted: Boolean(data.wake_on_trusted),
      require_eyes_open: Boolean(data.require_eyes_open),
      eyes_idle_seconds: data.eyes_idle_seconds ?? 60,
      eyes_confirm_seconds: data.eyes_confirm_seconds ?? 8,
      wake_delay_seconds: data.wake_delay_seconds || 2,
      wake_cooldown_seconds: data.wake_cooldown_seconds || 30,
    })
    customSource.value = false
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

async function loadSources() {
  try {
    const data = await guardApi.sources()
    sources.value = data.data || []
  } catch (error) {
    setNotice(friendlyError(error))
  }
}

async function loadEmployees() {
  try {
    const data = await facesApi.listEmployees({page: 1, page_size: 200, include_disabled: false})
    employees.value = data.data || []
    employeeTotal.value = data.total || employees.value.length
  } catch (error) {
    setNotice(friendlyError(error))
  }
}

function toggleTrustedEmployee(id) {
  dirty.value = true
  const index = form.trusted_employee_ids.indexOf(id)
  if (index >= 0) {
    form.trusted_employee_ids.splice(index, 1)
    return
  }
  form.trusted_employee_ids.push(id)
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
      present_multiplier: Number(form.present_multiplier),
      trusted_grace_seconds: Number(form.trusted_grace_seconds),
      person_detection: Boolean(form.person_detection),
      person_reid: Boolean(form.person_reid),
      reid_threshold: Number(form.reid_threshold),
      trigger: form.trigger,
      trust_mode: form.trust_mode,
      trusted_employee_ids: form.trusted_employee_ids,
      wake_on_trusted: form.wake_on_trusted,
      require_eyes_open: form.require_eyes_open,
      eyes_idle_seconds: Number(form.eyes_idle_seconds),
      eyes_confirm_seconds: Number(form.eyes_confirm_seconds),
      wake_delay_seconds: Number(form.wake_delay_seconds),
      wake_cooldown_seconds: Number(form.wake_cooldown_seconds),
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

async function testWake() {
  busy.value = true
  try {
    await guardApi.wake()
    setNotice('已发送点亮屏幕命令')
    await loadStatus()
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
  if (kind === 'lock_failed') return '锁屏失败'
  if (kind === 'wake') return '已点亮屏幕'
  if (kind === 'wake_failed') return '点亮失败'
  return '已锁屏'
}

function eventReasonText(reason) {
  switch (reason) {
    case 'manual_test':
      return '手动测试'
    case 'no_known_face':
      return '画面中没有授信的人'
    case 'wake_on_trusted':
      return '授信人出现'
    case 'no_face':
      return '画面无人'
    default:
      return '未录入人脸'
  }
}

function faceStatusText(face) {
  if (face.status === 'known') return face.name || '员工'
  if (face.status === 'eyes_closed') return `${face.name || '员工'}（闭眼）`
  if (face.status === 'unusable') return '人脸质量不足'
  return '陌生人'
}

onMounted(() => {
  loadStatus()
  loadSources()
  loadEmployees()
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
            摄像头识别到未授信的人、或画面中没有授信的人时，本机自动锁屏。锁屏由服务器进程调用系统命令完成，关闭浏览器后仍然生效。
          </p>
        </div>
        <span class="state" :class="stateClass">
          <i class="dot"></i>{{ stateText }}
        </span>
      </header>
      <p v-if="status.detail" class="muted">状态：{{ status.detail }}</p>
      <p v-if="status.last_error" class="error">{{ status.last_error }}</p>

      <div v-if="status.running && status.ready" class="decision-basis">
        <strong>判定依据</strong>
        <div v-for="row in decisionRows" :key="row.label" class="decision-row">
          <span class="muted">{{ row.label }}</span>
          <span :class="row.highlight ? 'decision-highlight' : ''">{{ row.value }}</span>
        </div>
      </div>

      <div class="actions">
        <button class="primary" :disabled="busy" @click="testLock">立即测试锁屏</button>
        <button :disabled="busy || !status.waker" @click="testWake">立即测试点亮</button>
        <span class="muted">
          用于验证锁屏 / 点亮命令是否可用，不需要摄像头。
          <template v-if="!status.waker">当前平台没有可用的点亮方式。</template>
        </span>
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
        <label for="guard-trigger">触发条件</label>
        <select id="guard-trigger" v-model="form.trigger" @change="dirty = true">
          <option v-for="option in triggerOptions" :key="option.value" :value="option.value">
            {{ option.label }}
          </option>
        </select>
        <p class="muted">
          「没有授信的人」模式在连续 {{ form.lock_after_seconds }} 秒看不到信任名单中的人后锁屏，画面无人和来了陌生人都在其中；
          只想在镜头前彻底没人时锁屏，选「画面里完全没有脸」。
        </p>
      </div>

      <div class="field">
        <label for="guard-trust-mode">信任名单</label>
        <select id="guard-trust-mode" v-model="form.trust_mode" @change="dirty = true">
          <option v-for="option in trustOptions" :key="option.value" :value="option.value">
            {{ option.label }}
          </option>
        </select>
        <p class="muted">
          信任名单决定哪些人脸算「授信的人」。选择「仅限指定的员工清单」后，清单之外的任何人都按陌生人处理，
          包括已录入但没有选中的员工；平台账号在「我的人脸」绑定的人脸在该模式下也不被信任。
        </p>
      </div>

      <div v-if="form.trust_mode === 'allowlist'" class="trust-picker">
        <input v-model="trustSearch" placeholder="搜索姓名 / 工号 / 部门" spellcheck="false" @input="dirty = true" />
        <div class="trust-options">
          <label
            v-for="employee in filteredEmployees"
            :key="employee.id"
            class="trust-option"
            :class="{selected: form.trusted_employee_ids.includes(employee.id)}"
          >
            <input
              type="checkbox"
              :checked="form.trusted_employee_ids.includes(employee.id)"
              @change="toggleTrustedEmployee(employee.id)"
            />
            <span class="copy">
              <strong>{{ employee.name }}</strong>
              <small>
                {{ employee.employee_no }}<template v-if="employee.department"> · {{ employee.department }}</template>
              </small>
            </span>
          </label>
          <p v-if="!filteredEmployees.length" class="muted">
            {{ employees.length ? '没有匹配的员工。' : '员工库为空，请先在「人员与人脸」录入员工。' }}
          </p>
        </div>
        <p class="muted">
          已选 {{ form.trusted_employee_ids.length }} 名
          <template v-if="trustedNames.length">：{{ trustedNames.join('、') }}</template>
          <template v-if="employeeTotal > employees.length">（仅加载前 {{ employees.length }} 名，共 {{ employeeTotal }} 名）</template>
        </p>
      </div>

      <div class="setting-row">
        <div>
          <strong>授信人出现时点亮屏幕</strong>
          <p class="muted">
            屏幕锁定或熄屏时，如果镜头前出现信任名单中的人并持续一段时间，自动点亮显示器；
            确认已锁屏时会顺便按一次回车，直接显示密码/解锁输入框。
            只点亮屏幕，<strong>不会解除锁定</strong>，仍需密码或系统生物识别解锁。
          </p>
        </div>
        <label class="switch">
          <input v-model="form.wake_on_trusted" type="checkbox" :disabled="!status.waker" @change="dirty = true" />
          <span class="slider"></span>
        </label>
      </div>
      <p v-if="status.waker" class="muted">当前唤醒方式：{{ status.waker }}</p>
      <p v-else class="muted">
        当前平台不支持自动唤醒（Wayland/Windows 无标准接口）；可设置
        <code>FACE_RECOGNITION_WAKE_COMMAND</code> 指定唤醒命令。
      </p>
      <div v-if="form.wake_on_trusted" class="field-row">
        <div class="field">
          <label for="guard-wake-delay">唤醒延迟（秒）</label>
          <input
            id="guard-wake-delay"
            v-model.number="form.wake_delay_seconds"
            type="number"
            min="1"
            max="10"
            @input="dirty = true"
          />
          <p class="muted">授信人需要在镜头前持续这么久才点亮，避免路人一掠而过。</p>
        </div>
        <div class="field">
          <label for="guard-wake-cooldown">唤醒冷却（秒）</label>
          <input
            id="guard-wake-cooldown"
            v-model.number="form.wake_cooldown_seconds"
            type="number"
            min="5"
            max="300"
            @input="dirty = true"
          />
          <p class="muted">两次点亮之间的最小间隔；每个锁定周期最多点亮一次。</p>
        </div>
      </div>

      <div class="setting-row">
        <div>
          <strong>闭眼时视为不在场</strong>
          <p class="muted">
            信任名单里的人闭着眼睛休息时，不再算作「有授信人在场」；配合「画面中没有授信的人」
            触发条件即可在闭眼休息时自动锁屏。眼睛睁开的判定来自识别引擎的
            <code>open_closed_eye.onnx</code> 模型。
          </p>
        </div>
        <label class="switch">
          <input
            v-model="form.require_eyes_open"
            type="checkbox"
            :disabled="!status.eyes_open_supported"
            @change="dirty = true"
          />
          <span class="slider"></span>
        </label>
      </div>
      <p v-if="!status.eyes_open_supported" class="muted">
        识别引擎未加载眼睛状态模型，当前无法启用闭眼判定（模型会在首次启动时自动下载）。
      </p>
      <div v-if="form.require_eyes_open && status.eyes_open_supported" class="field-row">
        <div class="field">
          <label for="guard-eyes-idle">键鼠空闲门控（秒）</label>
          <input
            id="guard-eyes-idle"
            v-model.number="form.eyes_idle_seconds"
            type="number"
            min="0"
            max="3600"
            @input="dirty = true"
          />
          <p class="muted">
            只有键鼠空闲超过这么久才启用闭眼判定；正在打字/滑动时永不因眼睛误判锁屏。0 表示始终生效。
          </p>
        </div>
        <div class="field">
          <label for="guard-eyes-confirm">闭眼确认时长（秒）</label>
          <input
            id="guard-eyes-confirm"
            v-model.number="form.eyes_confirm_seconds"
            type="number"
            min="1"
            max="60"
            @input="dirty = true"
          />
          <p class="muted">连续多帧判为闭眼、且持续这么久才算「不在场」，避免单帧误判导致锁屏。</p>
        </div>
      </div>

      <div class="field">
        <label for="guard-source">视频源</label>
        <select id="guard-source" v-model="sourceSelection">
          <option v-for="option in sourceChoices" :key="option.value" :value="option.value">
            {{ option.label }}
          </option>
          <option value="__custom__">自定义…（设备路径 / 图片自测 / RTSP）</option>
        </select>
        <input
          v-if="sourceSelection === '__custom__'"
          v-model="form.source"
          placeholder="/dev/video0 或 image:/绝对路径/照片.jpg"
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

      <div class="field-row">
        <div class="field">
          <label for="guard-present-multiplier">在场超时倍数</label>
          <input
            id="guard-present-multiplier"
            v-model.number="form.present_multiplier"
            type="number"
            min="1"
            max="10"
            step="0.5"
            @input="dirty = true"
          />
          <p class="muted">
            画面里还有人（检测到人脸，或画面仍有动作）时，触发延迟乘以该倍数；画面完全没人时用基础延迟。
            用于避免短暂扭头、低头导致误锁。
          </p>
        </div>
        <div class="field">
          <label for="guard-trusted-grace">授信宽限期（秒）</label>
          <input
            id="guard-trusted-grace"
            v-model.number="form.trusted_grace_seconds"
            type="number"
            min="0"
            max="120"
            @input="dirty = true"
          />
          <p class="muted">最近一次看到授信人脸后，至少再保持不锁这么久；0 表示不使用宽限期。</p>
        </div>
      </div>

      <div class="setting-row">
        <div>
          <strong>对人的管控（人脸只是建立身份的入口）</strong>
          <p class="muted">
            识别到授信人脸后，会为这个人开启一个「在场会话」：只要身体还在画面、且外貌（行人重识别特征）与刚才一致，
            就持续认为受信人在场——低头、转头、拿东西都不锁屏。人离开画面、或换了一个人，才按离开锁定。
          </p>
        </div>
      </div>
      <div class="field-row">
        <div class="field">
          <label for="guard-person-detection">人体检测</label>
          <label class="switch">
            <input
              id="guard-person-detection"
              v-model="form.person_detection"
              type="checkbox"
              @change="dirty = true"
            />
            <span class="slider"></span>
          </label>
          <p class="muted">用 YOLOX 检测整人，作为「受信人还在画面」的信号。</p>
        </div>
        <div class="field">
          <label for="guard-person-reid">外貌一致性（换人检测）</label>
          <label class="switch">
            <input
              id="guard-person-reid"
              v-model="form.person_reid"
              type="checkbox"
              @change="dirty = true"
            />
            <span class="slider"></span>
          </label>
          <p class="muted">用行人重识别（ReID）特征判断「还是同一个人」；关闭后只要有人体就保持不锁。</p>
        </div>
      </div>
      <div class="field">
        <label for="guard-reid-threshold">外貌相似度阈值</label>
        <input
          id="guard-reid-threshold"
          v-model.number="form.reid_threshold"
          type="number"
          min="0"
          max="1"
          step="0.05"
          @input="dirty = true"
        />
        <p class="muted">身体外貌特征与受信人的余弦相似度达到该值才算同一个人；越高越严格。</p>
      </div>

      <p v-if="status.last_wake_at" class="muted">最近唤醒：{{ status.last_wake_at }}</p>
      <p class="muted trust-summary">
        当前授信：
        <template v-if="status.trust_mode === 'allowlist'">
          仅限 {{ status.trusted_employee_ids.length }} 名员工
          <template v-if="status.trusted_employee_ids.length">
            （{{ status.trusted_employee_ids.map((id) => employees.find((e) => e.id === id)?.name || `#${id}`).join('、') }}）
          </template>
        </template>
        <template v-else>全部已录入人员</template>
      </p>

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
          <div class="reid-status">
            <p class="muted">会话：{{ status.session_active ? (status.trusted_name || '受信人') : '未建立' }}</p>
            <p class="muted">身体检测：{{ (status.persons || []).length }} 人</p>
            <p class="muted">外貌相似度：{{ reidSimilarityText }}（阈值 {{ ((status.reid_threshold || 0.5) * 100).toFixed(0) }}%）</p>
            <p :class="reidVerdictText.includes('换人') || reidVerdictText.includes('离开') ? 'warning' : 'muted'">判定：{{ reidVerdictText }}</p>
          </div>
          <p v-if="status.triggering" class="warning">
            已连续触发「{{ triggerText }}」<template v-if="status.triggering_since">（自 {{ status.triggering_since }} 起）</template>，达到触发延迟后会立即锁屏。
          </p>
          <ul>
            <li v-for="(face, index) in status.faces" :key="index" :class="face.status">
              <span class="dot"></span>
              <div class="copy">
                <strong>{{ faceStatusText(face) }}</strong>
                <small>{{
                  face.status === 'known'
                    ? '已录入人脸'
                    : face.status === 'unknown'
                      ? '未录入人脸'
                      : face.status === 'eyes_closed'
                        ? '闭眼（视为不在场）'
                        : '无法比对'
                }}</small>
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

.decision-basis {
  margin-top: 16px;
  padding: 12px 14px;
  border: 1px solid var(--line);
  border-radius: 8px;
}

.decision-basis strong {
  display: block;
  margin-bottom: 8px;
}

.decision-row {
  display: flex;
  justify-content: space-between;
  gap: 12px;
  padding: 3px 0;
  font-size: 14px;
}

.decision-highlight {
  font-weight: 600;
}

.reid-status {
  margin: 8px 0;
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 8px;
}

.reid-status p {
  margin: 3px 0;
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

.trust-picker {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 12px;
}

.trust-options {
  max-height: 240px;
  overflow-y: auto;
  border: 1px solid var(--line);
  border-radius: 8px;
  padding: 4px;
}

.trust-option {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 8px 10px;
  border-radius: 6px;
  cursor: pointer;
}

.trust-option:hover {
  background: var(--bg);
}

.trust-option.selected {
  background: rgba(37, 99, 235, 0.08);
}

.trust-option .copy {
  display: flex;
  flex-direction: column;
  min-width: 0;
}

.trust-option .copy small {
  color: var(--muted);
}

.trust-summary {
  margin-top: 12px;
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
