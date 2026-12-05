<template>
  <div>
    <div class="toolbar">
      <el-select v-model="online" placeholder="全部状态" clearable style="width: 120px" @change="reload">
        <el-option label="在线" value="true" />
        <el-option label="离线" value="false" />
      </el-select>
      <el-select v-model="type" placeholder="全部类型" clearable style="width: 120px" @change="reload">
        <el-option v-for="t in types" :key="t" :label="t" :value="t" />
      </el-select>
      <el-button :icon="Refresh" @click="load">刷新</el-button>
    </div>
    <el-table v-loading="loading" :data="items" empty-text="暂无代理。客户端连上后会出现在这里。">
      <el-table-column label="状态" width="80">
        <template #default="{ row }">
          <el-tag v-if="row.online" type="success" size="small" effect="dark">在线</el-tag>
          <el-tag v-else type="info" size="small">离线</el-tag>
        </template>
      </el-table-column>
      <el-table-column label="代理名" min-width="160">
        <template #default="{ row }"><span class="mono">{{ row.name }}</span></template>
      </el-table-column>
      <el-table-column v-if="!userId" label="用户" min-width="120">
        <template #default="{ row }">
          <router-link :to="`/users/${row.user_id}`">{{ row.display_name || row.username }}</router-link>
        </template>
      </el-table-column>
      <el-table-column prop="type" label="类型" width="80" />
      <el-table-column label="访问地址" min-width="200">
        <template #default="{ row }"><span class="mono">{{ address(row) }}</span></template>
      </el-table-column>
      <el-table-column label="今日流量" width="110">
        <template #default="{ row }">{{ formatBytes(row.today_traffic_bytes) }}</template>
      </el-table-column>
      <el-table-column label="上线 / 下线时间" min-width="170">
        <template #default="{ row }">
          <div>{{ formatTime(row.last_start_at) }}</div>
          <div v-if="!row.online" class="muted">{{ formatTime(row.last_close_at) }}</div>
        </template>
      </el-table-column>
    </el-table>
    <div class="pager">
      <el-pagination v-model:current-page="page" :page-size="size" :total="total" layout="total, prev, pager, next" hide-on-single-page @current-change="load" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { Refresh } from '@element-plus/icons-vue'
import { api, getSettings, type Page, type Proxy, type Settings } from '../api'
import { formatBytes, formatTime, run } from '../utils'

const props = defineProps<{ userId?: number }>()
const items = ref<Proxy[]>([])
const total = ref(0)
const page = ref(1)
const size = 20
const online = ref('')
const type = ref('')
const loading = ref(false)
const settings = ref<Settings>()
const types = ref<string[]>([])

function address(p: Proxy): string {
  const s = settings.value
  if (p.remote_port) return `${s?.public_addr ?? ''}:${p.remote_port}`
  const scheme = s?.tls ? 'https' : 'http'
  if (p.subdomain && s?.subdomain_host) return `${scheme}://${p.subdomain}.${s.subdomain_host}`
  if (p.custom_domains) return p.custom_domains.split(',').map((d) => `${scheme}://${d}`).join(' ')
  return '—'
}

async function load() {
  loading.value = true
  const q = new URLSearchParams({ page: String(page.value), page_size: String(size) })
  if (props.userId) q.set('user_id', String(props.userId))
  if (online.value) q.set('online', online.value)
  if (type.value) q.set('type', type.value)
  await run(async () => {
    const r = await api.get<Page<Proxy>>(`/api/proxies?${q}`)
    items.value = r.items ?? []
    total.value = r.total
  })
  loading.value = false
}

function reload() {
  page.value = 1
  load()
}

// 每 15 秒自动刷新在线状态
let timer: number | undefined
onMounted(async () => {
  await run(async () => {
    settings.value = await getSettings()
    types.value = settings.value.all_proxy_types
  })
  load()
  timer = window.setInterval(() => document.visibilityState === 'visible' && load(), 15000)
})
onBeforeUnmount(() => clearInterval(timer))
</script>
