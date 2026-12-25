<script setup>
import {computed, onMounted, onUnmounted, ref} from 'vue'
import {httpsApi} from '../api'
import CertificateHelp from './CertificateHelp.vue'

const current = ref(null)
const draft = ref(null)
const names = ref('')
const cert = ref(null)
const key = ref(null)
const filesVersion = ref(0)
const address = ref('')
const busy = ref(false)
const error = ref('')
const saved = ref(false)
let pending

const hosts = computed(() => [...new Set(names.value.split(/[\s,，]+/).filter(Boolean))])
const custom = computed(() => draft.value?.mode === 'custom')
const upload = computed(() => custom.value && (cert.value || key.value))
const localOnly = computed(() => address.value && /^(localhost$|127\.|\[::1\]$)/.test(new URL(address.value).hostname))
const showQR = computed(() => address.value && !localOnly.value && (location.protocol === 'https:' || current.value.keep_http))
const invalid = computed(() => {
  const form = draft.value
  if (!form?.enabled) return ''
  if (!Number.isInteger(form.port) || form.port < 1 || form.port > 65535) return '端口须为 1 至 65535 之间的整数。'
  if (hosts.value.some(host => /[/?#@]/.test(host) || /^[^:]+:\d+$/.test(host))) return '请只填写域名或 IP 地址，不要包含协议、端口或路径。'
  if (!custom.value && !hosts.value.length) return '请至少填写一个访问地址，或使用推荐地址。'
  if (custom.value && (upload.value || !current.value.custom_ready)) {
    if (!current.value.can_upload) return '请在服务器本机使用 localhost 或通过 HTTPS 访问后再上传证书。'
    if (!cert.value || !key.value) return '请选择配套的证书链和私钥文件。'
    if ([cert.value, key.value].some(file => !file.size || file.size > 128 * 1024)) return '文件不能为空，且每个文件不能超过 128 KiB。'
  }
  return ''
})

function clearFeedback() {
  error.value = ''
  saved.value = false
}

function setMode() {
  const status = current.value
  const previous = status.mode === draft.value.mode && status.hosts?.length
  const defaults = custom.value ? [] : status.suggested_hosts
  names.value = (previous ? status.hosts : defaults)?.join(', ') || ''
  filesVersion.value++
  cert.value = key.value = null
}

function accept(data) {
  current.value = data
  const {enabled, port, keep_http, mode} = data
  draft.value = {enabled, port, keep_http, mode}
  setMode()
  address.value = data.urls?.[0] || ''
}

async function request(config) {
  if (busy.value) return
  clearFeedback()
  busy.value = true
  const controller = new AbortController()
  pending = controller
  const timer = setTimeout(() => controller.abort(), 15000)
  try {
    if (config?.enabled && upload.value) {
      const [chain, privateKey] = await Promise.all([cert.value.text(), key.value.text()])
      controller.signal.throwIfAborted()
      config.cert_pem = chain
      config.key_pem = privateKey
    }
    const data = config ? await httpsApi.apply(config, controller.signal) : await httpsApi.settings(controller.signal)
    if (pending !== controller) return
    accept(data)
    saved.value = Boolean(config)
  } catch (err) {
    if (pending !== controller) return
    error.value = /[\u4e00-\u9fff]/.test(err.message) ? err.message : '无法确认 HTTPS 状态，请检查连接后刷新。'
  } finally {
    clearTimeout(timer)
    if (pending === controller) {
      pending = null
      busy.value = false
    }
  }
}

function apply(reissue = false) {
  if (busy.value || invalid.value) return
  const {enabled, port, mode, keep_http} = draft.value
  if (!enabled) {
    if (!window.confirm('关闭 HTTPS 后，其他设备将无法通过此服务直接使用浏览器摄像头。请改用原 HTTP 地址登录。确认关闭？')) return
    const status = current.value
    return request({enabled: false, port: status.port, mode: status.mode, keep_http: true, hosts: status.hosts})
  }
  if (!keep_http && !window.confirm('关闭 HTTP 访问后，浏览器打开原页面将自动跳转到 HTTPS。请先确认访问地址已包含在证书中，且设备已信任证书。确认继续？')) return
  if (reissue && !window.confirm('将使用原根证书为当前填写的地址重新签发服务器证书，同时应用本次修改。确认继续？')) return
  request({enabled, port, mode, keep_http, hosts: hosts.value, reissue})
}

onMounted(() => request())
onUnmounted(() => {
  pending?.abort()
  pending = null
})
</script>

<template>
  <section class="panel https" aria-labelledby="https-title" :aria-busy="busy">
    <header>
      <h3 id="https-title">HTTPS 安全访问</h3>
      <span v-if="current" class="muted" :class="{active: current.active}">{{ current.active ? '运行中' : current.enabled ? '未启动' : '已关闭' }}</span>
      <button type="button" :disabled="busy" @click="request()">刷新状态</button>
    </header>
    <p class="muted">手机和其他电脑通过受信任的 HTTPS 地址访问，才能使用自己的摄像头登录。</p>
    <p v-if="current?.message" role="alert">{{ current.message }}</p>
    <div v-if="draft" class="body" :class="{split: current.active}">
      <form @submit.prevent="apply()" @input="clearFeedback">
        <fieldset :disabled="busy">
          <div class="options">
            <label><input v-model="draft.enabled" type="checkbox" @change="setMode" /> 启用 HTTPS</label>
            <label v-if="draft.enabled"><input v-model="draft.keep_http" type="checkbox" /> 保留 HTTP 访问</label>
          </div>
          <template v-if="draft.enabled">
            <div class="fields">
              <label>证书类型
                <select v-model="draft.mode" @change="setMode">
                  <option value="local">自动生成本地证书</option>
                  <option value="custom">使用自定义证书</option>
                </select>
              </label>
              <label>HTTPS 端口<input v-model.number="draft.port" type="number" min="1" max="65535" required /></label>
            </div>
            <template v-if="custom">
              <div v-if="current.can_upload" :key="filesVersion" class="fields">
                <label>证书链（PEM）<input type="file" accept=".pem,.crt,.cer" @change="cert = $event.target.files[0]" /></label>
                <label>未加密私钥（PEM）<input type="file" accept=".pem,.key" @change="key = $event.target.files[0]" /></label>
              </div>
              <p v-if="current.custom_ready" class="muted">已保存自定义证书。不上传文件将继续使用原证书和私钥。</p>
              <p v-if="current.custom_ready && !current.can_upload" class="muted">更换证书时，请在服务器本机使用 localhost 或通过 HTTPS 访问。</p>
            </template>
            <label>证书包含的 IP 地址或域名
              <input v-model="names" type="text" autocomplete="off" spellcheck="false" :placeholder="custom ? '留空时从证书中读取' : '多个地址用逗号或空格分隔'" />
            </label>
            <p v-if="custom" class="muted">留空时读取证书中明确列出的地址。通配符证书请填写实际访问域名。</p>
            <p v-else class="muted">用逗号或空格分隔。首次使用需在访问设备上安装并信任本地根证书。
              <button v-if="current.suggested_hosts?.length" class="link" type="button" @click="names = current.suggested_hosts.join(', '); clearFeedback()">使用推荐地址</button>
            </p>
          </template>
          <footer v-if="draft.enabled || current.enabled">
            <button v-if="draft.enabled && !custom && current.ca_fingerprint" type="button" :disabled="!!invalid" @click="apply(true)">重新签发</button>
            <button type="submit" class="primary" :disabled="!!invalid">{{ busy ? '处理中…' : '保存并应用' }}</button>
          </footer>
        </fieldset>
      </form>
      <aside v-if="current.active">
        <div>
          <strong>当前访问地址</strong>
          <select v-if="current.urls?.length > 1" v-model="address" aria-label="选择访问地址">
            <option v-for="url in current.urls" :key="url" :value="url">{{ url }}</option>
          </select>
          <a v-if="address" :href="address" target="_blank" rel="noopener noreferrer">{{ current.urls?.length > 1 ? '打开 HTTPS 地址' : address }}</a>
          <p v-if="localOnly" class="muted">该地址仅服务器本机可用。手机请使用局域网地址。</p>
          <p v-else-if="showQR" class="muted">手机扫码访问。更换地址后可能需要重新登录。</p>
          <p v-else-if="address" class="muted">HTTP 访问已关闭，请通过 HTTPS 重新登录后查看二维码。</p>
          <p v-else class="muted">暂无可用地址，请检查证书中的 IP 地址或域名。</p>
          <p v-if="current.expires_at" class="muted">证书有效期至 {{ new Date(current.expires_at).toLocaleDateString('zh-CN') }}</p>
        </div>
        <img v-if="showQR" :src="httpsApi.qr(address)" width="132" height="132" alt="手机访问二维码" />
        <CertificateHelp v-if="current.mode === 'local' && current.ca_fingerprint" :fingerprint="current.ca_fingerprint" />
      </aside>
    </div>
    <p v-if="error || invalid" role="alert">{{ error || invalid }}</p>
    <p v-else-if="saved" role="status">{{ current.active ? 'HTTPS 设置已应用。请使用新的 HTTPS 地址登录。' : 'HTTPS 已关闭，请使用原 HTTP 地址重新登录。' }}</p>
  </section>
</template>

<style scoped>
.https, form, fieldset, aside > div, .body, .fields, label { display: grid; gap: 12px; min-width: 0; }
.https { font-size: 14px; overflow-wrap: anywhere; line-height: 1.6; }
h3, p, fieldset { margin: 0; }
h3 { font-size: 18px; }
header, footer, .options, .options label { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
header button { margin-left: auto; }
.active::before { content: ''; display: inline-block; width: 7px; height: 7px; margin-right: 6px; background: var(--ok); border-radius: 50%; }
.split { grid-template-columns: minmax(0, 3fr) minmax(0, 2fr); gap: 20px; }
.body { align-items: start; }
fieldset { border: 0; padding: 0; }
.fields { grid-template-columns: repeat(2, minmax(0, 1fr)); }
label, aside > div { gap: 6px; }
input, select { min-width: 0; width: 100%; height: 38px; }
input[type=checkbox] { width: 17px; height: 17px; margin: 0; accent-color: var(--primary); }
.options { gap: 20px; }
aside { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 12px; align-items: center; padding: 14px; background: var(--bg); border-radius: 8px; }
aside > .certificate-help, aside > div:not(:has(+ img)) { grid-column: 1 / -1; }
a, .link, [role=status] { color: var(--primary-dark); }
.link { border: 0; padding: 0; background: transparent; font-size: inherit; }
footer { justify-content: flex-end; }
:disabled { opacity: .65; cursor: not-allowed; }
[role=alert] { color: var(--danger); }
@media (max-width: 960px) {
  .split { grid-template-columns: minmax(0, 1fr); }
  button, select, input:not([type=checkbox]), .options label { min-height: 44px; }
  .options { gap: 0 16px; }
}
@media (max-width: 560px) {
  .fields, aside { grid-template-columns: minmax(0, 1fr); }
  img { justify-self: center; }
  footer button { flex: 1; padding-inline: 6px; }
}
</style>
