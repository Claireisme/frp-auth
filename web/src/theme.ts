import { ref } from 'vue'

// 浅色 / 深色主题：默认跟随系统，用户切换后记住选择
export const isDark = ref(false)

export function initTheme() {
  const saved = localStorage.getItem('frp-auth-theme')
  isDark.value = saved ? saved === 'dark' : window.matchMedia('(prefers-color-scheme: dark)').matches
  apply()
}

export function toggleTheme() {
  isDark.value = !isDark.value
  localStorage.setItem('frp-auth-theme', isDark.value ? 'dark' : 'light')
  apply()
}

function apply() {
  document.documentElement.classList.toggle('dark', isDark.value)
}
