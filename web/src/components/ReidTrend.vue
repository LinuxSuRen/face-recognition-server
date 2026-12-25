<script setup>
import {computed} from 'vue'
import {formatScore} from '../errors'

const props = defineProps({history: {type: Array, required: true}, high: Number, low: Number})
// Use server time, not browser time. Keep gaps for null scores (including the
// first face sample) instead of drawing zeroes or joining unrelated segments.
const series = computed(() => {
  const end = Date.parse(props.history.at(-1)?.at)
  const points = props.history.map(({at, score}) => ({x: (Date.parse(at) - end + 60000) / 100, score}))
  const valid = points.filter(p => p.x >= 0 && Number.isFinite(p.score))
  const min = valid.some(p => p.score < 0) ? -1 : 0
  const y = score => (1 - score) * 100 / (1 - min)
  let line = '', previous
  for (const point of points) {
    if (!Number.isFinite(point.score) || !(point.x >= 0)) {
      previous = null
      continue
    }
    const connected = previous && point.x - previous.x <= 30
    const x = point.x.toFixed(2), value = y(point.score).toFixed(2)
    line += `${connected ? 'L' : 'M'}${x},${value}l0,0`
    previous = point
  }
  return {line, min, y}
})
const thresholds = computed(() => [
  {type: 'high', name: '高阈值', value: props.high},
  {type: 'low', name: '低阈值', value: props.low},
].filter(t => t.value > 0))
</script>

<template>
  <section class="trend">
    <header>
      <h4>ReID 外貌相似度</h4>
      <span v-for="t in thresholds" :key="t.type" class="muted" :class="t.type">{{ t.name }} {{ formatScore(t.value) }}</span>
    </header>
    <div class="plot">
      <div class="scale"><span>100%</span><span>{{ formatScore(series.min) }}</span></div>
      <svg viewBox="0 0 600 100" preserveAspectRatio="none" role="img" aria-label="最近 60 秒外貌余弦相似度，虚线为高低阈值">
        <line v-for="t in thresholds" :key="t.type" :class="t.type" x1="0" x2="600" :y1="series.y(t.value)" :y2="series.y(t.value)" />
        <path :d="series.line" />
      </svg>
      <span v-if="!series.line" class="empty muted">暂无有效比对样本</span>
    </div>
    <div class="axis"><span>60 秒前</span><span>30 秒前</span><span>最近分析</span></div>
    <p class="muted">余弦相似度不是身份概率。空白表示没有有效比对结果。</p>
  </section>
</template>

<style scoped>
header, .axis { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 14px; }
h4 { margin: 0 auto 0 0; font-size: 15px; }
.high { --stroke: var(--good); }
.low { --stroke: var(--warning); }
header span::before { content: ''; display: inline-block; width: 16px; vertical-align: middle; margin-right: 5px; border-top: 2px dashed var(--stroke); }
.plot, .axis { margin-left: 42px; font-size: 12px; color: var(--muted); }
.plot { position: relative; margin-top: 14px; }
.scale { position: absolute; right: calc(100% + 6px); height: 100%; display: flex; flex-direction: column; justify-content: space-between; text-align: right; }
svg { display: block; width: 100%; height: 100px; border-block: 1px solid var(--line); overflow: visible; }
line, path { vector-effect: non-scaling-stroke; }
line { stroke: var(--stroke); stroke-dasharray: 4 4; }
path { fill: none; stroke: var(--primary); stroke-linecap: round; stroke-linejoin: round; stroke-width: 2.5; }
.empty { position: absolute; top: 50%; left: 50%; transform: translate(-50%, -50%); white-space: nowrap; padding: 4px; background: var(--panel); }
.axis { justify-content: space-between; margin-top: 5px; }
p { margin: 8px 0 0; }
</style>
