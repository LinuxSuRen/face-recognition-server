<script setup>
import {computed, onBeforeUnmount, ref, watch} from 'vue'
import {adminApi} from '../api'

const props = defineProps({
  userId: {type: Number, required: true},
  username: {type: String, default: ''},
  role: {type: String, default: 'admin'},
  employee: Object,
  canBind: Boolean,
  disabled: Boolean,
})
const emit = defineEmits(['editing', 'changed'])
const account = computed(() => `${props.username || '我的账号'}（${props.role === 'admin' ? '管理员' : '普通用户'}）`)
const title = computed(() => props.employee ? '更换员工' : '关联已有员工')
const dialog = ref(null)
const query = ref('')
const matches = ref([])
const selected = ref(null)
const loading = ref(false)
const saving = ref(false)
const error = ref('')
let request, debounce, timeout

function cancelRequest() {
  clearTimeout(debounce)
  clearTimeout(timeout)
  request?.abort()
  request = null
}

function reset() {
  cancelRequest()
  dialog.value?.close()
  matches.value = []
  query.value = error.value = ''
  selected.value = null
  loading.value = saving.value = false
}

watch(() => [props.userId, props.employee?.id, props.canBind, props.role], reset)
onBeforeUnmount(reset)

function open() {
  if (!props.canBind || props.disabled || saving.value) return
  emit('editing')
  dialog.value.showModal()
  search()
}

function search(delay = 0) {
  cancelRequest()
  selected.value = null
  matches.value = []
  error.value = ''
  loading.value = true
  debounce = setTimeout(async () => {
    const controller = new AbortController()
    request = controller
    timeout = setTimeout(() => controller.abort(), 15000)
    try {
      const data = await adminApi.eligibleEmployees(query.value.trim(), controller.signal)
      if (request === controller) matches.value = data.data || []
    } catch {
      if (request === controller) error.value = '未能读取员工列表，请重试。'
    } finally {
      if (request === controller) {
        clearTimeout(timeout)
        loading.value = false
      }
    }
  }, delay)
}

async function save(target) {
  if (!props.canBind || props.disabled || saving.value || (!target && !props.employee)) return
  const previous = props.employee
  const message = target
    ? `请核实员工身份和全部人脸样本。\n\n${target.name}（工号 ${target.employee_no}）将可通过员工人脸登录 ${account.value}，并获得该账号权限。${previous ? `原员工 ${previous.name} 将不再关联。` : ''}\n\n独立样本会保留并暂停使用，解除关联或删除员工后恢复。确认关联？`
    : `确认解除 ${account.value} 与 ${previous.name}（工号 ${previous.employee_no}）的关联？\n\n员工样本不会被删除。该账号原有独立样本将恢复用于登录，请确认这些样本可信。`
  if (!window.confirm(message)) return
  cancelRequest()
  const controller = new AbortController()
  request = controller
  timeout = setTimeout(() => controller.abort(), 15000)
  saving.value = true
  error.value = ''
  try {
    await adminApi.bindEmployee(props.userId, target?.id ?? null, controller.signal)
    if (request !== controller) return
    reset()
    emit('changed', target ? '已关联员工' : '已解除员工关联')
  } catch (err) {
    if (request === controller) error.value = /[\u4e00-\u9fff]/.test(err.message) ? err.message : '无法确认关联状态，请刷新后重试。'
  } finally {
    if (request === controller) {
      clearTimeout(timeout)
      saving.value = false
    }
  }
}
</script>

<template>
  <div class="employee-binding" :class="{compact: username}">
    <div v-if="employee" class="identity">
      <strong>{{ employee.name }}</strong>
      <span class="muted">工号 {{ employee.employee_no }} · {{ employee.sample_count }} 张样本</span>
      <span v-if="!employee.enabled || !employee.sample_count" class="warning">
        {{ !employee.enabled ? '员工已停用' : '员工没有人脸样本' }}，无法刷脸登录
      </span>
    </div>
    <span v-else-if="!canBind" class="muted">未关联员工。如需使用员工档案中的人脸，请联系管理员。</span>
    <template v-if="canBind">
      <div class="buttons">
        <button class="bind-open" :class="{primary: !username && !employee}" type="button" :disabled="disabled || saving" @click="open">{{ title }}</button>
        <button v-if="employee" type="button" class="unbind" :disabled="disabled || saving" @click="save(null)">解除关联</button>
      </div>
      <p v-if="error && !dialog?.open" role="alert">{{ error }}</p>
      <dialog ref="dialog" class="binding-dialog" :aria-label="title" @cancel.prevent="!saving && reset()">
        <h3>{{ title }}</h3>
        <p>登录账号：<strong>{{ account }}</strong></p>
        <input v-model="query" type="search" placeholder="搜索姓名或工号" aria-label="搜索姓名或工号" autofocus :disabled="saving" @input="search(250)" />
        <p class="muted">仅显示已启用、已录入人脸且未关联账号的员工。</p>
        <p v-if="loading" role="status">正在查询员工…</p>
        <div v-else-if="matches.length" class="results">
          <label v-for="item in matches" :key="item.id" class="binding-result">
            <input v-model="selected" type="radio" :value="item" :disabled="saving" />
            <span><strong>{{ item.name }}</strong><br />工号 {{ item.employee_no }}</span>
            <small>{{ item.sample_count }} 张样本</small>
          </label>
        </div>
        <p v-else-if="!error" role="status">没有可关联的员工，请核对姓名或工号。</p>
        <p v-if="matches.length === 50" class="muted">仅显示前 50 条，请输入更完整的姓名或工号。</p>
        <p v-if="error" role="alert">{{ error }} <button v-if="!matches.length" @click="search()">重试</button></p>
        <footer>
          <button type="button" :disabled="saving" @click="reset">取消</button>
          <button type="button" class="primary confirm-binding" :disabled="saving || !selected" @click="save(selected)">{{ saving ? '关联中…' : '确认关联' }}</button>
        </footer>
      </dialog>
    </template>
  </div>
</template>

<style scoped>
.employee-binding, .identity { display: grid; gap: 8px; font-size: 14px; overflow-wrap: anywhere; }
.identity { gap: 3px; }
.buttons, footer { display: flex; flex-wrap: wrap; gap: 8px; }
.compact .buttons button { border: none; color: var(--primary); padding: 0; white-space: nowrap; font-size: 13px; }
.warning, [role="alert"], .buttons button.unbind { color: var(--danger); }
.binding-dialog { width: min(460px, calc(100% - 24px)); max-height: 90dvh; border: 1px solid var(--line); border-radius: var(--radius); padding: 20px; color: var(--text); text-align: left; }
.binding-dialog::backdrop { background: rgb(15 23 42 / 40%); }
h3 { margin: 0; font-size: 18px; }
p { margin: 10px 0; }
input[type=search] { width: 100%; }
.results { max-height: 37dvh; overflow: auto; border-block: 1px solid var(--line); }
.binding-result { display: flex; align-items: center; gap: 10px; cursor: pointer; padding: 10px 6px; color: var(--muted); font-size: 13px; }
.binding-result strong { color: var(--text); line-height: 1.6; font-size: 14px; }
.binding-result small { margin-left: auto; white-space: nowrap; font-size: 13px; }
.binding-result:hover, .binding-result:has(:checked) { background: var(--bg); }
input[type=radio] { accent-color: var(--primary); }
footer { justify-content: flex-end; margin-top: 16px; }
button:disabled { opacity: .55; cursor: not-allowed; }
@media (max-width: 600px) {
  button, input[type=search] { min-height: 44px; }
  input[type=search] { font-size: 16px; }
}
</style>
