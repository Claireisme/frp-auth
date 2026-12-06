<template>
  <div>
    <el-alert v-if="server && !server.reachable" type="error" :closable="false" show-icon class="gap"
      title="无法连接 frps Dashboard（流量统计暂停）" :description="server.error" />
    <el-alert v-else-if="server && server.tested === false" type="warning" :closable="false" show-icon class="gap"
      :title="`frps 版本 ${server.info?.version} 未经测试`"
      :description="`本版本 frp-auth 已测试的 frp 版本：${server.tested_versions.join(', ')}。插件协议可能有变化，建议使用 frpauth upgrade 回到已测试版本。`" />

    <div class="stat-grid">
      <el-card shadow="never">
        <div class="muted">用户</div>
        <div class="stat-value">{{ sum?.users_total ?? '—' }}</div>
        <div class="muted">禁用 {{ sum?.users_disabled ?? 0 }} · 过期 {{ sum?.users_expired ?? 0 }} · 超配额 {{ sum?.users_overquota ?? 0 }}</div>
      </el-card>
      <el-card shadow="never">
        <div class="muted">在线</div>
        <div class="stat-value">{{ sum?.online_users ?? '—' }} <span class="unit">人</span></div>
        <div class="muted">在线代理 {{ sum?.online_proxies ?? 0 }} 个</div>
      </el-card>
      <el-card shadow="never">
        <div class="muted">今日流量</div>
        <div class="stat-value">{{ sum ? formatBytes(sum.today_bytes) : '—' }}</div>
        <div class="muted">本月 {{ sum ? formatBytes(sum.month_bytes) : '—' }}</div>
      </el-card>
      <el-card shadow="never">
        <div class="muted">frps 版本</div>
        <div class="stat-value">{{ server?.info?.version ?? '—' }}</div>
        <div>
          <el-tag v-if="server?.tested" type="success" size="small">已测试</el-tag>
          <el-tag v-else-if="server?.reachable" type="warning" size="small">未测试</el-tag>
          <el-tag v-else-if="server" type="danger" size="small">不可达</el-tag>
          <span class="muted"> 客户端 {{ server?.info?.clientCounts ?? '—' }}</span>
        </div>
      </el-card>
    </div>

    <div class="two-col">
      <el-card shadow="never">
        <template #header>近 7 天流量</template>
        <BarChart v-if="sum" :labels="sum.daily.map((d) => d.date)" :series="dailySeries" :format="formatBytes"
          :tick-label="shortDate" aria-label="近 7 天每日流量柱状图" />
      </el-card>
      <el-card shadow="never">
        <template #header>本月用量排行</template>
        <el-empty v-if="sum && !sum.top_users.length" description="本月还没有流量" :image-size="60" />
        <div v-for="u in sum?.top_users" :key="u.id" class="rank-row">
          <router-link :to="`/users/${u.id}?tab=traffic`" class="rank-name">{{ u.display_name || u.username }}</router-link>
          <div class="rank-bar">
            <QuotaBar v-if="u.quota_bytes > 0" :used="u.bytes" :quota="u.quota_bytes" />
            <template v-else>
              <el-progress :percentage="Math.round((u.bytes / maxTop) * 100)" :show-text="false" :stroke-width="6" />
              <span class="muted">{{ formatBytes(u.bytes) }} / 不限</span>
            </template>
          </div>
        </div>
      </el-card>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { api, type ServerInfo, type Summary } from '../api'
import { formatBytes, run } from '../utils'
import BarChart from '../components/BarChart.vue'
import QuotaBar from '../components/QuotaBar.vue'

const server = ref<ServerInfo>()
const sum = ref<Summary>()

const dailySeries = computed(() => [{ name: '流量', values: sum.value?.daily.map((d) => d.bytes_in + d.bytes_out) ?? [] }])
const maxTop = computed(() => Math.max(1, ...(sum.value?.top_users.map((u) => u.bytes) ?? [])))
const shortDate = (d: string) => d.slice(5).replace('-', '/')

async function load() {
  await run(async () => {
    ;[server.value, sum.value] = await Promise.all([
      api.get<ServerInfo>('/api/server/info'),
      api.get<Summary>('/api/dashboard/summary'),
    ])
  })
}

let timer: number | undefined
onMounted(() => {
  load()
  timer = window.setInterval(load, 60_000)
})
onBeforeUnmount(() => clearInterval(timer))
</script>

<style scoped>
.gap {
  margin-bottom: var(--app-gap);
}
.unit {
  font-size: 14px;
  font-weight: 400;
  color: var(--el-text-color-secondary);
}
.two-col {
  display: grid;
  grid-template-columns: minmax(0, 3fr) minmax(0, 2fr);
  gap: var(--app-gap);
}
@media (max-width: 900px) {
  .two-col {
    grid-template-columns: minmax(0, 1fr);
  }
}
.rank-row {
  display: grid;
  grid-template-columns: 96px minmax(0, 1fr);
  align-items: center;
  gap: 12px;
  padding: 6px 0;
}
.rank-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--el-text-color-primary);
  text-decoration: none;
}
.rank-name:hover {
  color: var(--el-color-primary);
}
</style>
