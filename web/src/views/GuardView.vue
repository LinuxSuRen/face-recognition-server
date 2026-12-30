<script setup>
import {computed, onMounted, onUnmounted, reactive, ref, watch} from 'vue'
import {facesApi, guardApi} from '../api'
import {formatScore, friendlyError} from '../errors'
import {useGuardSnapshot} from '../composables/useGuardSnapshot'
import GuardMonitor from '../components/GuardMonitor.vue'

// The guard page mirrors the server state: it never decides anything itself,
// it only edits the persisted configuration and renders the audit trail.
const notice = ref('')
const busy = ref(false)
const dirty = ref(false)
const {status, frame, unavailable, refresh: loadStatus} = useGuardSnapshot(applyStatus)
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
  auto_unlock_on_trusted: false,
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
// Discovery is explicit. Only the status snapshot identifies the active target.
const sources = ref([])
const agents = ref([])
const discovering = ref(false)
const discoveryError = ref('')
const lockState = ref('')
let discoveryRequest, lockRequest
const agentHints = new Map([
  ['ok', '在线'],
  ['no_cameras', '在线，未发现摄像头。请连接摄像头后刷新。'],
  ['camera_disabled', '在线，摄像头未启用或不受支持。请检查远程设备的摄像头权限和支持情况。'],
  ['camera_error', '在线，摄像头读取失败。请检查设备连接、权限和占用情况后刷新。'],
  ['tls_error', '安全连接失败。请核对双方证书、信任的证书颁发机构和服务器名称后刷新。'],
  ['offline', '离线或连接超时。请检查网络和远程服务是否运行后刷新。'],
])
const capabilities = {camera: '摄像头', lock: '锁屏', locked: '查询锁屏状态', wake: '点亮屏幕', unlock: '解锁请求', screenshot: '截屏'}
function capabilityText(agent) {
  return Object.keys(capabilities).filter(key => agent.capabilities?.includes(key)).map(key => capabilities[key]).join('、') || '无'
}
function isRemote(source) {
  return /^agent:/i.test(source?.trim())
}
function aliasOf(source) {
  return source?.trim().match(/^agent:\/\/([A-Za-z0-9_-]+)\//i)?.[1]
}
const savedSource = computed(() => status.value.source || '')
const savedRemote = computed(() => isRemote(savedSource.value))
const savedAgent = computed(() => agents.value.find(agent => agent.alias === aliasOf(savedSource.value)))
const target = computed(() => savedRemote.value ? `远程桌面 ${aliasOf(savedSource.value) || '未知'}` : '服务器本机')
const remote = computed(() => isRemote(form.source))
const sourceChanged = computed(() => form.source.trim() !== savedSource.value)
const localDraft = computed(() => !remote.value && !savedRemote.value)
watch(savedSource, () => {
  lockRequest?.abort()
  lockState.value = ''
})
function canControl(action) {
  if (busy.value || !savedSource.value || sourceChanged.value) return false
  if (!savedRemote.value) return action !== 'wake' || Boolean(status.value.waker)
  const agent = savedAgent.value
  return !discovering.value && !discoveryError.value && ['ok', 'no_cameras', 'camera_disabled', 'camera_error'].includes(agent?.status)
    && agent.capabilities?.includes(action)
}
const customSource = ref(false)
const sourceChoices = computed(() => {
  const choices = sources.value.map(option => {
    // The server may have retained a previously saved camera during discovery.
    if (option.value !== savedSource.value && option.label.startsWith('当前配置：')) {
      return {...option, label: option.value}
    }
    return option
  })
  for (const source of [savedSource.value, customSource.value ? '' : form.source]) {
    if (source && !choices.some(option => option.value === source)) {
      choices.push({value: source, label: `${source === savedSource.value ? '已保存' : '待保存'}：${source}`})
    }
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
      if (remote.value) form.source = ''
      return
    }
    customSource.value = false
    form.source = value
  },
})
const triggerOptions = [
  {value: 'unknown_face', label: '出现未授信的人（陌生人）'},
  {value: 'no_known_face', label: '画面中没有授信的人'},
  {value: 'no_face', label: '画面里完全没有脸'},
]
const trustOptions = [
  {value: 'all', label: '全部已录入人员（员工库 + 平台账号人脸）'},
  {value: 'allowlist', label: '仅限指定的员工清单'},
]
const sessionMode = computed(() => form.trigger === 'no_known_face' && form.person_detection && form.person_reid)
const events = ref([])
const eventPage = reactive({page: 1, pageSize: 10, total: 0})
let noticeTimer
let lastSeenLockAt = ''

