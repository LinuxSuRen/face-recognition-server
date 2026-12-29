<script setup>
import {computed, onMounted, onUnmounted, ref} from 'vue'
import {devicesApi} from '../api'

const props = defineProps({device: {type: Object, required: true}})
const selected = defineModel()
const key = user => `${user.kind || 'account'}:${user.id}`
const ids = computed(() => new Set(selected.value?.map(key)))
const query = ref('')
const picker = ref(null)
const expanded = ref(false)
const results = ref([])
const pageSize = 20
const page = ref(1)
const pages = ref(1)
const loading = ref(true)
const error = ref('')
let request, debounce

function label(user) {
  let text
  if (!user.username || user.username === user.display_name) text = user.display_name || user.username || '账号不可用'
  else text = user.display_name ? `${user.display_name} · ${user.username}` : user.username
  return user.kind === 'employee' ? `${text} · 员工` : text
}
function toggle(user) {
  if (ids.value.has(key(user))) selected.value = selected.value.filter(item => key(item) !== key(user))
  else if (ids.value.size < 32) selected.value = [...selected.value, user]
}
function search(target = 1, delay = 0) {
  clearTimeout(debounce)
  request?.abort()
  loading.value = true
  error.value = ''
  debounce = setTimeout(async () => {
    const controller = new AbortController()
    request = controller
    try {
      const params = {q: query.value.trim(), page: target, page_size: pageSize}
      const data = await devicesApi.candidates(props.device.id, params, controller.signal)
      if (controller.signal.aborted) return
      const extra = user => user.id !== props.device.owner_id
      // Only initialise once: later searches must not undo local additions or removals.
      if (!selected.value) selected.value = (data.selected || []).filter(extra)
      results.value = (data.data || []).filter(extra)
      page.value = target
      pages.value = Math.ceil(data.total / pageSize)
    } catch (e) {
      if (!controller.signal.aborted) error.value = e.message
    } finally {
      if (!controller.signal.aborted) loading.value = false
    }
  }, delay)
}
function closeOutside(event) {
  if (!picker.value?.contains(event.target)) expanded.value = false
}
onMounted(() => {
  search()
  // Collapsing on pointerdown moves the submit button before click fires.
  document.addEventListener('click', closeOutside)
})
onUnmounted(() => {
  document.removeEventListener('click', closeOutside)
  clearTimeout(debounce)
  request?.abort()
})
</script>

<template>
  <div ref="picker" class="picker" @keydown.esc.stop.prevent="expanded = false">
    <div v-if="selected?.length" class="selected-users">
      <button v-for="user in selected" :key="key(user)" type="button" :aria-label="`移除 ${label(user)}`" @click="toggle(user)">{{ label(user) }} ×</button>
    </div>
    <input v-model="query" type="search" aria-label="信任的人" placeholder="搜索姓名或用户名" autocomplete="off"
      :aria-expanded="expanded" aria-controls="trusted-options" @focus="expanded = true" @click="expanded = true"
      @input="expanded = true; search(1, 250)" @keydown.enter.prevent="expanded = true; search()" />
    <div v-show="expanded || !selected" id="trusted-options" class="candidates" tabindex="-1">
      <div v-if="loading" class="muted">正在加载用户…</div>
      <div v-else-if="error" role="alert">{{ error }} <button type="button" @click="search()">重试</button></div>
      <div v-else-if="!results.length" class="muted">没有符合条件的用户</div>
      <template v-else>
        <div class="options">
          <label v-for="user in results" :key="key(user)">
            <input type="checkbox" :checked="ids.has(key(user))" :disabled="ids.size >= 32 && !ids.has(key(user))" @change="toggle(user)" />
            {{ label(user) }}
          </label>
        </div>
        <footer v-if="pages > 1">
          <button type="button" :disabled="page <= 1" @click="search(page - 1)">上一页</button>
          {{ page }} / {{ pages }}
          <button type="button" :disabled="page >= pages" @click="search(page + 1)">下一页</button>
        </footer>
      </template>
    </div>
  </div>
</template>

<style scoped>
.picker { margin-bottom: 16px; }
.selected-users, footer, label { display: flex; align-items: center; gap: 8px; }
.selected-users { flex-wrap: wrap; margin-bottom: 8px; }
.selected-users button { background: var(--bg); padding: 6px 10px; overflow-wrap: anywhere; }
input[type=search] { width: 100%; }
.candidates { border: 1px solid var(--line); border-radius: 8px; padding: 8px; margin-top: 4px; }
.options { max-height: min(200px, 32dvh); overflow: auto; }
label { padding: 6px; cursor: pointer; }
label:hover { background: var(--bg); }
footer { justify-content: center; flex-wrap: wrap; margin-top: 8px; }
</style>
