<template>
  <div class="auth-page">
    <el-card class="auth-card" shadow="never">
      <h1>frp-auth</h1>
      <p class="muted">登录管理面板</p>
      <el-form :model="form" label-position="top" @submit.prevent="submit">
        <el-form-item label="用户名">
          <el-input v-model="form.username" autocomplete="username" autofocus />
        </el-form-item>
        <el-form-item label="密码">
          <el-input v-model="form.password" type="password" show-password autocomplete="current-password" />
        </el-form-item>
        <el-button type="primary" native-type="submit" :loading="loading" :disabled="!form.username || !form.password" style="width: 100%">登录</el-button>
      </el-form>
      <p class="muted hint">忘记密码？在服务器上执行 <span class="mono">frpauth admin reset-password</span></p>
    </el-card>
  </div>
</template>

<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, session } from '../api'
import { run } from '../utils'

const router = useRouter()
const route = useRoute()
const loading = ref(false)
const form = reactive({ username: '', password: '' })

async function submit() {
  loading.value = true
  await run(async () => {
    session.admin = await api.post('/api/auth/login', form)
    const redirect = typeof route.query.redirect === 'string' && route.query.redirect.startsWith('/') ? route.query.redirect : '/'
    router.replace(session.admin?.must_change_password ? { path: '/settings', query: { force: '1' } } : redirect)
  })
  loading.value = false
}
</script>

<style scoped>
.hint {
  margin-top: 16px;
  text-align: center;
}
</style>