const stateText = computed(() => {
  if (unavailable.value) return '连接中断'
  if (status.value.enabled === undefined) return '读取中'
  if (!status.value.enabled) return '未启用'
  if (status.value.running && status.value.ready) return status.value.triggering ? '正在计时' : '守护中'
  if (status.value.running) return '正在连接摄像头'
  return '已启用但未运行'
})

const stateClass = computed(() => {
  if (!status.value.enabled || !status.value.running) return 'idle'
  if (!status.value.ready) return 'warn'
  return status.value.triggering ? 'warn' : 'ok'
})

const sourceHint = computed(() => {
  if (remote.value) {
    if (customSource.value) return '远程摄像头请从列表选择，不支持手动填写远程地址。'
    return `锁屏和点亮将作用于远程桌面 ${aliasOf(form.source) || '未知'}，不会改用服务器本机。远程画面仅用于守护、管理员预览和审计，不用于登录。`
  }
  if (form.source.startsWith('image:')) {
    return '静态图片自测模式：循环播放这张图片，用于没有摄像头时验证整条链路。'
  }
  return '本机视频源对应服务器桌面。可选「自定义」填写本机设备路径或使用静态图片自测。'
})

function setNotice(text) {
  notice.value = text
  clearTimeout(noticeTimer)
  if (text) noticeTimer = setTimeout(() => (notice.value = ''), 6000)
}

function applyStatus(data) {
  if (!busy.value && !dirty.value) {
    Object.assign(form, {
      enabled: data.enabled,
      source: data.source || '',
      lock_after_seconds: data.lock_after_seconds,
      cooldown_seconds: data.cooldown_seconds,
      present_multiplier: data.present_multiplier ?? 2,
      trusted_grace_seconds: data.trusted_grace_seconds ?? 10,
      person_detection: data.person_detection ?? true,
      person_reid: data.person_reid ?? true,
      reid_threshold: data.reid_threshold ?? 0.5,
      trigger: data.trigger,
      trust_mode: data.trust_mode || 'all',
      trusted_employee_ids: [...data.trusted_employee_ids],
      wake_on_trusted: Boolean(data.wake_on_trusted),
      auto_unlock_on_trusted: Boolean(data.auto_unlock_on_trusted),
      require_eyes_open: Boolean(data.require_eyes_open),
      eyes_idle_seconds: data.eyes_idle_seconds ?? 60,
      eyes_confirm_seconds: data.eyes_confirm_seconds ?? 8,
      wake_delay_seconds: data.wake_delay_seconds || 2,
      wake_cooldown_seconds: data.wake_cooldown_seconds || 30,
    })
    customSource.value = false
  }
  if (data.last_lock_at && data.last_lock_at !== lastSeenLockAt) {
    lastSeenLockAt = data.last_lock_at
    loadEvents(1)
  }
}

