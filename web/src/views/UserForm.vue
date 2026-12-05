<template>
  <div class="form-narrow">
    <div class="page-header">
      <h2>{{ isEdit ? `编辑用户 ${original?.username ?? ''}` : '新建用户' }}</h2>
    </div>
    <el-card v-loading="loading" shadow="never">
      <el-form ref="formRef" :model="form" :rules="rules" label-width="120px" @submit.prevent="submit">
        <el-form-item v-if="!isEdit" label="用户名" prop="username">
          <el-input v-model="form.username" placeholder="小写字母、数字、- 或 _，如 mom" autocomplete="off" />
          <div class="muted">用作 frpc 的 user，创建后不可修改；代理名会自动加上「用户名.」前缀。</div>
        </el-form-item>
        <el-form-item label="显示名" prop="display_name">
          <el-input v-model="form.display_name" placeholder="如：妈妈" maxlength="64" />
        </el-form-item>
        <el-form-item label="端口段">
          <div class="row">
            <el-input-number v-model="form.port_min" :min="0" :max="65535" :controls="false" placeholder="起" />
            <span>—</span>
            <el-input-number v-model="form.port_max" :min="0" :max="65535" :controls="false" placeholder="止" />
          </div>
          <div class="muted">
            {{ isEdit ? '留空则保持不变。' : `留空则自动分配 ${settings?.default_port_block ?? ''} 个连续端口。` }}
            服务器允许范围：<span class="mono">{{ settings?.allow_ports }}</span>
          </div>
        </el-form-item>
        <el-form-item label="代理数上限" prop="max_proxies">
          <el-input-number v-model="form.max_proxies" :min="0" :max="1000" />
          <span class="muted inline">0 表示不限</span>
        </el-form-item>
        <el-form-item label="允许的类型" prop="allowed_types">
          <el-checkbox-group v-model="form.allowed_types">
            <el-tooltip v-for="t in settings?.all_proxy_types ?? []" :key="t" :content="typeTips[t]" placement="top">
              <el-checkbox :value="t">{{ t }}</el-checkbox>
            </el-tooltip>
          </el-checkbox-group>
          <el-alert v-if="form.allowed_types.includes('xtcp')" type="warning" :closable="false" show-icon
            title="xtcp 为 P2P 直连，流量不经服务器：无法统计流量、限速，禁用用户也不会切断已建立的连接。" />
        </el-form-item>
        <el-form-item label="带宽上限">
          <div class="row">
            <el-input-number v-model="form.bw_value" :min="0" :controls="false" placeholder="不限" />
            <el-select v-model="form.bw_unit" style="width: 90px">
              <el-option label="KB/s" value="KB" />
              <el-option label="MB/s" value="MB" />
            </el-select>
          </div>
          <div class="muted">按每个代理分别限速（frp 限制），留空或 0 表示不限。</div>
        </el-form-item>
        <el-form-item label="月流量配额">
          <div class="row">
            <el-input-number v-model="form.quota_gb" :min="0" :precision="2" :controls="false" placeholder="不限" />
            <span>GB</span>
          </div>
          <div class="muted">超出后拒绝新连接与新代理，次月自动恢复。0 表示不限。</div>
        </el-form-item>
        <el-form-item label="到期时间">
          <el-date-picker v-model="form.expire_at" type="datetime" placeholder="永不过期" clearable />
        </el-form-item>
        <el-form-item label="访客 IP 白名单">
          <el-input v-model="form.cidrs" type="textarea" :rows="3" placeholder="每行一个，如 1.2.3.4 或 10.0.0.0/8；留空表示不限制" class="mono" />
          <div class="muted">仅对 tcp / stcp 等可在连接时拦截的类型生效；http 由 Caddy 转发鉴权处理。</div>
        </el-form-item>
        <el-form-item v-if="!isEdit" label="子域名">
          <el-select v-model="form.subdomains" multiple filterable allow-create default-first-option :reserve-keyword="false"
            placeholder="输入后回车，如 mom-nas" style="width: 100%" no-data-text="输入后回车添加">
          </el-select>
          <div class="muted" v-if="settings?.subdomain_host">
            将得到 <span class="mono">{{ (form.subdomains[0] || 'xxx') + '.' + settings.subdomain_host }}</span>；创建后也可在详情页增删。
          </div>
        </el-form-item>
        <el-form-item label="备注">
          <el-input v-model="form.note" type="textarea" :rows="2" maxlength="500" />
        </el-form-item>
        <el-form-item>
          <el-button type="primary" native-type="submit" :loading="saving">{{ isEdit ? '保存' : '创建' }}</el-button>
          <el-button @click="$router.back()">取消</el-button>
        </el-form-item>
      </el-form>
    </el-card>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import type { FormInstance, FormRules } from 'element-plus'
