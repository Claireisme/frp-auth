<template>
  <el-container class="layout">
    <el-aside v-if="!mobile" width="210px" class="aside">
      <div class="brand">frp-auth</div>
      <NavMenu @navigate="drawer = false" />
    </el-aside>
    <el-drawer v-else v-model="drawer" direction="ltr" size="220px" :with-header="false">
      <div class="brand">frp-auth</div>
      <NavMenu @navigate="drawer = false" />
    </el-drawer>
    <el-container>
      <el-header class="header">
        <div class="header-left">
          <el-button v-if="mobile" text :icon="Menu" aria-label="菜单" @click="drawer = true" />
          <span class="title">{{ $route.meta.title }}</span>
        </div>
        <div class="header-right">
          <el-button text :icon="isDark ? Sunny : Moon" :aria-label="isDark ? '浅色模式' : '深色模式'" @click="toggleTheme" />
          <el-dropdown trigger="click" @command="onCommand">
            <el-button text>
              <el-icon><User /></el-icon>
              <span class="admin-name">{{ session.admin?.username }}</span>
            </el-button>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item command="settings">修改密码</el-dropdown-item>
                <el-dropdown-item command="logout" divided>退出登录</el-dropdown-item>
              </el-dropdown-menu>
            </template>
          </el-dropdown>
        </div>
      </el-header>
      <el-main class="main">
        <router-view />
      </el-main>
    </el-container>
  </el-container>
</template>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { Menu, Moon, Sunny, User } from '@element-plus/icons-vue'
import { api, session } from '../api'
import { isDark, toggleTheme } from '../theme'
import NavMenu from './NavMenu.vue'

const router = useRouter()
const drawer = ref(false)
const mobile = ref(false)
const mq = window.matchMedia('(max-width: 768px)')
const sync = () => (mobile.value = mq.matches)
onMounted(() => {
  sync()
  mq.addEventListener('change', sync)
})
onBeforeUnmount(() => mq.removeEventListener('change', sync))

async function onCommand(cmd: string) {
  if (cmd === 'settings') router.push('/settings')
  if (cmd === 'logout') {
    await api.post('/api/auth/logout').catch(() => {})
    session.admin = null
    router.replace('/login')
  }
}
</script>

<style scoped>
.layout {
  height: 100%;
}
.aside {
  border-right: 1px solid var(--el-border-color-light);
  background: var(--el-bg-color);
}
.brand {
  height: 56px;
  display: flex;
  align-items: center;
  padding: 0 20px;
  font-weight: 700;
  font-size: 18px;
  letter-spacing: 0.5px;
}
.header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  height: 56px;
  border-bottom: 1px solid var(--el-border-color-light);
  background: var(--el-bg-color);
  padding: 0 12px 0 16px;
}
.header-left,
.header-right {
  display: flex;
  align-items: center;
  gap: 4px;
}
.title {
  font-size: 16px;
  font-weight: 600;
}
.admin-name {
  margin-left: 4px;
}
.main {
  padding: var(--app-gap);
}
</style>
