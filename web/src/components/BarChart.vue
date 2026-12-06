<template>
  <div class="bar-chart">
    <div v-if="series.length > 1" class="legend" role="list">
      <span v-for="(s, i) in series" :key="s.name" class="legend-item" role="listitem">
        <i class="swatch" :style="{ background: color(i, s) }" />{{ s.name }}
      </span>
    </div>
    <div ref="box" class="plot" :style="{ height: height + 'px' }" @mouseleave="active = -1">
      <svg v-if="width > 0" :width="width" :height="height" role="img" :aria-label="ariaLabel">
        <!-- 网格与 y 轴刻度 -->
        <g class="grid">
          <template v-for="t in ticks" :key="t">
            <line :x1="padL" :x2="width - padR" :y1="y(t)" :y2="y(t)" />
            <text :x="padL - 8" :y="y(t)" text-anchor="end" dominant-baseline="middle">{{ format(t) }}</text>
          </template>
        </g>
        <!-- 悬停的列背景 -->
        <rect v-if="active >= 0" class="hover-band" :x="padL + active * band" :y="padT" :width="band" :height="innerH" />
        <!-- 柱 -->
        <g v-for="(_, i) in labels" :key="i">
          <path v-for="seg in segments(i)" :key="seg.key" :d="seg.d" :fill="seg.fill" />
        </g>
        <!-- x 轴标签 -->
        <g class="xlabels">
          <text v-for="(l, i) in labels" v-show="(labels.length - 1 - i) % xStep === 0"
            :key="i" :x="padL + i * band + band / 2" :y="height - 6" text-anchor="middle">{{ tickLabel ? tickLabel(l) : l }}</text>
        </g>
        <line class="baseline" :x1="padL" :x2="width - padR" :y1="padT + innerH" :y2="padT + innerH" />
        <text v-if="max === 0" class="empty" :x="padL + innerW / 2" :y="padT + innerH / 2" text-anchor="middle">暂无流量</text>
        <!-- 悬停命中区域：整列，比柱子大 -->
        <rect v-for="(_, i) in labels" :key="'hit' + i" class="hit" :x="padL + i * band" :y="padT" :width="band" :height="innerH"
          @mouseenter="active = i" @click="active = i" />
      </svg>
      <div v-if="active >= 0" class="tip" :style="tipStyle">
        <div class="tip-title">{{ labels[active] }}</div>
        <div v-for="(s, si) in tipRows" :key="s.name" class="tip-row">
          <i class="swatch" :style="{ background: color(si, s) }" />
          <span class="tip-name">{{ s.name }}</span>
          <span class="tip-val">{{ format(s.values[active]) }}</span>
        </div>
        <div v-if="series.length > 1" class="tip-row total">
          <span class="tip-name">合计</span><span class="tip-val">{{ format(totals[active]) }}</span>
        </div>
      </div>
    </div>
    <div class="table-toggle">
      <el-link :underline="false" type="info" @click="showTable = !showTable">{{ showTable ? '收起表格' : '查看表格' }}</el-link>
    </div>
    <el-table v-if="showTable" :data="tableRows" size="small" max-height="320" class="table">
      <el-table-column prop="label" :label="labelTitle" min-width="110" />
      <el-table-column v-for="(s, i) in series" :key="s.name" :label="s.name" align="right" min-width="100">
        <template #default="{ row }">{{ format(row.values[i]) }}</template>
      </el-table-column>
      <el-table-column v-if="series.length > 1" label="合计" align="right" min-width="100">
        <template #default="{ row }">{{ format(row.total) }}</template>
      </el-table-column>
    </el-table>
  </div>
</template>

<script setup lang="ts">
// 轻量柱状图（SVG，无第三方依赖）：单序列或堆叠多序列，整列悬停提示，附表格视图。
// 颜色按序列固定顺序取 --viz-1..8（由调用方保证序列顺序稳定），名为“其他”的序列用中性灰。
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'

export interface Series {
  name: string
  values: number[]
  other?: boolean
}

const props = withDefaults(
  defineProps<{
    labels: string[]
    series: Series[]
    format: (n: number) => string
    tickLabel?: (l: string) => string
    height?: number
    ariaLabel?: string
    labelTitle?: string
  }>(),
  { height: 220, ariaLabel: '柱状图', labelTitle: '日期' },
)

const box = ref<HTMLElement>()
const width = ref(0)
const active = ref(-1)
const showTable = ref(false)
let ro: ResizeObserver | undefined
onMounted(() => {
  ro = new ResizeObserver(([e]) => (width.value = Math.floor(e.contentRect.width)))
  if (box.value) ro.observe(box.value)
})
onBeforeUnmount(() => ro?.disconnect())

const padL = 64
const padR = 8
const padT = 8
const padB = 24
const innerW = computed(() => Math.max(0, width.value - padL - padR))
const innerH = computed(() => props.height - padT - padB)
const band = computed(() => (props.labels.length ? innerW.value / props.labels.length : 0))
const barW = computed(() => Math.max(2, Math.min(24, band.value * 0.6)))

