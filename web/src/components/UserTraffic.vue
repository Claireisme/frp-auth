<template>
  <div>
    <div class="toolbar">
      <el-radio-group v-model="range" @change="load">
        <el-radio-button value="day">近 30 天</el-radio-button>
        <el-radio-button value="month">近 12 个月</el-radio-button>
      </el-radio-group>
      <el-switch v-model="byProxy" active-text="按代理分组" @change="load" />
      <span class="muted usage">本月已用：<QuotaBar :used="used" :quota="quota" class="inline-quota" /></span>
    </div>
    <div v-loading="loading">
      <BarChart :labels="labels" :series="series" :format="formatBytes" :tick-label="tick" :label-title="range === 'day' ? '日期' : '月份'"
        :aria-label="range === 'day' ? '近 30 天每日流量' : '近 12 个月每月流量'" />
    </div>
    <p class="muted">流量每 1 分钟从 frps 采集一次；http 代理在连接关闭后才计入。日期按服务器时区（{{ tz }}）。</p>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { api, getSettings, type DailyTraffic, type TrafficRow } from '../api'
import { formatBytes, run } from '../utils'
import BarChart, { type Series } from './BarChart.vue'
import QuotaBar from './QuotaBar.vue'

const props = defineProps<{ userId: number; username: string; used: number; quota: number }>()

const range = ref<'day' | 'month'>('day')
const byProxy = ref(false)
const loading = ref(false)
const labels = ref<string[]>([])
const series = ref<Series[]>([])
const tz = ref('')
const MAX_NAMED = 7 // 超出的代理并入“其他”，颜色不循环

const tick = (l: string) => (range.value === 'day' ? l.slice(5).replace('-', '/') : l)

// 生成 [from, to] 之间的全部日期或月份
function periods(from: string, to: string, month: boolean): string[] {
  const out: string[] = []
  if (month) {
    let [y, m] = from.split('-').map(Number)
    const [ty, tm] = to.split('-').map(Number)
    while (y < ty || (y === ty && m <= tm)) {
      out.push(`${y}-${String(m).padStart(2, '0')}`)
      if (++m > 12) {
        m = 1
        y++
      }
    }
    return out
  }
  const d = new Date(from + 'T00:00:00Z')
  const end = new Date(to + 'T00:00:00Z')
  for (; d <= end; d.setUTCDate(d.getUTCDate() + 1)) out.push(d.toISOString().slice(0, 10))
  return out
}

async function load() {
  loading.value = true
  await run(async () => {
    tz.value = (await getSettings()).timezone
    const p = new URLSearchParams({ user_id: String(props.userId), group: range.value })
    if (byProxy.value) p.set('by', 'proxy')
    const res = await api.get<{ from: string; to: string; items: (TrafficRow | DailyTraffic)[] }>(`/api/traffic?${p}`)
    const month = range.value === 'month'
    const ls = periods(res.from, month ? res.to.slice(0, 7) : res.to, month)
    const idx = new Map(ls.map((l, i) => [l, i]))
    if (!byProxy.value) {
      const values = ls.map(() => 0)
      for (const r of res.items) {
        const key = 'date' in r ? r.date : r.period
        const i = idx.get(key)
        if (i !== undefined) values[i] = r.bytes_in + r.bytes_out
      }
      labels.value = ls
      series.value = [{ name: '流量', values }]
      return
    }
    // 按代理：按总量排序，前 7 个单独显示，其余并入“其他”
    const per = new Map<string, number[]>()
    for (const r of res.items as TrafficRow[]) {
      const name = r.proxy_name || '?'
      if (!per.has(name)) per.set(name, ls.map(() => 0))
      const i = idx.get(r.period)
      if (i !== undefined) per.get(name)![i] += r.bytes_in + r.bytes_out
    }
    const sorted = [...per.entries()].sort((a, b) => sum(b[1]) - sum(a[1]))
    const prefix = props.username + '.'
    const named: Series[] = sorted.slice(0, MAX_NAMED).map(([n, v]) => ({ name: n.startsWith(prefix) ? n.slice(prefix.length) : n, values: v }))
    const rest = sorted.slice(MAX_NAMED)
    if (rest.length) named.push({ name: `其他（${rest.length} 个）`, values: ls.map((_, i) => rest.reduce((a, [, v]) => a + v[i], 0)), other: true })
    labels.value = ls
    series.value = named.length ? named : [{ name: '流量', values: ls.map(() => 0) }]
  })
  loading.value = false
}

const sum = (v: number[]) => v.reduce((a, b) => a + b, 0)

onMounted(load)
defineExpose({ load })
</script>

<style scoped>
.usage {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin-left: auto;
}
.inline-quota {
  width: 220px;
}
@media (max-width: 640px) {
  .usage {
    margin-left: 0;
  }
}
</style>
