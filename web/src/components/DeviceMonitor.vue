<script setup>
import {onMounted, onUnmounted, ref} from 'vue'
import {devicesApi} from '../api'
import {lockDetails} from '../deviceGuard'
import {useGuardSnapshot} from '../composables/useGuardSnapshot'
import GuardMonitor from './GuardMonitor.vue'

const props = defineProps({device: {type: Object, required: true}})
const {id, policy} = props.device
const {status, frame, unavailable} = useGuardSnapshot(null, {
  async status(signal) {
    const data = await devicesApi.analysis(id, signal)
    return {
      ...data, persons: data.persons || [], unusable_faces: 0, trigger: data.trigger || policy.trigger,
      running: data.running && data.state === 'guarding',
    }
  },
  frame: (analysisID, signal) => devicesApi.frame(id, analysisID, signal),
})

const recent = ref(null)
const message = ref('正在读取锁屏记录…')
const controller = new AbortController()
let timer
async function refreshEvents() {
  try {
    const response = await devicesApi.events(id, {filter: 'auto_lock', page: 1, page_size: 1}, controller.signal)
    recent.value = response.data?.find(event => lockDetails(event))
    message.value = '暂无自动锁屏记录。'
  } catch {
    recent.value = null
    message.value = '暂时无法读取锁屏记录，正在重试…'
  } finally {
    if (!controller.signal.aborted) timer = setTimeout(refreshEvents, 5000)
  }
}
onMounted(refreshEvents)
onUnmounted(() => {
  controller.abort()
  clearTimeout(timer)
})
</script>

<template>
  <GuardMonitor fleet :status="status" :frame="frame" :unavailable="unavailable">
    <div class="recent-lock">
      <strong>最近自动锁屏</strong>
      <template v-if="recent">
        <time class="muted">{{ new Date(recent.created_at).toLocaleString('zh-CN', {hour12: false}) }}</time>
        <div>{{ lockDetails(recent) }}</div>
      </template>
      <div v-else class="muted">{{ message }}</div>
    </div>
  </GuardMonitor>
</template>

<style scoped>
.monitor { padding: 0; border: 0; box-shadow: none; }
.recent-lock { border-top: 1px solid var(--line); margin-top: 16px; padding-top: 12px; }
time { margin-left: 8px; }
</style>
