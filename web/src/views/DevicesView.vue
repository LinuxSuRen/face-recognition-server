<script setup>
import {computed, inject, nextTick, onMounted, onUnmounted, ref, watch} from 'vue'
import {devicesApi} from '../api'
import DeviceMonitor from '../components/DeviceMonitor.vue'
import {lockDetails} from '../deviceGuard'
import DeviceRegistration from '../components/DeviceRegistration.vue'
import DevicePolicy from '../components/DevicePolicy.vue'
import FleetSettings from '../components/FleetSettings.vue'

const account = inject('account')
const admin = computed(() => account.role === 'admin')
const available = computed(() => account.authEnabled && account.authenticated)
const enabled = ref(null)
const registering = ref(false)
const devices = ref([])
const page = ref(1)
const total = ref(0)
const pageSize = 20
const loading = ref(false)
const busy = ref(false)
const notice = ref('')
const error = ref('')
const modal = ref(null)
const selected = ref(null)
const panel = ref('')
const visible = ref(!document.hidden)
const titles = {policy: '守护策略', history: '事件记录', monitor: '分析画面'}
const events = ref([])
const eventPage = ref(1)
const eventTotal = ref(0)
const eventError = ref('')
const eventsLoading = ref(false)
const controller = new AbortController()
let listRequest, eventRequest, timer

const states = {idle: '待机', connecting: '连接中', guarding: '守护中', error: '守护异常', offline: '离线'}
const permissions = {camera: '摄像头', lock: '锁屏', locked: '锁屏状态', wake: '点亮屏幕'}
const actions = {
  registered: '注册设备', policy: '更新策略', revoked: '吊销设备', online: '设备上线', offline: '设备离线',
  lock: '手动锁屏', wake: '手动点亮', auto_lock: '自动锁屏', auto_wake: '自动点亮',
}
function eventText(kind) {
  const action = actions[kind.replace(/_failed$/, '')] || '设备操作'
  return kind.endsWith('_failed') ? `${action}失败` : action
}
function localTime(value) {
  return value ? new Date(value).toLocaleString('zh-CN', {hour12: false}) : '暂无记录'
}

async function load(target = page.value) {
  if (!available.value || controller.signal.aborted || document.hidden) return
  listRequest?.abort()
  const request = new AbortController()
  listRequest = request
  loading.value = true
  try {
    const result = await devicesApi.list({page: target, page_size: pageSize}, request.signal)
    if (request.signal.aborted) return
    enabled.value = result.enabled
    error.value = ''
    total.value = result.total
    const last = Math.max(1, Math.ceil(total.value / pageSize))
    if (target > last) return load(last)
    devices.value = result.data || []
    page.value = target
  } catch (e) {
    if (request.signal.aborted) return
    error.value = e.message
    devices.value = []
    total.value = 0
    registering.value = false
  } finally {
    if (listRequest === request) loading.value = false
  }
}

function refresh() {
  visible.value = !document.hidden
  if (!loading.value && !busy.value && !selected.value && enabled.value !== false) load()
}
watch(available, refresh, {immediate: true})
onMounted(() => {
  timer = setInterval(refresh, 15000)
  document.addEventListener('visibilitychange', refresh)
})
onUnmounted(() => {
  clearInterval(timer)
  document.removeEventListener('visibilitychange', refresh)
  listRequest?.abort()
  eventRequest?.abort()
  controller.abort()
})

async function open(device, view = 'policy') {
  if (!device.mine && view !== 'policy' && !(admin.value && view === 'monitor')) return
  selected.value = device
  panel.value = view
  notice.value = ''
  if (view === 'history') loadEvents(1)
  await nextTick()
  modal.value?.showModal()
}
function close() {
  eventRequest?.abort()
  selected.value = null
  load()
}
async function loadEvents(target) {
  eventRequest?.abort()
  const request = new AbortController()
  eventRequest = request
  events.value = []
  eventTotal.value = 0
  eventError.value = ''
  eventsLoading.value = true
  try {
    const data = await devicesApi.events(selected.value.id, {page: target, page_size: pageSize}, request.signal)
    if (request.signal.aborted) return
    events.value = data.data || []
    eventPage.value = target
    eventTotal.value = data.total
  } catch (e) {
    if (!request.signal.aborted) eventError.value = e.message
  } finally {
    if (request === eventRequest) eventsLoading.value = false
  }
}