import { api, getSettings, type Settings, type User } from '../api'
import { bytesToGB, gbToBytes, run, typeTips } from '../utils'

const route = useRoute()
const router = useRouter()
const isEdit = computed(() => !!route.params.id)
const formRef = ref<FormInstance>()
const settings = ref<Settings>()
const original = ref<User>()
const loading = ref(false)
const saving = ref(false)

const form = reactive({
  username: '',
  display_name: '',
  port_min: undefined as number | undefined,
  port_max: undefined as number | undefined,
  max_proxies: 5,
  allowed_types: [] as string[],
  bw_value: undefined as number | undefined,
  bw_unit: 'MB',
  quota_gb: undefined as number | undefined,
  expire_at: null as Date | null,
  cidrs: '',
  subdomains: [] as string[],
  note: '',
})

const rules: FormRules = {
  username: [
    { required: true, message: '请输入用户名' },
    { pattern: /^[a-z0-9_-]{2,32}$/, message: '2–32 位小写字母、数字、- 或 _' },
  ],
  allowed_types: [{ type: 'array', required: true, min: 1, message: '至少选择一种类型' }],
}

onMounted(async () => {
  loading.value = true
  await run(async () => {
    settings.value = await getSettings()
    if (!isEdit.value) {
      form.allowed_types = [...settings.value.default_types]
      return
    }
    const u = await api.get<User>(`/api/users/${route.params.id}`)
    original.value = u
    Object.assign(form, {
      display_name: u.display_name,
      port_min: u.port_min,
      port_max: u.port_max,
      max_proxies: u.max_proxies,
      allowed_types: [...u.allowed_types],
      quota_gb: u.monthly_quota_bytes ? bytesToGB(u.monthly_quota_bytes) : undefined,
      expire_at: u.expire_at ? new Date(u.expire_at) : null,
      cidrs: (u.allowed_visitor_cidrs ?? []).join('\n'),
      note: u.note,
    })
    const m = /^(\d+)(KB|MB)$/.exec(u.bandwidth_limit || '')
    if (m) {
      form.bw_value = Number(m[1])
      form.bw_unit = m[2]
    }
  })
  loading.value = false
})

function body() {
  return {
    display_name: form.display_name,
    status: original.value?.status ?? 'active',
    port_min: form.port_min || 0,
    port_max: form.port_max || 0,
    max_proxies: form.max_proxies,
    allowed_types: form.allowed_types,
    bandwidth_limit: form.bw_value ? `${Math.round(form.bw_value)}${form.bw_unit}` : '',
    monthly_quota_bytes: form.quota_gb ? gbToBytes(form.quota_gb) : 0,
    expire_at: form.expire_at ? form.expire_at.toISOString() : null,
    allowed_visitor_cidrs: form.cidrs.split(/[\s,]+/).map((s) => s.trim()).filter(Boolean),
    note: form.note,
  }
}

async function submit() {
  if (!(await formRef.value?.validate().catch(() => false))) return
  if (!!form.port_min !== !!form.port_max) {
    return run(() => Promise.reject(new Error('端口段的起点和终点需同时填写，或同时留空')))
  }
  saving.value = true
  if (isEdit.value) {
    await run(async () => {
      await api.put(`/api/users/${route.params.id}`, body())
      router.push(`/users/${route.params.id}`)
    }, '已保存')
  } else {
    await run(async () => {
      const r = await api.post<{ user: User }>('/api/users', {
        ...body(),
        username: form.username.trim(),
        subdomains: form.subdomains,
      })
      router.push({ path: `/users/${r.user.id}`, query: { tab: 'config', created: '1' } })
    }, '用户已创建')
  }
  saving.value = false
}
</script>

<style scoped>
.row {
  display: flex;
  align-items: center;
  gap: 8px;
}
.inline {
  margin-left: 10px;
}
.el-form-item .muted {
  width: 100%;
  line-height: 1.6;
  margin-top: 4px;
}
.el-alert {
  margin-top: 8px;
}
</style>
