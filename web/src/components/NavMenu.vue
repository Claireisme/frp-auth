<template>
  <el-menu :default-active="active" router class="nav" @select="$emit('navigate')">
    <el-menu-item index="/"><el-icon><DataBoard /></el-icon>概览</el-menu-item>
    <el-menu-item index="/users"><el-icon><UserFilled /></el-icon>用户</el-menu-item>
    <el-menu-item index="/proxies"><el-icon><Connection /></el-icon>代理</el-menu-item>
    <el-menu-item index="/logs"><el-icon><Document /></el-icon>审计日志</el-menu-item>
    <el-menu-item index="/settings"><el-icon><Setting /></el-icon>设置</el-menu-item>
  </el-menu>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { Connection, DataBoard, Document, Setting, UserFilled } from '@element-plus/icons-vue'

defineEmits<{ navigate: [] }>()
const route = useRoute()
const active = computed(() => (route.path.startsWith('/users') ? '/users' : route.path))
</script>

<style scoped>
.nav {
  border-right: none;
}
</style>
