<script setup>
import {onUnmounted, ref} from 'vue'
import {devicesApi} from '../api'

const token = ref('')
const field = ref(null)
const message = ref('')
const issuing = ref(false)
const controller = new AbortController()
let timer

async function issue() {
  issuing.value = true
  message.value = ''
  try {
    const result = await devicesApi.issue(controller.signal)
    if (controller.signal.aborted) return
    token.value = result.token
    timer = setTimeout(() => {
      token.value = ''
      message.value = '令牌已过期，如需注册请重新生成。'
    }, result.expires_in * 1000)
  } catch (error) {
    message.value = error.message
  } finally {
    issuing.value = false
  }
}

async function copy() {
  try {
    await navigator.clipboard.writeText(token.value)
    message.value = '已复制，请在设备提示时粘贴。'
  } catch {
    field.value?.select()
    message.value = '无法自动复制，请手动复制所选令牌。'
  }
}

onUnmounted(() => {
  controller.abort()
  clearTimeout(timer)
  token.value = ''
})
</script>

<template>
  <section>
    <h4>将设备绑定到我的账号</h4>
    <ol>
      <li>在目标电脑安装 Desktop Agent，在已登录的桌面终端运行以下命令。将 HOST:9444 换成管理员提供的设备服务地址，NAME 换成设备名称。
        <code>desktop-agent register --server https://HOST:9444 --name NAME --allow camera,lock,locked,wake</code>
        <span class="muted">示例允许访问摄像头、锁屏、查询锁屏状态和点亮屏幕。无需点亮时请移除 wake。</span>
      </li>
      <li>请通过 HTTPS 或在服务器本机生成令牌，再按终端提示粘贴完整令牌。令牌仅可使用一次，10 分钟内有效，请勿转发。
        <textarea v-if="token" ref="field" aria-label="一次性令牌" readonly rows="3" :value="token" @focus="field.select()"></textarea>
        <div>
          <button v-if="token" @click="copy">复制令牌</button>
          <button v-else class="primary" :disabled="issuing" @click="issue">生成一次性令牌</button>
          <span role="status"> {{ message }}</span>
        </div>
      </li>
      <li>注册成功后运行 <code>desktop-agent start</code> 刷新设备列表，打开「守护策略」选择摄像头并启用守护。</li>
    </ol>
  </section>
</template>

<style scoped>
section { padding: 16px; background: var(--bg); border-radius: var(--radius); }
h4, ol { margin: 0; }
ol { padding-left: 20px; }
li { margin-top: 12px; line-height: 1.65; }
code, textarea { display: block; width: 100%; margin: 8px 0; padding: 8px; background: var(--panel); border: 1px solid var(--line); border-radius: 8px; }
code { user-select: all; }
button { margin-top: 8px; }
</style>
