<template>
  <el-tag v-if="user.status === 'disabled'" type="info" size="small">已禁用</el-tag>
  <el-tag v-else-if="user.expired" type="warning" size="small">已过期</el-tag>
  <el-tag v-else type="success" size="small">正常</el-tag>
</template>

<script setup lang="ts">
defineProps<{ user: { status: string; expired: boolean } }>()
</script>
