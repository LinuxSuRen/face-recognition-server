<script setup>
import {onMounted, onUnmounted, reactive, ref} from 'vue'
import {api} from '../api'
import {friendlyError} from '../errors'
import LoginCamera from '../components/LoginCamera.vue'

const tab = ref('password')
const form = reactive({username: '', password: ''})
const busy = ref(false)
const error = ref('')
const session = ref(null)
const requests = new AbortController()

onMounted(async () => {
  try {
    session.value = await api.request('/api/v1/auth/session', {signal: requests.signal})
  } catch {
    // Password login stays available. The camera endpoint also reports liveness.
    session.value = {}
  }
})

onUnmounted(() => requests.abort())

async function submit() {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    await api.request('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({username: form.username.trim(), password: form.password}),
      signal: requests.signal,
    })
    if (!requests.signal.aborted) window.location.href = '/'
  } catch (err) {
    error.value = friendlyError(err)
  } finally {
    busy.value = false
  }
}

function switchTab(name) {
  tab.value = name
  error.value = ''
}
</script>

<template>
  <div class="login-wrap">
    <form class="panel login" @submit.prevent="tab === 'password' ? submit() : null">
      <img src="/logo.svg" alt="logo" class="logo" />
      <h2>人脸识别服务</h2>
      <div class="tabs" role="tablist">
        <button type="button" :class="{active: tab === 'password'}" role="tab" :aria-selected="tab === 'password'" @click="switchTab('password')">密码登录</button>
        <button type="button" :class="{active: tab === 'face'}" role="tab" :aria-selected="tab === 'face'" :disabled="busy" @click="switchTab('face')">人脸登录</button>
      </div>

      <template v-if="tab === 'password'">
        <div class="field">
          <label for="username">用户名</label>
          <input id="username" v-model="form.username" autocomplete="username" spellcheck="false" />
        </div>
        <div class="field">
          <label for="password">密码</label>
          <input id="password" v-model="form.password" type="password" autocomplete="current-password" />
        </div>
        <p v-if="error" class="error">{{ error }}</p>
        <button class="primary block" type="submit" :disabled="busy">
          {{ busy ? '正在登录…' : '登录' }}
        </button>
        <a v-if="session?.oidc_configured" class="sso" href="/api/v1/auth/oauth/start">
          使用 SSO 登录
        </a>
      </template>
      <LoginCamera v-else-if="session" :liveness="session.liveness_enabled" @password="switchTab('password')" />
      <p v-else class="muted">正在读取登录设置…</p>
    </form>
  </div>
</template>

<style scoped>
.login-wrap {
  min-height: 70vh;
  display: flex;
  align-items: center;
  justify-content: center;
}

.login {
  width: min(380px, 100%);
  min-width: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 6px;
}

.logo {
  width: 56px;
  height: 56px;
}

.login h2 {
  margin: 8px 0 0;
}

.tabs {
  display: flex;
  gap: 8px;
  margin: 10px 0 4px;
}

.tabs button {
  padding: 6px 16px;
  border-radius: 999px;
  border: 1px solid var(--line);
  background: var(--bg);
  color: var(--muted);
  font-size: 14px;
}

.tabs button.active {
  background: rgba(37, 99, 235, 0.1);
  border-color: var(--primary);
  color: var(--primary);
  font-weight: 600;
}

.field {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin: 10px 0 0;
}

.field label {
  font-size: 13px;
  color: var(--muted);
}

.field input {
  width: 100%;
}

.block {
  width: 100%;
  margin-top: 16px;
}

.error {
  width: 100%;
  color: var(--danger);
  background: rgba(239, 68, 68, 0.08);
  border-radius: 8px;
  padding: 8px 12px;
  font-size: 14px;
  margin: 8px 0 0;
}

.sso {
  margin-top: 12px;
  font-size: 14px;
  color: var(--primary);
  text-decoration: none;
}

@media (max-width: 600px) {
  .login { padding: 16px; }
  .tabs button, input, .block { min-height: 44px; }
  input { font-size: 16px; }
}
</style>