async function loadSources() {
  if (discovering.value) return
  discovering.value = true
  discoveryError.value = ''
  discoveryRequest = new AbortController()
  const timer = setTimeout(() => discoveryRequest.abort(), 15000)
  try {
    const data = await guardApi.sources(discoveryRequest.signal)
    sources.value = data.data || []
    agents.value = data.agents || []
  } catch {
    agents.value = []
    sources.value = []
    discoveryError.value = '无法读取视频源，请检查网络和管理员登录状态后刷新。'
  } finally {
    clearTimeout(timer)
    discovering.value = false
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
  if (customSource.value && remote.value) return
  if (!(form.reid_threshold > 0 && form.reid_threshold <= 1)) {
    setNotice('外貌相似度阈值需大于 0 且不超过 1')
    return
  }
  busy.value = true
  try {
    await guardApi.updateConfiguration({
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
      wake_on_trusted: !remote.value && form.wake_on_trusted,
      auto_unlock_on_trusted: remote.value && form.auto_unlock_on_trusted,
      require_eyes_open: !remote.value && form.require_eyes_open,
      eyes_idle_seconds: Number(form.eyes_idle_seconds),
      eyes_confirm_seconds: Number(form.eyes_confirm_seconds),
      wake_delay_seconds: Number(form.wake_delay_seconds),
      wake_cooldown_seconds: Number(form.wake_cooldown_seconds),
    })
    dirty.value = false
    setNotice(form.enabled ? '屏幕守护已开启' : '屏幕守护已关闭')
    await loadStatus()
  } catch (error) {
    setNotice(remote.value ? '保存失败，请刷新视频源，检查远程摄像头、识别引擎和守护设置后重试。' : friendlyError(error))
  } finally {
    busy.value = false
  }
}

async function control(action) {
  if (!canControl(action)) return
  const name = target.value
  if (action === 'lock' && !window.confirm(`立即锁定${name}的屏幕？锁定后需要通过系统验证才能解锁。`)) return
  busy.value = true
  lockState.value = ''
  try {
    if (action === 'locked') {
      lockRequest = new AbortController()
      const timer = setTimeout(() => lockRequest.abort(), 10000)
      try {
        const result = await guardApi.locked(lockRequest.signal)
        if (!lockRequest.signal.aborted) {
          lockState.value = result.known === true && typeof result.locked === 'boolean'
            ? (result.locked ? '已锁定' : '未锁定') : '未知，请检查锁屏状态查询权限后重试。'
        }
      } finally {
        clearTimeout(timer)
      }
      return
    }
    await guardApi[action]()
    setNotice(action === 'wake' ? `已向${name}发送点亮命令，不会解锁屏幕。` : `已向${name}发送锁屏命令。`)
    await loadStatus()
  } catch {
    setNotice(`${name}的${capabilities[action]}操作未能确认，请检查设备连接和操作权限后重试。`)
  } finally {
    busy.value = false
  }
}

function eventKindText(kind) {
  if (kind === 'lock_failed') return '锁屏失败'
  if (kind === 'wake') return '已点亮屏幕'
  if (kind === 'wake_failed') return '点亮失败'
  if (kind === 'unlock') return '已发送解锁请求'
  if (kind === 'unlock_failed') return '解锁请求失败'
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
    case 'auto_unlock_on_trusted':
      return '人脸与人体均通过验证'
    case 'no_face':
      return '画面无人'
    default:
      return '未录入人脸'
  }
}

onMounted(() => {
  loadSources()
  loadEmployees()
  loadEvents(1)
})

onUnmounted(() => {
  discoveryRequest?.abort()
  lockRequest?.abort()
  clearTimeout(noticeTimer)
})
</script>

