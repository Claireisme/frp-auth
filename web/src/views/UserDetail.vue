<template>
  <div v-loading="!user && loading">
    <template v-if="user">
      <div class="page-header">
        <div>
          <h2>{{ user.display_name || user.username }} <StatusTag :user="user" /></h2>
          <div class="muted mono">{{ user.username }}</div>
        </div>
        <div class="actions">
          <el-button :icon="Edit" @click="$router.push(`/users/${user.id}/edit`)">编辑</el-button>
          <el-button v-if="user.status === 'active'" type="warning" plain @click="setStatus('disable')">禁用</el-button>
          <el-button v-else type="success" plain @click="setStatus('enable')">启用</el-button>
          <el-button type="danger" plain :icon="Delete" @click="remove">删除</el-button>
        </div>
      </div>

      <el-tabs v-model="tab" @tab-change="onTab">
        <el-tab-pane label="基本信息" name="info">
          <el-descriptions :column="descCols" border>
            <el-descriptions-item label="端口段"><span class="mono">{{ user.port_min }}-{{ user.port_max }}</span></el-descriptions-item>
            <el-descriptions-item label="代理数上限">{{ user.max_proxies || '不限' }}</el-descriptions-item>
            <el-descriptions-item label="在线代理">{{ user.online_proxies }}</el-descriptions-item>
            <el-descriptions-item label="允许的类型">
              <el-tag v-for="t in user.allowed_types" :key="t" size="small" class="tag">{{ t }}</el-tag>
            </el-descriptions-item>
            <el-descriptions-item label="带宽上限">{{ user.bandwidth_limit ? user.bandwidth_limit + '/s（每代理）' : '不限' }}</el-descriptions-item>
            <el-descriptions-item label="到期时间">{{ formatDate(user.expire_at) }}</el-descriptions-item>
            <el-descriptions-item label="本月流量" :span="descCols">
              <QuotaBar :used="user.month_traffic_bytes" :quota="user.monthly_quota_bytes" style="max-width: 360px" />
            </el-descriptions-item>
            <el-descriptions-item label="访客 IP 白名单" :span="descCols">
              <span v-if="!user.allowed_visitor_cidrs?.length" class="muted">不限制</span>
              <span v-else class="mono">{{ user.allowed_visitor_cidrs.join(', ') }}</span>
            </el-descriptions-item>
            <el-descriptions-item label="最后登录">{{ formatTime(user.last_login_at) }} <span class="muted mono">{{ user.last_login_ip }}</span></el-descriptions-item>
            <el-descriptions-item label="创建时间">{{ formatTime(user.created_at) }}</el-descriptions-item>
            <el-descriptions-item label="备注" :span="descCols">{{ user.note || '—' }}</el-descriptions-item>
          </el-descriptions>
        </el-tab-pane>

        <el-tab-pane label="域名" name="domains">
          <div class="toolbar">
            <el-select v-model="newDomain.kind" style="width: 120px">
              <el-option label="子域名" value="subdomain" />
              <el-option label="自定义域名" value="custom" />
            </el-select>
            <el-input v-model="newDomain.value" :placeholder="newDomain.kind === 'subdomain' ? '如 mom-nas' : '如 nas.example.com'" style="width: 260px" @keyup.enter="addDomain">
              <template v-if="newDomain.kind === 'subdomain' && settings?.subdomain_host" #append>.{{ settings.subdomain_host }}</template>
            </el-input>
            <el-button type="primary" :disabled="!newDomain.value.trim()" @click="addDomain">添加</el-button>
          </div>
          <p class="muted">
            http 代理只能使用这里登记的域名。自定义域名需自行把 DNS 解析到服务器，且不能位于
            <span class="mono">{{ settings?.subdomain_host }}</span> 之下（那里请用子域名）。
          </p>
          <el-table :data="user.domains ?? []" empty-text="还没有域名">
            <el-table-column label="类型" width="120">
              <template #default="{ row }">{{ row.kind === 'subdomain' ? '子域名' : '自定义域名' }}</template>
            </el-table-column>
            <el-table-column label="访问地址" min-width="240">
              <template #default="{ row }"><span class="mono">{{ domainHost(row) }}</span></template>
            </el-table-column>
            <el-table-column label="操作" width="90">
              <template #default="{ row }">
                <el-button link type="danger" @click="removeDomain(row)">删除</el-button>
              </template>
            </el-table-column>
          </el-table>
        </el-tab-pane>

        <el-tab-pane label="代理" name="proxies">
          <ProxyTable v-if="tab === 'proxies'" :user-id="user.id" />
        </el-tab-pane>

        <el-tab-pane label="流量" name="traffic">
          <UserTraffic v-if="tab === 'traffic'" :user-id="user.id" :username="user.username"
            :used="user.month_traffic_bytes" :quota="user.monthly_quota_bytes" />
        </el-tab-pane>

        <el-tab-pane label="客户端配置" name="config">
          <el-alert v-if="route.query.created" type="success" show-icon :closable="false" class="gap"
            title="用户已创建。把下面的配置发给对方，对方用 frpc 运行即可。" />
          <div class="toolbar">
            <span class="muted label">附带示例：</span>
            <el-checkbox-group v-model="examples" @change="loadConfig">
              <el-checkbox value="ssh">SSH</el-checkbox>
              <el-checkbox value="rdp">远程桌面</el-checkbox>
              <el-checkbox v-if="settings?.http_proxies !== false" value="web">网站</el-checkbox>
              <el-checkbox value="nas">NAS</el-checkbox>
            </el-checkbox-group>
          </div>
          <div class="toolbar">
            <el-button type="primary" :icon="CopyDocument" @click="copyConfig">复制配置</el-button>
            <el-button :icon="Download" tag="a" :href="downloadURL">下载 frpc.toml</el-button>
            <el-button type="danger" plain :icon="RefreshRight" @click="resetToken">重置 token</el-button>
          </div>
          <pre class="code-box" v-loading="configLoading">{{ config }}</pre>

          <h3 class="sub">一键安装（推荐）</h3>
          <InstallPanel :user-id="user.id" :examples="examples" />

          <h3 class="sub">手动运行</h3>
          <p>
            从 <el-link type="primary" href="https://github.com/fatedier/frp/releases" target="_blank" rel="noopener noreferrer">frp 发布页</el-link>
            下载对应平台的 frp（版本 {{ settings?.frp_tested?.join(' / ') }}），解压后把 <span class="mono">frpc.toml</span> 放到 frpc 同一目录：
          </p>
          <el-tabs type="border-card" class="platforms">
            <el-tab-pane label="Windows"><code class="cmd">.\frpc.exe -c frpc.toml</code></el-tab-pane>
            <el-tab-pane label="macOS / Linux"><code class="cmd">./frpc -c frpc.toml</code></el-tab-pane>
            <el-tab-pane label="Docker">
              <code class="cmd">docker run -d --name frpc --restart unless-stopped --network host -v "$PWD/frpc.toml:/etc/frp/frpc.toml" fatedier/frpc:v{{ settings?.frp_tested?.[0] }} -c /etc/frp/frpc.toml</code>
            </el-tab-pane>
          </el-tabs>
          <p class="muted">配置里含有该用户的 token，请只发给本人。泄露后点「重置 token」，旧配置会立即失效。</p>
        </el-tab-pane>
      </el-tabs>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ElMessageBox } from 'element-plus'