const totals = computed(() => props.labels.map((_, i) => props.series.reduce((a, s) => a + (s.values[i] || 0), 0)))
const max = computed(() => Math.max(0, ...totals.value))

// 按 1024 进制选“整”刻度：1/2/5 × 10^n 个单位
const ticks = computed(() => {
  const m = max.value
  if (m <= 0) return [0]
  let unit = 1
  while (m / unit >= 1024 && unit < 1024 ** 4) unit *= 1024
  const raw = m / unit / 4
  const p = 10 ** Math.floor(Math.log10(raw))
  const step = ([1, 2, 5, 10].find((k) => k * p >= raw) || 10) * p * unit
  const out: number[] = []
  for (let v = 0; v <= m + step * 0.001; v += step) out.push(v)
  if (out[out.length - 1] < m) out.push(out[out.length - 1] + step)
  return out
})
const top = computed(() => ticks.value[ticks.value.length - 1] || 1)
const y = (v: number) => padT + innerH.value - (v / top.value) * innerH.value

const xStep = computed(() => Math.max(1, Math.ceil((props.labels.length * 56) / Math.max(1, innerW.value))))

function color(i: number, s: Series) {
  return s.other ? 'var(--viz-other)' : `var(--viz-${(i % 8) + 1})`
}

// 柱顶 4px 圆角，底部方角；堆叠段之间留 2px 表面色间隙
function barPath(x: number, yTop: number, w: number, h: number, round: boolean) {
  const r = round ? Math.min(4, w / 2, h) : 0
  const yb = yTop + h
  return `M${x},${yb}V${yTop + r}Q${x},${yTop} ${x + r},${yTop}H${x + w - r}Q${x + w},${yTop} ${x + w},${yTop + r}V${yb}Z`
}

function segments(i: number) {
  const x = padL + i * band.value + (band.value - barW.value) / 2
  const segs: { key: string; d: string; fill: string }[] = []
  const nonzero = props.series.map((s, si) => ({ s, si, v: s.values[i] || 0 })).filter((t) => t.v > 0)
  let acc = 0
  nonzero.forEach((t, k) => {
    const y0 = y(acc)
    acc += t.v
    const y1 = y(acc)
    const gap = k > 0 ? 2 : 0
    const h = Math.max(0, y0 - y1 - gap)
    if (h <= 0) return
    segs.push({ key: t.s.name, d: barPath(x, y1, barW.value, h, k === nonzero.length - 1), fill: color(t.si, t.s) })
  })
  return segs
}

const tipRows = computed(() => props.series)
const tipStyle = computed(() => {
  const cx = padL + active.value * band.value + band.value / 2
  const left = cx > width.value / 2
  return left ? { right: `${width.value - cx + 12}px`, top: '8px' } : { left: `${cx + 12}px`, top: '8px' }
})

const tableRows = computed(() =>
  props.labels.map((label, i) => ({ label, values: props.series.map((s) => s.values[i] || 0), total: totals.value[i] })),
)
</script>

<style scoped>
.plot {
  position: relative;
  width: 100%;
}
svg {
  display: block;
  font-size: 11px;
}
.grid line {
  stroke: var(--el-border-color-lighter);
  stroke-width: 1;
}
.grid text,
.xlabels text {
  fill: var(--el-text-color-secondary);
  font-variant-numeric: tabular-nums;
}
.baseline {
  stroke: var(--el-border-color);
  stroke-width: 1;
}
.empty {
  fill: var(--el-text-color-placeholder);
  font-size: 13px;
}
.hover-band {
  fill: var(--el-fill-color-light);
}
.hit {
  fill: transparent;
  cursor: default;
}
.legend {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 14px;
  margin-bottom: 8px;
  font-size: 12px;
  color: var(--el-text-color-regular);
}
.legend-item {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
.swatch {
  display: inline-block;
  width: 10px;
  height: 10px;
  border-radius: 2px;
  flex: none;
}
.tip {
  position: absolute;
  z-index: 2;
  min-width: 140px;
  padding: 8px 10px;
  border-radius: 6px;
  background: var(--el-bg-color-overlay);
  border: 1px solid var(--el-border-color-light);
  box-shadow: var(--el-box-shadow-light);
  font-size: 12px;
  pointer-events: none;
}
.tip-title {
  font-weight: 600;
  margin-bottom: 4px;
}
.tip-row {
  display: flex;
  align-items: center;
  gap: 6px;
  line-height: 1.8;
}
.tip-name {
  flex: 1;
  color: var(--el-text-color-regular);
}
.tip-val {
  font-variant-numeric: tabular-nums;
  color: var(--el-text-color-primary);
}
.tip-row.total {
  border-top: 1px solid var(--el-border-color-lighter);
  margin-top: 2px;
}
.table-toggle {
  text-align: right;
  margin-top: 4px;
}
.table {
  margin-top: 6px;
}
</style>
