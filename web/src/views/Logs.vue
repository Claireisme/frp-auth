<template>
  <div>
    <div class="page-header"><h2>审计日志</h2></div>
    <div class="toolbar">
      <el-select v-model="userId" placeholder="全部用户" clearable filterable style="width: 160px" @change="reload">
        <el-option v-for="u in users" :key="u.id" :label="u.display_name || u.username" :value="u.id" />
      </el-select>
      <el-select v-model="action" placeholder="全部操作" clearable filterable style="width: 160px" @change="reload">
        <el-option v-for="(label, key) in actionLabels" :key="key" :label="label" :value="key" />
      </el-select>
      <el-date-picker v-model="range" type="datetimerange" start-placeholder="开始时间" end-placeholder="结束时间" style="max-width: 380px" @change="reload" />
    </div>
    <el-table v-loading="loading" :data="items" empty-text="暂无记录">
      <el-table-column label="时间" width="170">
        <template #default="{ row }">{{ formatTime(row.time) }}</template>
      </el-table-column>
      <el-table-column label="操作" width="130">
        <template #default="{ row }">
          <el-tag :type="isRejectAction(row.action) ? 'danger' : row.actor === 'plugin' ? 'info' : 'primary'" size="small">
            {{ actionLabels[row.action] ?? row.action }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column label="用户" width="130">
        <template #default="{ row }">
          <router-link v-if="row.user_id" :to="`/users/${row.user_id}`">{{ row.username || `#${row.user_id}` }}</router-link>
          <span v-else-if="row.detail?.user" class="mono">{{ row.detail.user }}</span>
          <span v-else class="muted">—</span>
        </template>
      </el-table-column>
      <el-table-column label="操作者" width="130">
        <template #default="{ row }"><span class="mono">{{ actorLabel(row.actor) }}</span></template>
      </el-table-column>
      <el-table-column label="详情" min-width="260" show-overflow-tooltip>
        <template #default="{ row }">
          <span v-if="row.detail?.reason" class="reason">{{ row.detail.reason }}</span>
          <span class="muted mono">{{ detailText(row.detail) }}</span>
        </template>
      </el-table-column>
      <el-table-column label="IP" width="140">
        <template #default="{ row }"><span class="mono">{{ row.ip || '—' }}</span></template>
      </el-table-column>
    </el-table>
    <div class="pager">
      <el-pagination v-model:current-page="page" :page-size="size" :total="total" layout="total, prev, pager, next" hide-on-single-page @current-change="load" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import { api, type AuditLog, type Page, type User } from '../api'
import { actionLabels, formatTime, isRejectAction, run } from '../utils'

const route = useRoute()
const items = ref<AuditLog[]>([])
const users = ref<User[]>([])
const total = ref(0)
const page = ref(1)
const size = 30
const userId = ref<number | undefined>(route.query.user_id ? Number(route.query.user_id) : undefined)
const action = ref('')
const range = ref<[Date, Date] | null>(null)
const loading = ref(false)

function actorLabel(a: string) {
  if (a === 'plugin') return 'frps 插件'
  if (a === 'cli') return '命令行'
  return a.replace(/^admin:/, '管理员 ')
}

function detailText(d: Record<string, unknown>) {
  const rest = Object.entries(d ?? {}).filter(([k, v]) => k !== 'reason' && k !== 'user' && v !== '' && v !== null && v !== 0)
  return rest.map(([k, v]) => `${k}=${typeof v === 'object' ? JSON.stringify(v) : v}`).join(' ')
}

async function load() {
  loading.value = true
  const q = new URLSearchParams({ page: String(page.value), page_size: String(size) })
  if (userId.value) q.set('user_id', String(userId.value))
  if (action.value) q.set('action', action.value)
  if (range.value) {
    q.set('from', range.value[0].toISOString())
    q.set('to', range.value[1].toISOString())
  }
  await run(async () => {
    const r = await api.get<Page<AuditLog>>(`/api/logs?${q}`)
    items.value = r.items ?? []
    total.value = r.total
  })
  loading.value = false
}

function reload() {
  page.value = 1
  load()
}

onMounted(() => {
  load()
  api.get<Page<User>>('/api/users?page_size=100').then((r) => (users.value = r.items ?? []), () => {})
})
</script>

<style scoped>
.reason {
  color: var(--el-color-danger);
  margin-right: 8px;
}
</style>
