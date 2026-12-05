<template>
  <div class="quota">
    <template v-if="quota > 0">
      <el-progress :percentage="pct" :status="pct >= 100 ? 'exception' : pct >= 80 ? 'warning' : undefined" :show-text="false" :stroke-width="6" />
      <span class="muted">{{ formatBytes(used) }} / {{ formatBytes(quota) }}</span>
    </template>
    <span v-else class="muted">{{ formatBytes(used) }} / 不限</span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { formatBytes } from '../utils'

const props = defineProps<{ used: number; quota: number }>()
const pct = computed(() => Math.min(100, Math.round((props.used / props.quota) * 100)))
</script>

<style scoped>
.quota {
  min-width: 120px;
}
</style>