import { CopyDocument, Delete, Download, Edit, RefreshRight } from '@element-plus/icons-vue'
import { api, getSettings, type Domain, type Settings, type User } from '../api'
import { copyText, formatBytes, formatDate, formatTime, run } from '../utils'
import StatusTag from '../components/StatusTag.vue'
import QuotaBar from '../components/QuotaBar.vue'
import ProxyTable from '../components/ProxyTable.vue'
import UserTraffic from '../components/UserTraffic.vue'
import InstallPanel from '../components/InstallPanel.vue'

const route = useRoute()
const router = useRouter()
const id = computed(() => route.params.id as string)
const user = ref<User>()
const settings = ref<Settings>()
const loading = ref(false)
const tab = ref((route.query.tab as string) || 'info')
const newDomain = reactive({ kind: 'subdomain', value: '' })
const examples = ref<string[]>([])
const config = ref('')
const configLoading = ref(false)

const narrow = ref(window.innerWidth < 768)
const onResize = () => (narrow.value = window.innerWidth < 768)
onMounted(() => window.addEventListener('resize', onResize))
onBeforeUnmount(() => window.removeEventListener('resize', onResize))
const descCols = computed(() => (narrow.value ? 1 : 3))

const downloadURL = computed(() => {
  const p = new URLSearchParams({ download: '1' })
  if (examples.value.length) p.set('example', examples.value.join(','))
  return `/api/users/${id.value}/frpc.toml?${p}`
})

