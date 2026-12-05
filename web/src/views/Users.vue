<template>
  <div>
    <div class="page-header">
      <h2>用户</h2>
      <el-button type="primary" :icon="Plus" @click="$router.push('/users/new')">新建用户</el-button>
    </div>
    <div class="toolbar">
      <el-input v-model="q" placeholder="搜索用户名 / 显示名" clearable style="width: 220px" :prefix-icon="Search" @input="onSearch" />
      <el-select v-model="status" placeholder="全部状态" clearable style="width: 140px" @change="reload">
        <el-option label="正常" value="active" />
        <el-option label="已禁用" value="disabled" />
        <el-option label="已过期" value="expired" />
      </el-select>
    </div>
    <el-table v-loading="loading" :data="items" empty-text="还没有用户，点右上角新建" @row-click="(r: User) => $router.push(`/users/${r.id}`)" class="clickable">
      <el-table-column label="用户" min-width="150">
        <template #default="{ row }">
          <div>{{ row.display_name || row.username }}</div>
          <div class="muted mono">{{ row.username }}</div>
        </template>
      </el-table-column>
      <el-table-column label="状态" width="90">
        <template #default="{ row }"><StatusTag :user="row" /></template>
      </el-table-column>
      <el-table-column label="端口段" width="120">
        <template #default="{ row }"><span class="mono">{{ row.port_min }}-{{ row.port_max }}</span></template>
      </el-table-column>
      <el-table-column label="在线代理" width="90" align="center">
        <template #default="{ row }">
          <el-tag v-if="row.online_proxies" type="success" size="small" round>{{ row.online_proxies }}</el-tag>
          <span v-else class="muted">0</span>
        </template>
      </el-table-column>
      <el-table-column label="本月流量" min-width="160">
        <template #default="{ row }"><QuotaBar :used="row.month_traffic_bytes" :quota="row.monthly_quota_bytes" /></template>
      </el-table-column>
      <el-table-column label="最后登录" min-width="150">
        <template #default="{ row }">
          <div>{{ formatTime(row.last_login_at) }}</div>
          <div class="muted mono">{{ row.last_login_ip }}</div>
        </template>
      </el-table-column>
      <el-table-column label="操作" width="200" fixed="right">
        <template #default="{ row }">
          <div @click.stop>
            <el-button link type="primary" @click="$router.push(`/users/${row.id}/edit`)">编辑</el-button>
            <el-button v-if="row.status === 'active'" link type="warning" @click="setStatus(row, 'disable')">禁用</el-button>
            <el-button v-else link type="success" @click="setStatus(row, 'enable')">启用</el-button>
            <el-button link type="primary" tag="a" :href="`/api/users/${row.id}/frpc.toml?download=1`">配置</el-button>
          </div>
        </template>
      </el-table-column>
    </el-table>
    <div class="pager">
      <el-pagination v-model:current-page="page" :page-size="size" :total="total" layout="total, prev, pager, next" hide-on-single-page @current-change="load" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { ElMessageBox } from 'element-plus'
import { Plus, Search } from '@element-plus/icons-vue'
import { api, type Page, type User } from '../api'
import { formatTime, run } from '../utils'
import StatusTag from '../components/StatusTag.vue'
import QuotaBar from '../components/QuotaBar.vue'

const items = ref<User[]>([])
const total = ref(0)
const page = ref(1)
const size = 20
const q = ref('')
const status = ref('')
const loading = ref(false)

async function load() {
  loading.value = true
  const p = new URLSearchParams({ page: String(page.value), page_size: String(size) })
  if (q.value) p.set('q', q.value)
  if (status.value) p.set('status', status.value)
  await run(async () => {
    const r = await api.get<Page<User>>(`/api/users?${p}`)
    items.value = r.items ?? []
    total.value = r.total
  })
  loading.value = false
}

function reload() {
  page.value = 1
  load()
}

let timer: number | undefined
function onSearch() {
  clearTimeout(timer)
  timer = window.setTimeout(reload, 300)
}

async function setStatus(u: User, act: 'enable' | 'disable') {
  if (act === 'disable') {
    const ok = await ElMessageBox.confirm(`禁用后 ${u.display_name || u.username} 的客户端会在 1 分钟内断开，且无法再连接。`, '禁用用户', {
      type: 'warning', confirmButtonText: '禁用', cancelButtonText: '取消',
    }).catch(() => false)
    if (!ok) return
  }
  if (await run(() => api.post(`/api/users/${u.id}/${act}`), act === 'disable' ? '已禁用' : '已启用')) load()
}

onMounted(load)
</script>

<style scoped>
.clickable :deep(.el-table__row) {
  cursor: pointer;
}
</style>