<template>
  <div class="guard-page">
    <p v-if="notice" class="notice" role="status">{{ notice }}</p>

    <section class="panel">
      <header class="head">
        <div>
          <h3>屏幕守护</h3>
          <p class="muted">
            <template v-if="savedSource">当前守护目标：<strong>{{ target }}</strong>。关闭浏览器不影响后台守护。</template>
            <template v-else>正在确认守护目标。</template>
          </p>
        </div>
        <span class="state" :class="stateClass">
          <i class="dot"></i>{{ stateText }}
        </span>
      </header>
      <p v-if="savedRemote" class="muted">已保存的视频源：{{ savedSource }}</p>
      <p v-if="status.detail && !savedRemote" class="muted">状态：{{ status.detail }}</p>
      <p v-if="unavailable" class="error">无法获取守护状态，正在重试。请检查网络和服务是否正常。</p>
      <p v-else-if="status.last_error" class="error">守护服务遇到异常，请刷新视频源并检查设备连接、权限和识别模型。</p>

      <div class="actions">
        <button class="primary" :disabled="!canControl('lock')" @click="control('lock')">立即测试锁屏</button>
        <button :disabled="!canControl('wake')" @click="control('wake')">立即测试点亮</button>
        <button :disabled="!canControl('locked')" @click="control('locked')">查询锁屏状态</button>
        <span v-if="lockState" role="status">上次查询：{{ lockState }}</span>
      </div>
      <p v-if="savedSource && sourceChanged" class="error">视频源尚未保存。请先保存设置或恢复原视频源，再操作屏幕。预览仍显示已保存的视频源。</p>
      <p v-else-if="savedRemote && !savedAgent && !discovering && !discoveryError" class="error">未找到当前远程设备，请核对服务器上的设备别名并刷新视频源。</p>
      <p v-else-if="savedSource" class="muted">测试不需要开启守护。点亮屏幕不会解锁。<template v-if="savedRemote">仅可使用远程设备已启用的功能。</template><template v-else-if="!status.waker">本机不支持点亮屏幕。</template></p>
    </section>

    <GuardMonitor :status="status" :frame="frame" :unavailable="unavailable" />

    <section class="panel">
      <header class="head">
        <h3>守护设置</h3>
        <button :disabled="busy || discovering" @click="loadSources">{{ discovering ? '正在刷新…' : '刷新视频源' }}</button>
      </header>
      <div class="field">
        <label for="guard-source">视频源</label>
        <select id="guard-source" v-model="sourceSelection" :disabled="busy || !savedSource">
          <option v-for="option in sourceChoices" :key="option.value" :value="option.value">
            {{ option.label }}
          </option>
          <option value="__custom__">自定义…（本机设备路径 / 图片自测）</option>
        </select>
        <input
          v-if="customSource"
          v-model="form.source"
          :disabled="busy"
          placeholder="/dev/video0 或 image:/绝对路径/照片.jpg"
          spellcheck="false"
          @input="dirty = true"
        />
        <p class="muted">{{ sourceHint }}</p>
        <p v-if="discoveryError" class="error" role="alert">{{ discoveryError }}</p>
      </div>
      <section v-if="agents.length" class="agents" aria-label="远程桌面" aria-live="polite" :aria-busy="discovering">
        <div v-for="agent in agents" :key="agent.alias" class="agent">
          <strong>{{ agent.alias }}<template v-if="agent === savedAgent"> · 当前目标</template></strong>
          <div>
            <span :class="agent.status === 'ok' ? 'online' : 'failed'">{{ agentHints.get(agent.status) || '状态未知，请刷新视频源。' }}</span>
            <p v-if="!['offline', 'tls_error'].includes(agent.status)" class="muted">
              可选摄像头 {{ agent.camera_count }} 台 · 已启用：{{ capabilityText(agent) }}
              <template v-if="agent.status === 'ok' && !agent.capabilities?.includes('lock')">。请先在远程设备启用锁屏权限，否则不能自动锁屏。</template>
            </p>
          </div>
        </div>
      </section>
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
          选择「画面中没有授信的人」并开启人体检测和外貌一致性，才会使用在场会话。只要受信人仍在场，旁人入镜不会单独触发锁屏。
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
          <p v-if="remote" class="muted">远程桌面不支持自动点亮。若已启用点亮权限，保存后可手动测试。</p>
          <p v-else class="muted">
            屏幕锁定或熄屏时，如果镜头前出现信任名单中的人并持续一段时间，自动点亮显示器；
            确认已锁屏时会顺便按一次回车，直接显示密码/解锁输入框。
            只点亮屏幕，<strong>不会解除锁定</strong>，仍需密码或系统生物识别解锁。
          </p>
        </div>
        <label class="switch">
          <input type="checkbox" :checked="localDraft && form.wake_on_trusted" :disabled="!localDraft || !status.waker"
            @change="form.wake_on_trusted = $event.target.checked; dirty = true" />
          <span class="slider"></span>
        </label>
      </div>
      <p v-if="!remote && savedRemote" class="muted">请先保存本机视频源，再设置自动点亮和闭眼判定。</p>
      <p v-else-if="localDraft && status.waker" class="muted">当前唤醒方式：{{ status.waker }}</p>
      <p v-else-if="localDraft" class="muted">
        当前平台不支持自动唤醒（Wayland/Windows 无标准接口）；可设置
        <code>FACE_RECOGNITION_WAKE_COMMAND</code> 指定唤醒命令。
      </p>
      <div class="setting-row" v-if="remote">
        <div>
          <strong>人脸与人体验证后自动解锁</strong>
          <p class="muted">
            服务端完成活体、人脸和人体外貌一致性验证后，只向远程 Desktop Agent 发送解锁请求；实际解锁动作由 Agent 本机执行。
            需要在 Agent 所在电脑配置 <code>DESKTOP_AGENT_UNLOCK_COMMAND</code>，并在 Agent 启动参数中允许 <code>unlock</code> 能力。
          </p>
        </div>
        <label class="switch">
          <input type="checkbox" :checked="form.auto_unlock_on_trusted" :disabled="!remote"
            @change="form.auto_unlock_on_trusted = $event.target.checked; dirty = true" />
          <span class="slider"></span>
        </label>
      </div>
      <div v-if="localDraft && form.wake_on_trusted" class="field-row">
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
          <p v-if="remote" class="muted">远程桌面无法使用本机键鼠空闲状态，不支持闭眼判定。</p>
          <p v-else class="muted">
            信任名单里的人闭着眼睛休息时，不再算作「有授信人在场」；配合「画面中没有授信的人」
            触发条件即可在闭眼休息时自动锁屏。眼睛睁开的判定来自识别引擎的
            <code>open_closed_eye.onnx</code> 模型。
          </p>
        </div>
        <label class="switch">
          <input
            :checked="localDraft && form.require_eyes_open"
            type="checkbox"
            :disabled="!localDraft || !status.eyes_open_supported"
            @change="form.require_eyes_open = $event.target.checked; dirty = true"
          />
          <span class="slider"></span>
        </label>
      </div>
      <p v-if="localDraft && !status.eyes_open_supported" class="muted">
        识别引擎未加载眼睛状态模型，当前无法启用闭眼判定（模型会在首次启动时自动下载）。
      </p>
      <div v-if="localDraft && form.require_eyes_open && status.eyes_open_supported" class="field-row">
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
          <p class="muted">{{ sessionMode ? '建立会话后，从失去在场证据开始计时，恢复匹配会取消倒计时。' : '触发条件持续满足时的基础锁屏延迟。' }}</p>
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

      <p class="muted trust-summary">在场超时倍数与授信宽限期用于传统判定及尚未建立会话时的计时。已建立的在场会话只使用触发延迟，不叠加这两项。</p>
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
          <strong>在场会话 · 行人重识别 ReID</strong>
          <p class="muted">
            {{ sessionMode ? '按当前设置，保存后可使用在场会话。' : '当前设置使用传统判定，不会通过人体维持信任。' }}
            由授信人脸建立会话并采集外貌样本。低头或转身时，持续匹配的身体可维持会话，不设固定时限。会话结束后需重新识别人脸。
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
          <p class="muted">对比当前人体与会话中的外貌样本。关闭或模型不可用时，不能仅凭有人入镜维持信任。</p>
        </div>
      </div>
      <div class="field">
        <label for="guard-reid-threshold">外貌相似度阈值</label>
        <input
          id="guard-reid-threshold"
          v-model.number="form.reid_threshold"
          type="number"
          min="0.01"
          max="1"
          step="0.01"
          @input="dirty = true"
        />
        <p class="muted">高阈值越高，匹配越严格。低阈值为高阈值的 80%，两者之间的分数还需结合连续观测判断。</p>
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
        <button class="primary" :disabled="busy || !status.trigger || !form.source.trim() || (customSource && remote)" @click="saveConfiguration">保存设置</button>
        <span v-if="sourceChanged" class="muted">保存后守护目标：{{ remote ? `远程桌面 ${aliasOf(form.source) || '未知'}` : '服务器本机' }}</span>
        <span v-else-if="localDraft" class="muted">锁屏方式：{{ status.locker || '未检测到可用的锁屏命令' }}</span>
      </div>
    </section>

    <section class="panel">
      <header class="head">
        <h3>锁屏记录</h3>
        <span class="muted">触发锁屏时保存了一张画面，便于回溯是谁触发的</span>
      </header>
      <div v-if="events.length" class="table-wrap">
      <table>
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
      </div>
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
  overflow-wrap: anywhere;
}