async function run(device, action) {
  const label = `“${device.name}” #${device.id}`
  if (action === 'revoke' && !window.confirm(`确定吊销 ${label}？设备会断开连接，再次使用需要重新注册。`)) return
  if (action === 'lock' && !window.confirm(`确定立即锁定 ${label} 的屏幕？`)) return
  busy.value = true
  notice.value = ''
  try {
    await devicesApi[action](device.id, controller.signal)
    const result = {lock: '已锁屏', wake: '已点亮屏幕，未解锁', revoke: '已吊销'}
    notice.value = `${label} ${result[action]}`
  } catch (e) {
    notice.value = e.message
  } finally {
    busy.value = false
    load()
  }
}
</script>

<template>
  <section class="panel devices">
    <header class="row">
      <h3>{{ admin ? '设备管理' : '我的设备' }}</h3>
      <div v-if="available" class="row tools">
        <button :disabled="loading || busy" @click="load()">刷新</button>
        <button v-if="enabled && !error" class="primary" :aria-expanded="registering" @click="registering = !registering">{{ registering ? '收起注册指南' : '添加设备' }}</button>
      </div>
    </header>
    <p v-if="error" role="alert">{{ error }}</p>
    <p v-if="notice" role="status">{{ notice }}</p>
    <p v-if="!account.checked || (enabled === null && loading)" class="muted">正在加载设备…</p>
    <p v-else-if="!available">多设备守护尚未启用。请先开启账号登录并登录后使用。</p>
    <template v-else>
      <details v-if="admin" class="fleet-config">
        <summary>设备服务设置</summary>
        <FleetSettings @changed="load" />
      </details>
      <p v-if="enabled === false" class="muted">多设备守护尚未启用。<template v-if="admin">请在「设备服务设置」中填写设备服务地址并开启，保存后立即生效。</template><template v-else>请联系管理员开启设备服务。</template></p>
      <template v-else-if="enabled">
      <p class="muted">请先在 <router-link to="/me">我的人脸</router-link> 录入人脸，再启用守护。点亮屏幕不会解锁。<span v-if="admin">管理员可查看其他设备的分析画面，并修改策略和吊销。</span></p>
      <DeviceRegistration v-if="registering" />
      <p v-if="!devices.length && !error" class="empty">暂无设备，点击「添加设备」查看注册步骤。</p>
      <article v-for="device in devices" :key="device.id">
        <div class="info">
          <div class="row">
            <strong>{{ device.name }}</strong>
            <span class="muted">#{{ device.id }} · {{ device.platform }} · {{ device.owner_name }}{{ device.mine ? ' · 我的设备' : '' }}</span>
          </div>
          <p><span :class="{online: device.status.online}">{{ device.status.online ? '在线' : '离线' }}</span>
            <span v-if="device.status.online"> · {{ states[device.status.state] || '状态未知' }}</span>
            · {{ device.policy.enabled ? `已启用守护：${device.policy.camera_id}` : '未启用守护' }}
          </p>
          <div class="muted">最近在线：{{ localTime(device.status.last_seen) }}</div>
          <div v-if="device.mine && device.status.online" class="muted">上次上报的屏幕状态：{{ device.status.locked == null ? '未知' : device.status.locked ? '已锁定' : '未锁定' }}</div>
          <div class="muted">摄像头：{{ device.status.cameras?.join('、') || '暂无' }}</div>
          <div class="muted">本机授权：{{ device.status.capabilities?.map(key => permissions[key]).filter(Boolean).join('、') || '暂无' }}</div>
        </div>
        <div class="row controls">
          <button :disabled="busy" @click="open(device)">守护策略</button>
          <button v-if="device.mine || admin" :disabled="busy" @click="open(device, 'monitor')">分析画面</button>
          <template v-if="device.mine">
            <button :disabled="busy" @click="open(device, 'history')">事件记录</button>
            <button :disabled="busy || !device.status.online || !device.status.capabilities?.includes('lock')" @click="run(device, 'lock')">立即锁屏</button>
            <button :disabled="busy || !device.status.online || !device.status.capabilities?.includes('wake')" @click="run(device, 'wake')">点亮屏幕</button>
          </template>
          <button class="danger" :disabled="busy" @click="run(device, 'revoke')">吊销</button>
        </div>
      </article>
      <footer v-if="total > pageSize" class="row">
        <button :disabled="loading || page <= 1" @click="load(page - 1)">上一页</button>
        {{ page }} / {{ Math.ceil(total / pageSize) }}
        <button :disabled="loading || page * pageSize >= total" @click="load(page + 1)">下一页</button>
      </footer>
    </template>
    </template>
    <dialog ref="modal" :class="{wide: panel === 'monitor'}" aria-labelledby="device-title" @close="close">
      <template v-if="selected">
        <header class="row">
          <h3 id="device-title">{{ titles[panel] }} · {{ selected.name }} #{{ selected.id }}</h3>
          <button class="tools" @click="modal.close()">关闭</button>
        </header>
        <DevicePolicy v-if="panel === 'policy'" :device="selected" @cancel="modal.close()" @saved="notice = '守护策略已保存'; modal.close()" />
        <template v-else-if="panel === 'monitor' && (selected.mine || admin)">
          <DeviceMonitor v-if="visible" :device="selected" />
        </template>
        <template v-else-if="selected.mine">
          <p v-if="eventsLoading">正在加载记录…</p>
          <p v-else-if="eventError" role="alert">{{ eventError }}</p>
          <p v-else-if="!events.length">暂无事件记录</p>
          <div v-for="event in events" :key="event.id" class="row event">
            <time class="muted">{{ localTime(event.created_at) }}</time>{{ lockDetails(event) || eventText(event.kind) }}
          </div>
          <footer v-if="eventTotal > pageSize && !eventError" class="row">
            <button :disabled="eventsLoading || eventPage <= 1" @click="loadEvents(eventPage - 1)">上一页</button>
            {{ eventPage }} / {{ Math.ceil(eventTotal / pageSize) }}
            <button :disabled="eventsLoading || eventPage * pageSize >= eventTotal" @click="loadEvents(eventPage + 1)">下一页</button>
          </footer>
        </template>
      </template>
    </dialog>
  </section>
