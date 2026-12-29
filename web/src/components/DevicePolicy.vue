<script setup>
import {computed, onUnmounted, ref} from 'vue'
import {devicesApi} from '../api'
import TrustedUsers from './TrustedUsers.vue'
import {triggers} from '../deviceGuard'

const props = defineProps({device: {type: Object, required: true}})
const emit = defineEmits(['saved', 'cancel'])
const draft = ref({
  ...props.device.policy,
  person_detection: props.device.policy.person_detection ?? true,
  person_reid: props.device.policy.person_reid ?? true,
  reid_threshold: props.device.policy.reid_threshold ?? 0.5,
})
const trusted = ref(null)
const cameras = computed(() => props.device.status.cameras || [])
const sessionMode = computed(() => draft.value.trigger === 'no_known_face' && draft.value.person_detection && draft.value.person_reid)
const error = ref('')
const saving = ref(false)
const controller = new AbortController()
onUnmounted(() => controller.abort())

async function save() {
  if (!trusted.value || saving.value) return
  if (!(draft.value.reid_threshold > 0 && draft.value.reid_threshold <= 1)) {
    error.value = '外貌相似度阈值需大于 0 且不超过 1'
    return
  }
  const trustedUserIDs = trusted.value.filter(user => user.kind !== 'employee').map(user => user.id)
  const trustedEmployeeIDs = trusted.value.filter(user => user.kind === 'employee').map(user => user.id)
  saving.value = true
  error.value = ''
  try {
    await devicesApi.savePolicy(props.device.id, {
      ...draft.value,
      trusted_user_ids: trustedUserIDs,
      trusted_employee_ids: trustedEmployeeIDs,
    }, controller.signal)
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
            <option v-for="(label, key) in triggers" :key="key" :value="key">{{ label }}</option>
          </select>
        </label>
      </div>
      <p v-if="!cameras.length" class="muted">未发现摄像头，请确认设备在线且已授权，刷新列表后重试。</p>
      <div class="fields">
        <label>触发延迟 · 秒<input type="number" v-model.number="draft.lock_after_seconds" min="1" max="60" required /></label>
        <label>冷却时间 · 秒<input type="number" v-model.number="draft.cooldown_seconds" min="5" max="3600" required /></label>
        <label>每秒采样帧数<input type="number" v-model.number="draft.fps" min="1" max="5" required /></label>
      </div>
      <h4>在场会话 · 行人重识别 ReID</h4>
      <p class="muted">
        {{ sessionMode ? '按当前设置，保存后可使用在场会话。' : '选择「没有信任的人」并开启人体检测和外貌一致性，才会使用在场会话。' }}
        由信任的人脸建立会话并采集外貌样本；人脸离开画面时，持续匹配的人体可维持信任。会话到期后需要重新识别人脸。
      </p>
      <div class="fields">
        <label class="check"><input type="checkbox" v-model="draft.person_detection" /> 人体检测</label>
        <label class="check"><input type="checkbox" v-model="draft.person_reid" /> 外貌一致性（换人检测）</label>
        <label>外貌相似度阈值<input type="number" v-model.number="draft.reid_threshold" min="0.01" max="1" step="0.01" :disabled="!draft.person_reid" /></label>
      </div>
      <label class="check"><input type="checkbox" v-model="draft.wake_on_trusted" /> 自动锁屏后，信任的人返回时点亮屏幕</label>
      <span class="muted">需要设备允许点亮屏幕。点亮不会解锁。</span>
      <h4>信任的人</h4>
      <p class="muted">默认信任设备所有者 {{ device.owner_name }}，还可选择最多 32 人。账号需在「我的人脸」录入人脸；管理员还可从员工（人脸库）中选取。信任不会授予设备管理权限。</p>
      <TrustedUsers v-model="trusted" :device="device" />
      <p v-if="error" role="alert">{{ error }}</p>
      <footer>
        <button type="button" @click="emit('cancel')">取消</button>
        <button type="submit" :disabled="!trusted" class="primary">保存策略</button>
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