.guard-page > *, .field, .setting-row > div { min-width: 0; }
.table-wrap { overflow-x: auto; }
.table-wrap table { min-width: 720px; }

.notice {
  position: sticky;
  top: 84px;
  z-index: 2;
  border-radius: 8px;
  padding: 10px 14px;
  background: var(--bg);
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

.actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
  margin-top: 16px;
}

.agents { margin-top: 12px; background: var(--bg); padding: 0 12px; border-radius: 8px; }
.agent { display: flex; align-items: baseline; flex-wrap: wrap; gap: 4px 16px; padding: 12px 0; font-size: 14px; }
.agent + .agent { border-top: 1px solid var(--line); }
.agent strong { flex: 0 1 160px; }
.agent div { flex: 1 1 320px; }
.agent p { margin: 4px 0 0; }
.online { color: var(--ok); }
.failed { color: var(--danger); }
.switch input:disabled + .slider { opacity: .55; cursor: not-allowed; }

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
  .notice { top: 12px; }
  :global(body:has(.guard-page) .topbar) { flex-wrap: wrap; gap: 8px; padding: 10px 12px; position: static; }
  :global(body:has(.guard-page) .topbar nav) { order: 3; flex-wrap: wrap; }
  :global(body:has(.guard-page) .topbar nav a) { display: inline-flex; align-items: center; padding: 6px 9px; min-height: 44px; }
  :global(.page:has(.guard-page)) { padding: 12px; }
  .guard-page > .panel { padding: 14px; }
  .field-row {
    grid-template-columns: minmax(0, 1fr);
  }
  .head, .pager { flex-wrap: wrap; }
  .guard-page button, .field select, input:not([type=checkbox]) { min-height: 44px; }
  .field select, input:not([type=checkbox]) { font-size: 16px; min-width: 0; max-width: 100%; }
}
</style>
