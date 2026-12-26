<script setup>
import {onMounted, onUnmounted, ref} from 'vue'
import {fleetApi} from '../api'

// Admin-only: enables, disables or retargets the device service listener.
// The listener starts/stops immediately; a save never requires a restart.
const emit = defineEmits(['changed'])
const config = ref(null)
const draft = ref({enabled: false, addr: '', hosts: ''})
const error = ref('')
const notice = ref('')
const saving = ref(false)
const controller = new AbortController()

async function load() {
  try {
    const data = await fleetApi.configuration(controller.signal)
    if (controller.signal.aborted) return
    config.value = data
    draft.value = {enabled: data.enabled, addr: data.addr, hosts: data.hosts}
    error.value = ''
  } catch (e) {
    error.value = e.message
  }
}

async function save() {
  saving.value = true
  error.value = ''
  notice.value = ''
  try {
    const data = await fleetApi.updateConfiguration({
      enabled: draft.value.enabled,
      addr: draft.value.addr,
      hosts: draft.value.hosts,
    })
    if (controller.signal.aborted) return
    config.value = data
    notice.value = data.enabled ? '设备服务已开启，可开始注册设备。' : '设备服务已关闭。'
    emit('changed')
  } catch (e) {
    error.value = e.message
  } finally {
    saving.value = false
  }
}

onMounted(load)
onUnmounted(() => controller.abort())
</script>

<template>
  <section class="fleet">
    <fieldset :disabled="saving">
      <label class="check">
        <input type="checkbox" v-model="draft.enabled" /> 开启设备服务
      </label>
      <span class="muted">开启后，Desktop Agent 通过该地址以双向 TLS 主动接入；关闭会断开已连接设备。</span>

      <div class="fields">
        <label>设备服务地址
          <input v-model.trim="draft.addr" :required="draft.enabled" placeholder=":9444" :disabled="!draft.enabled" />
        </label>
        <label>服务证书域名（选填）
          <input v-model.trim="draft.hosts" placeholder="face.example.org,192.168.1.100" :disabled="!draft.enabled" />
        </label>
      </div>

      <p v-if="config?.running" class="muted status">
        当前状态：已监听 <code>{{ config.listening }}</code>
      </p>
      <p v-else-if="config" class="muted status">当前状态：未运行</p>

      <p v-if="error" role="alert">{{ error }}</p>
      <p v-if="notice" role="status">{{ notice }}</p>

      <footer>
        <button type="submit" class="primary" @click.prevent="save">保存</button>
      </footer>
    </fieldset>
  </section>
</template>

<style scoped>
.fleet { padding: 16px; background: var(--bg); border-radius: var(--radius); }
fieldset { margin: 0; padding: 0; min-width: 0; border: 0; }
.fields { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 200px), 1fr)); gap: 12px; margin: 16px 0; }
label { display: grid; min-width: 0; gap: 6px; }
input { min-width: 0; width: 100%; }
.check { display: flex; align-items: center; gap: 8px; }
.check input { width: auto; flex: none; }
.status code { font-family: var(--font-mono, monospace); }
footer { display: flex; justify-content: flex-end; margin-top: 16px; }
</style>
