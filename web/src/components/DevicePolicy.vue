<script setup>
import {computed, onUnmounted, ref} from 'vue'
import {devicesApi} from '../api'

const props = defineProps({device: {type: Object, required: true}})
const emit = defineEmits(['saved', 'cancel'])
const draft = ref({...props.device.policy})
const trusted = ref((draft.value.trusted_user_ids || []).join(', '))
const cameras = computed(() => props.device.status.cameras || [])
const error = ref('')
const saving = ref(false)
const controller = new AbortController()
onUnmounted(() => controller.abort())

async function save() {
  const parts = trusted.value.trim() ? trusted.value.trim().split(/[\s,，]+/) : []
  const ids = parts.map(Number)
  if (parts.some(id => !/^[1-9]\d*$/.test(id)) || !ids.every(Number.isSafeInteger)) {
    error.value = '请输入正整数用户 ID，用逗号分隔。'
    return
  }
  if (ids.includes(props.device.owner_id) || new Set(ids).size !== ids.length || ids.length > 32) {
    error.value = '请勿填写所有者或重复的用户 ID，最多可添加 32 人。'
    return
  }
  saving.value = true
  error.value = ''
  try {
    await devicesApi.savePolicy(props.device.id, {...draft.value, trusted_user_ids: ids}, controller.signal)
    if (!controller.signal.aborted) emit('saved')
  } catch (e) {
    error.value = e.message
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <form @submit.prevent="save">
    <fieldset :disabled="saving">
      <label class="check"><input type="checkbox" v-model="draft.enabled" /> 启用守护</label>
      <span class="muted">启用后，设备将按本机授权上传摄像头画面供识别，不保存画面。</span>
      <div class="fields">
        <label>摄像头
          <select v-model="draft.camera_id" :required="draft.enabled">
            <option value="">请选择摄像头</option>
            <option v-if="draft.camera_id && !cameras.includes(draft.camera_id)" :value="draft.camera_id">{{ draft.camera_id }} · 暂不可用</option>
            <option v-for="camera in cameras" :key="camera" :value="camera">{{ camera }}</option>
          </select>
        </label>
        <label>触发条件
          <select v-model="draft.trigger">
            <option value="no_known_face">没有授信的人</option>
            <option value="unknown_face">出现未授信的人</option>
            <option value="no_face">没有人脸</option>
          </select>
        </label>
      </div>
      <p v-if="!cameras.length" class="muted">未发现摄像头，请确认设备在线且已授权，刷新列表后重试。</p>
      <div class="fields">
        <label>触发延迟 · 秒<input type="number" v-model.number="draft.lock_after_seconds" min="1" max="60" required /></label>
        <label>冷却时间 · 秒<input type="number" v-model.number="draft.cooldown_seconds" min="5" max="3600" required /></label>
        <label>每秒采样帧数<input type="number" v-model.number="draft.fps" min="1" max="5" required /></label>
      </div>
      <label class="check"><input type="checkbox" v-model="draft.wake_on_trusted" /> 自动锁屏后，授信人返回时点亮屏幕</label>
      <span class="muted">需要设备允许点亮屏幕。点亮不会解锁。</span>
      <h4>共享守护</h4>
      <label>额外信任的用户 ID<input v-model="trusted" placeholder="用逗号分隔，留空仅信任所有者" /></label>
      <p class="muted">默认信任所有者 {{ device.owner_name }}，可额外信任最多 32 个平台账号。请对方在设备页查看自己的用户 ID，并在「我的人脸」录入人脸。授信不会授予设备管理权限。</p>
      <p v-if="error" role="alert">{{ error }}</p>
      <footer>
        <button type="button" @click="emit('cancel')">取消</button>
        <button type="submit" class="primary">保存策略</button>
      </footer>
    </fieldset>
  </form>
</template>

<style scoped>
fieldset { margin: 0; padding: 0; min-width: 0; border: 0; }
.fields { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 150px), 1fr)); gap: 12px; margin: 16px 0; }
label { display: grid; min-width: 0; gap: 6px; }
input, select { min-width: 0; width: 100%; }
.check, footer { display: flex; align-items: center; gap: 8px; }
.check input { width: auto; flex: none; }
h4 { margin: 20px 0 12px; border-top: 1px solid var(--line); padding-top: 16px; }
footer { justify-content: flex-end; }
</style>