</template>

<style scoped>
.devices { font-size: 14px; overflow-wrap: anywhere; line-height: 1.6; }
h3 { margin: 0; font-size: 18px; }
.row, article { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.tools { margin-left: auto; }
.empty { padding: 32px 0; color: var(--muted); text-align: center; }
.fleet-config { margin: 8px 0 16px; }
.fleet-config summary { cursor: pointer; color: var(--text); font-weight: 600; padding: 8px 0; }
article { padding: 16px 0; border-top: 1px solid var(--line); gap: 16px; }
.info { flex: 1 1 280px; min-width: 0; }
.info p { margin: 4px 0; }
.controls button { padding-inline: 12px; }
.online { color: var(--primary-dark); }
.danger, .devices :deep([role=alert]) { color: var(--danger); }
.devices :deep(button:disabled) { opacity: 0.55; cursor: not-allowed; }
dialog { width: min(600px, 94%); max-height: 90dvh; padding: 20px; border: 1px solid var(--line); border-radius: var(--radius); color: var(--text); background: var(--panel); }
dialog.wide { width: min(1080px, 94%); }
dialog::backdrop { background: rgb(0 0 0 / 35%); }
dialog header { margin-bottom: 16px; }
.event { border-top: 1px solid var(--line); padding: 8px 0; gap: 16px; }
footer { justify-content: center; margin-top: 16px; }
@media (max-width: 768px) {
  .devices, dialog { padding: 12px; }
  .devices :deep(button), .devices :deep(label) { min-height: 44px; }
  .devices :deep(input), .devices :deep(select), .devices :deep(textarea) { font-size: 16px; }
}
</style>
