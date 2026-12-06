<template>
  <div class="form-narrow">
    <div class="page-header"><h2>设置</h2></div>

    <el-alert v-if="force" type="warning" show-icon :closable="false" class="gap"
      title="请先修改初始密码" description="当前密码是通过命令行重置的临时密码，修改后才能继续使用管理面板。" />

    <el-card shadow="never" class="gap">
      <template #header>修改密码</template>
      <el-form ref="formRef" :model="form" :rules="rules" label-width="100px" @submit.prevent="submit">
        <el-form-item label="当前密码" prop="old_password">
          <el-input v-model="form.old_password" type="password" show-password autocomplete="current-password" />
        </el-form-item>
        <el-form-item label="新密码" prop="new_password">
          <el-input v-model="form.new_password" type="password" show-password autocomplete="new-password" placeholder="至少 8 位" />
        </el-form-item>
        <el-form-item label="确认新密码" prop="confirm">
          <el-input v-model="form.confirm" type="password" show-password autocomplete="new-password" />
        </el-form-item>
        <el-form-item>
          <el-button type="primary" native-type="submit" :loading="saving">修改密码</el-button>
          <span class="muted inline">修改后，其他浏览器上的登录会全部失效。</span>
        </el-form-item>
      </el-form>
    </el-card>

    <el-card v-if="!force && settings" shadow="never">
      <template #header>服务器设置（只读，修改请编辑 frp-auth.toml 后重启）</template>
      <el-descriptions :column="1" border>
        <el-descriptions-item label="公网地址"><span class="mono">{{ settings.public_addr }}:{{ settings.bind_port }}</span></el-descriptions-item>
        <el-descriptions-item label="子域名后缀">
          <span v-if="settings.http_proxies" class="mono">{{ settings.subdomain_host || '未配置' }}</span>
          <span v-else>IP 模式：没有域名，只提供 tcp / udp 等端口类代理</span>
        </el-descriptions-item>
        <el-descriptions-item v-if="settings.fingerprint" label="面板证书指纹">
          <span class="mono fp">{{ settings.fingerprint }}</span>
          <div class="muted">自签证书（SHA-256）。浏览器提示不安全时，核对与此一致即可继续访问。</div>
        </el-descriptions-item>
        <el-descriptions-item label="可分配端口"><span class="mono">{{ settings.allow_ports }}</span>（每用户默认 {{ settings.default_port_block }} 个）</el-descriptions-item>
        <el-descriptions-item label="frpc 连接 TLS">{{ settings.tls ? '开启' : '关闭' }}</el-descriptions-item>
        <el-descriptions-item label="时区">{{ settings.timezone }}</el-descriptions-item>
        <el-descriptions-item label="frp-auth 版本"><span class="mono">{{ settings.version }}</span></el-descriptions-item>
        <el-descriptions-item label="已测试的 frp 版本"><span class="mono">{{ settings.frp_tested.join(', ') }}</span></el-descriptions-item>
      </el-descriptions>
    </el-card>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import type { FormInstance, FormRules } from 'element-plus'
import { api, getSettings, session, type Settings } from '../api'
import { run } from '../utils'

const route = useRoute()
const router = useRouter()
const force = computed(() => !!session.admin?.must_change_password)
const formRef = ref<FormInstance>()
const saving = ref(false)
const settings = ref<Settings>()
const form = reactive({ old_password: '', new_password: '', confirm: '' })
const rules: FormRules = {
  old_password: [{ required: true, message: '请输入当前密码' }],
  new_password: [
    { required: true, min: 8, message: '新密码至少 8 位' },
    { validator: (_r, v, cb) => (v && v === form.old_password ? cb(new Error('新密码不能与当前密码相同')) : cb()) },
  ],
  confirm: [{ validator: (_r, v, cb) => (v === form.new_password ? cb() : cb(new Error('两次输入的密码不一致'))) }],
}

async function loadSettings() {
  if (!force.value && !settings.value) settings.value = await getSettings().catch(() => undefined)
}

async function submit() {
  if (!(await formRef.value?.validate().catch(() => false))) return
  saving.value = true
  const wasForced = force.value
  const ok = await run(async () => {
    session.admin = await api.put('/api/auth/password', { old_password: form.old_password, new_password: form.new_password })
  }, '密码已修改')
  saving.value = false
  if (!ok) return
  formRef.value?.resetFields()
  if (wasForced || route.query.force) router.replace('/')
}

watch(force, loadSettings)
onMounted(loadSettings)
</script>

<style scoped>
.fp {
  word-break: break-all;
}
.gap {
  margin-bottom: var(--app-gap);
}
.inline {
  margin-left: 12px;
}
</style>
