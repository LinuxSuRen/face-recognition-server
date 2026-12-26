<script setup>
import {computed, onMounted, onUnmounted, ref} from 'vue'
import {formatScore} from '../errors'
import {policyReasons, triggers} from '../deviceGuard'
import ReidTrend from './ReidTrend.vue'

const props = defineProps({status: {type: Object, required: true}, frame: String, unavailable: Boolean, fleet: Boolean})
const now = ref(Date.now())
let clock
onMounted(() => { clock = setInterval(() => (now.value = Date.now()), 500) })
onUnmounted(() => clearInterval(clock))

const reasons = {
  face_seed: '首次采样', face_update: '人脸与历史样本', face_only: '人脸确认',
  match: '外貌匹配', uncertain: '外貌待确认', mismatch: '外貌失配', missing: '未检测到人体',
  no_session: '等待受信人脸', eyes_closed: '确认闭眼', reid_unavailable: 'ReID 不可用',
  detector_unavailable: '人体检测不可用', inference_error: '本次比对失败',
  disabled: '未使用在场会话', expired: '会话已到期',
  region_match: '历史区域跟踪', region_static: '历史区域待确认', region_low: '历史区域失配',
}
const timeFormat = new Intl.DateTimeFormat('zh-CN', {hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false})
function time(at) {
  const value = Date.parse(at)
  return Number.isFinite(value) ? timeFormat.format(value) : '—'
}
const duration = computed(() => {
  const seconds = Math.floor((now.value - Date.parse(props.status.session_since)) / 1000)
  if (!Number.isFinite(seconds) || seconds < 0) return '—'
  return [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
    .map(value => String(value).padStart(2, '0')).join(':')
})
const countdown = computed(() => {
  const {running, triggering, lock_deadline, cooldown_until} = props.status
  if (!running) return ''
  const remaining = at => Math.ceil((Date.parse(at) - now.value) / 1000)
  const cooldown = remaining(cooldown_until)
  if (cooldown > 0) return `锁屏冷却还剩 ${cooldown} 秒`
  if (!triggering) return ''
  const left = remaining(lock_deadline)
  if (!Number.isFinite(left)) return '正在计时'
  return left > 0 ? `距锁屏约 ${left} 秒` : '等待服务器确认锁屏结果'
})
const placeholder = computed(() => {
  if (props.unavailable) return '连接中断，正在重试…'
  if (props.status.running === undefined) return '正在读取守护状态…'
  if (props.fleet) {
    const states = {offline: '设备离线', idle: '设备待机，尚未开始守护', connecting: '正在连接摄像头…', error: '守护异常，请检查设备连接和摄像头授权'}
    if (states[props.status.state]) return states[props.status.state]
  }
  if (!props.status.running) return '守护运行后，这里将显示分析画面。'
  return props.status.analysis_id ? '对应画面暂不可用，等待下一帧…' : '等待摄像头分析…'
})
const timeline = computed(() => [...(props.status.timeline || [])].reverse())

function faceName(face) {
  if (props.fleet) return face.status === 'known' ? '已信任' : '未信任'
  if (face.status === 'known') return face.name || '受信人'
  if (face.status === 'eyes_closed') return `${face.name || '受信人'} · 闭眼`
  return face.status === 'unusable' ? '质量不足' : '未授信'
}
// Percentages refer to the displayed image, not the letterboxed stage.
function position(box) {
  const {frame_width: width, frame_height: height} = props.status
  if (!width || !height || box?.length !== 4 || !box.every(Number.isFinite)) return null
  const clamp = value => Math.max(0, Math.min(100, value * 100))
  const left = clamp(box[0] / width), top = clamp(box[1] / height)
  const right = clamp(box[2] / width), bottom = clamp(box[3] / height)
  if (right <= left || bottom <= top) return null
  return {
    left: `${left}%`, top: `${top}%`, width: `${right - left}%`, height: `${bottom - top}%`,
    '--label-left': left + right > 100 ? 'auto' : '0', '--label-right': left + right > 100 ? '0' : 'auto',
  }
}
const detections = computed(() => {
  const s = props.status
  const bodies = s.persons.map((person, index) => {
    const matched = s.matched_person === index
    const score = s.reid_scores?.[index]
    return {
      type: 'body', name: `人体 ${index + 1}`, label: `ReID ${formatScore(score)}`,
      detail: `检测 ${formatScore(person.Score)}${matched ? ' · 会话关联' : ''}`,
      tone: matched ? (s.trusted_present ? 'trusted' : 'pending') : 'neutral',
      style: position(person.BBoxXYXY),
    }
  })
  const faces = s.faces.map(face => ({
    type: 'face', name: faceName(face), detail: '人脸',
    label: face.status === 'unusable' ? '—' : formatScore(face.similarity),
    tone: face.status === 'known' ? 'trusted' : face.status === 'eyes_closed' ? 'pending' : 'neutral',
    style: position(face.bbox_xyxy),
  }))
  if (s.region_box) {
    bodies.push({
      type: 'region', name: '历史区域', label: `ReID ${formatScore(s.reid_similarity)}`,
      detail: `区域阈值 ${formatScore(s.region_threshold)}`, style: position(s.region_box),
      tone: s.trusted_present ? 'trusted' : 'pending',
    })
  }
  return [...bodies, ...faces]
})
const boxes = computed(() => detections.value.filter(d => d.style))
</script>

<template>
  <section class="panel monitor">
    <header>
      <h3>当前画面</h3>
      <span v-if="status.last_analysis_at" class="muted">最近分析 {{ time(status.last_analysis_at) }}</span>
      <strong v-if="countdown" role="status" class="countdown">{{ countdown }}</strong>
    </header>
    <div class="viewer">
      <div class="stage">
        <div v-if="frame" class="capture" :style="{aspectRatio: `${status.frame_width} / ${status.frame_height}`, maxWidth: `${440 * status.frame_width / status.frame_height}px`}">
          <img :key="frame" :src="frame" alt="守护摄像头分析画面" />
          <div v-for="(item, i) in boxes" :key="i" class="box" :class="[item.type, item.tone]" :style="item.style" aria-hidden="true">
            <span>{{ item.name }} · {{ item.label }}</span>
          </div>
        </div>
        <p v-else>{{ placeholder }}</p>
      </div>
      <aside v-if="status.running">
        <header>
          <h4>判定依据</h4>
          <span v-if="fleet" class="muted">触发条件：{{ triggers[status.trigger] || '未设置' }}</span>
          <span v-else class="muted">{{ status.session_mode ? '在场会话模式' : '传统判定' }}</span>
        </header>
        <div class="reason" :class="{alert: status.triggering}">
          <strong v-if="fleet">{{ policyReasons[status.reason] || '等待判定' }}</strong>
          <strong v-else>{{ reasons[status.reid_reason] || '等待判定' }}</strong>
          <p v-if="status.decision_reason">{{ status.decision_reason }}</p>
        </div>
        <dl v-if="status.session_mode" class="facts">
          <div><dt>会话身份</dt><dd>{{ status.session_active ? status.trusted_name || '受信人' : '未建立' }}</dd></div>
          <div><dt>会话时长</dt><dd>{{ status.session_active ? duration : '—' }}</dd></div>
          <div><dt>外貌样本</dt><dd>{{ status.gallery_size ?? 0 }} 份</dd></div>
          <div><dt>外貌相似度</dt><dd>{{ formatScore(status.reid_similarity) }}</dd></div>
        </dl>
        <div v-if="fleet" class="counts">已信任 {{ status.known_faces }} · 未信任 {{ status.unknown_faces }}</div>
        <div v-else class="counts">人体 {{ status.persons.length }} · 授信 {{ status.known_faces }} · 未授信 {{ status.unknown_faces }} · 质量不足 {{ status.unusable_faces }}</div>
        <ul class="detections">
          <li v-for="(item, i) in detections" :key="i" :class="item.tone">
            <strong>{{ item.name }}</strong><span class="muted">{{ item.detail }}</span><span>{{ item.label }}</span>
          </li>
        </ul>
        <p v-if="!status.faces.length && (!fleet || status.analysis_id)" class="muted">本帧未检测到人脸。</p>
      </aside>
      <p v-else-if="!fleet" class="muted">启用守护后可查看判定依据、外貌相似度和会话状态。</p>
    </div>
    <slot />
    <div v-if="!fleet && status.running" class="viewer diagnostics">
      <ReidTrend v-if="status.session_mode || status.history?.some(sample => sample.score != null)" :history="status.history || []" :high="status.reid_threshold" :low="status.reid_low_threshold" />
      <div v-else>
        <h4>在场会话未启用</h4>
        <p class="muted">选择「画面中没有授信的人」并开启人体检测和外貌一致性，即可查看 ReID 比对趋势。</p>
      </div>
      <div>
        <header><h4>判定时间线</h4><span class="muted">最新在前</span></header>
        <ol v-if="timeline.length" class="timeline">
          <li v-for="entry in timeline" :key="entry.at + entry.reason"><time :datetime="entry.at">{{ time(entry.at) }}</time>{{ entry.reason }}</li>
        </ol>
        <p v-else class="muted">尚无判定变化。</p>
      </div>
    </div>
  </section>
</template>

<style scoped>
.monitor {
  --warning: #b45309;
  --pending: #fbbf24;
  --good: #047857;
  --frame-line: #e2e8f0;
  --caption-bg: rgb(15 23 42 / 90%);
  font-size: 14px;
  font-variant-numeric: tabular-nums;
}
header, .detections li { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
header { margin-bottom: 12px; }
h3, h4, ul, ol, p { margin: 0; padding: 0; }
h3 { font-size: 18px; }
h4 { font-size: 15px; }
.countdown { margin-left: auto; color: var(--danger); }
.viewer { display: grid; grid-template-columns: minmax(0, 1.5fr) minmax(320px, 1fr); gap: 20px; align-items: start; }
.stage {
  display: grid; place-items: center; background: var(--text); color: var(--frame-line);
  border-radius: 8px; overflow: hidden; min-height: 180px;
}
.stage:only-child { grid-column: 1 / -1; }
.stage p { padding: 16px; }
.capture { position: relative; width: 100%; }
.capture img { display: block; width: 100%; height: 100%; }
.trusted { --stroke: var(--ok); }
.pending { --stroke: var(--pending); }
.neutral { --stroke: var(--frame-line); }
.box { position: absolute; border: 2px solid var(--stroke); }
.box.face { border-style: dashed; }
.box.region { border-style: dashed; --stroke: var(--primary, #2563eb); }
.box span {
  position: absolute; top: 0; left: var(--label-left); right: var(--label-right); white-space: nowrap;
  padding: 3px 6px; background: var(--caption-bg); color: var(--panel); font-size: 12px;
  max-width: min(150px, 35vw); text-overflow: ellipsis; overflow: hidden;
}
.box.body span { top: auto; bottom: 0; }
.reason { background: var(--bg); border-left: 3px solid var(--primary); padding: 10px 12px; line-height: 1.6; }
.reason.alert { border-color: var(--danger); }
.facts { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
dt, .counts, time { color: var(--muted); font-size: 13px; }
dd { margin: 3px 0 0; font-weight: 600; font-size: 16px; }
.counts { margin: 14px 0 6px; }
ul, ol { list-style: none; overflow: auto; max-height: 168px; }
.detections li { padding: 8px 0; border-top: 1px solid var(--line); gap: 6px; }
.detections li::before { content: ''; background: var(--stroke); width: 8px; height: 8px; border-radius: 50%; }
.detections li:last-child { padding-bottom: 0; }
.detections span:last-child { margin-left: auto; }
.diagnostics { border-top: 1px solid var(--line); padding-top: 16px; margin-top: 16px; }
.timeline li { display: grid; grid-template-columns: auto 1fr; gap: 12px; font-size: 13px; line-height: 1.6; padding: 4px 0; }
.timeline li:first-child { color: var(--primary-dark); font-weight: 600; }
@media (max-width: 850px) {
  .viewer { grid-template-columns: minmax(0, 1fr); gap: 16px; }
  .countdown { margin-left: 0; }
}
</style>