async function load() {
  loading.value = true
  await run(async () => {
    ;[user.value, settings.value] = await Promise.all([api.get<User>(`/api/users/${id.value}`), getSettings()])
  })
  loading.value = false
}

async function loadConfig() {
  configLoading.value = true
  const p = new URLSearchParams()
  if (examples.value.length) p.set('example', examples.value.join(','))
  await run(async () => {
    config.value = await api.get<string>(`/api/users/${id.value}/frpc.toml?${p}`)
  })
  configLoading.value = false
}

function onTab(name: string | number) {
  router.replace({ query: { ...route.query, tab: String(name), created: undefined } })
  if (name === 'config' && !config.value) loadConfig()
}

function domainHost(d: Domain) {
  return d.kind === 'subdomain' && settings.value?.subdomain_host ? `${d.value}.${settings.value.subdomain_host}` : d.value
}

async function addDomain() {
  const value = newDomain.value.trim()
  if (!value) return
  if (await run(() => api.post(`/api/users/${id.value}/domains`, { kind: newDomain.kind, value }), '已添加')) {
    newDomain.value = ''
    load()
  }
}

async function removeDomain(d: Domain) {
  const ok = await ElMessageBox.confirm(`删除 ${domainHost(d)}？使用该域名的 http 代理将无法再注册。`, '删除域名', {
    type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消',
  }).catch(() => false)
  if (ok && (await run(() => api.del(`/api/users/${id.value}/domains/${d.id}`), '已删除'))) load()
}

async function setStatus(act: 'enable' | 'disable') {
  if (act === 'disable') {
    const ok = await ElMessageBox.confirm('禁用后该用户的客户端会在 1 分钟内断开，且无法再连接。', '禁用用户', {
      type: 'warning', confirmButtonText: '禁用', cancelButtonText: '取消',
    }).catch(() => false)
    if (!ok) return
  }
  if (await run(() => api.post(`/api/users/${id.value}/${act}`), act === 'disable' ? '已禁用' : '已启用')) load()
}

async function remove() {
  const name = user.value!.username
  const ok = await ElMessageBox.prompt(`删除后无法恢复，该用户的代理、域名与流量记录都会被清除。请输入用户名 ${name} 确认。`, '删除用户', {
    type: 'error', confirmButtonText: '删除', cancelButtonText: '取消',
    inputValidator: (v) => v === name || '用户名不匹配',
  }).catch(() => false)
  if (ok && (await run(() => api.del(`/api/users/${id.value}`), '已删除'))) router.replace('/users')
}

async function resetToken() {
  const ok = await ElMessageBox.confirm('旧配置将立即失效，已连接的客户端会被断开。需要把新配置重新发给对方。', '重置 token', {
    type: 'warning', confirmButtonText: '重置', cancelButtonText: '取消',
  }).catch(() => false)
  if (ok && (await run(() => api.post(`/api/users/${id.value}/reset-token`), 'token 已重置，请重新发送配置'))) loadConfig()
}

async function copyConfig() {
  await run(() => copyText(config.value), '已复制到剪贴板')
}

watch(id, () => {
  config.value = ''
  load()
  if (tab.value === 'config') loadConfig()
})

onMounted(() => {
  load()
  if (tab.value === 'config') loadConfig()
})
</script>

<style scoped>
h2 {
  display: flex;
  align-items: center;
  gap: 8px;
}
.actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
.actions .el-button {
  margin: 0;
}
.tag {
  margin-right: 4px;
}
.gap {
  margin-bottom: 12px;
}
.label {
  align-self: center;
  font-size: 14px;
}
.sub {
  margin: 20px 0 8px;
  font-size: 15px;
}
.platforms {
  margin-bottom: 12px;
}
</style>
