<template>
  <div class="auth-page">
    <el-card class="auth-card" shadow="never">
      <h1>欢迎使用 frp-auth</h1>
      <p class="muted">首次使用，请创建管理员账号。设置码打印在服务启动日志中（如 <span class="mono">journalctl -u frp-auth</span>），24 小时内有效。</p>
      <el-form ref="formRef" :model="form" :rules="rules" label-position="top" @submit.prevent="submit">
        <el-form-item label="设置码" prop="code">
          <el-input v-model="form.code" maxlength="8" placeholder="8 位设置码" autocomplete="off" class="mono" />
        </el-form-item>
        <el-form-item label="管理员用户名" prop="username">
          <el-input v-model="form.username" autocomplete="username" />
        </el-form-item>
        <el-form-item label="密码" prop="password">
          <el-input v-model="form.password" type="password" show-password autocomplete="new-password" placeholder="至少 8 位" />
        </el-form-item>
        <el-form-item label="确认密码" prop="confirm">
          <el-input v-model="form.confirm" type="password" show-password autocomplete="new-password" />
        </el-form-item>
        <el-button type="primary" native-type="submit" :loading="loading" style="width: 100%">创建并登录</el-button>
      </el-form>
    </el-card>
  </div>
</template>

<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import type { FormInstance, FormRules } from 'element-plus'
import { api, session } from '../api'
import { run } from '../utils'

const router = useRouter()
const formRef = ref<FormInstance>()
const loading = ref(false)
const form = reactive({ code: '', username: 'admin', password: '', confirm: '' })
const rules: FormRules = {
  code: [{ required: true, message: '请输入设置码' }],
  username: [{ required: true, message: '请输入用户名' }],
  password: [{ required: true, min: 8, message: '密码至少 8 位' }],
  confirm: [
    {
      validator: (_r, v, cb) => (v === form.password ? cb() : cb(new Error('两次输入的密码不一致'))),
    },
  ],
}

async function submit() {
  if (!(await formRef.value?.validate().catch(() => false))) return
  loading.value = true
  await run(async () => {
    session.admin = await api.post('/api/setup', { code: form.code, username: form.username, password: form.password })
    session.needsSetup = false
    router.replace('/')
  }, '管理员已创建')
  loading.value = false
}
</script>
