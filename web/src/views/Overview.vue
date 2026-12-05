<template>
  <div>
    <el-alert v-if="server && !server.reachable" type="error" :closable="false" show-icon class="gap"
      title="无法连接 frps Dashboard" :description="server.error" />
    <el-alert v-else-if="server && server.tested === false" type="warning" :closable="false" show-icon class="gap"
      :title="`frps 版本 ${server.info?.version} 未经测试`"
      :description="`本版本 frp-auth 已测试的 frp 版本：${server.tested_versions.join(', ')}。插件协议可能有变化，建议使用 frpauth upgrade 回到已测试版本。`" />

    <div class="stat-grid">
      <el-card shadow="never">
        <div class="muted">用户</div>
        <div class="stat-value">{{ users.total }}</div>
        <div class="muted">其中禁用 {{ users.disabled }} · 过期 {{ users.expired }}</div>
      </el-card>
      <el-card shadow="never">
        <div class="muted">在线代理</div>
        <div class="stat-value">{{ online }}</div>
        <div class="muted">客户端连接 {{ server?.info?.clientCounts ?? '—' }}</div>
      </el-card>
      <el-card shadow="never">
        <div class="muted">本月总流量</div>
        <div class="stat-value">{{ formatBytes(users.traffic) }}</div>
        <div class="muted">时区 {{ settings?.timezone }}</div>
      </el-card>
      <el-card shadow="never">
        <div class="muted">frps 版本</div>
        <div class="stat-value">{{ server?.info?.version ?? '—' }}</div>
        <div>
          <el-tag v-if="server?.tested" type="success" size="small">已测试</el-tag>
          <el-tag v-else-if="server?.reachable" type="warning" size="small">未测试</el-tag>
          <el-tag v-else-if="server" type="danger" size="small">不可达</el-tag>
        </div>
      </el-card>
    </div>

    <el-card shadow="never">
      <template #header>
        <div class="page-header" style="margin: 0">
          <span>快速开始</span>
          <el-button type="primary" :icon="Plus" @click="$router.push('/users/new')">新建用户</el-button>
        </div>
      </template>
      <ol class="steps">
        <li>新建用户，填写端口范围、允许的代理类型等。</li>
        <li>在用户的「客户端配置」页复制或下载 <span class="mono">frpc.toml</span>，发给对方。</li>
        <li>对方运行 <span class="mono">frpc -c frpc.toml</span>，即可在「代理」页看到上线状态。</li>
      </ol>
      <p class="muted">流量趋势图与 Top 用户排行将在后续版本（M3）提供。</p>
    </el-card>
  </div>
</template>

<script setup lang="ts">
import { onMounted, reactive, ref } from 'vue'
import { Plus } from '@element-plus/icons-vue'
import { api, getSettings, type Page, type Proxy, type ServerInfo, type Settings, type User } from '../api'
import { formatBytes, run } from '../utils'

const server = ref<ServerInfo>()
const settings = ref<Settings>()
const online = ref(0)
const users = reactive({ total: 0, disabled: 0, expired: 0, traffic: 0 })

onMounted(() =>
  run(async () => {
    const [s, st, us, ps] = await Promise.all([
      api.get<ServerInfo>('/api/server/info'),
      getSettings(),
      api.get<Page<User>>('/api/users?page_size=100'),
      api.get<Page<Proxy>>('/api/proxies?online=true&page_size=1'),
    ])
    server.value = s
    settings.value = st
    online.value = ps.total
    users.total = us.total
    // 用户数超过 100 时统计值只覆盖第一页，M3 由专门的统计接口替代
    users.disabled = us.items.filter((u) => u.status === 'disabled').length
    users.expired = us.items.filter((u) => u.expired).length
    users.traffic = us.items.reduce((a, u) => a + u.month_traffic_bytes, 0)
  }),
)
</script>

<style scoped>
.gap {
  margin-bottom: var(--app-gap);
}
.steps {
  margin: 0 0 8px;
  padding-left: 20px;
  line-height: 2;
}
</style>
