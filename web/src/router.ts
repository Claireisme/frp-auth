import { createRouter, createWebHistory } from 'vue-router'
import { api, session, setAuthHandlers, type Admin } from './api'
import MainLayout from './components/MainLayout.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/setup', component: () => import('./views/Setup.vue'), meta: { public: true, title: '初始设置' } },
    { path: '/login', component: () => import('./views/Login.vue'), meta: { public: true, title: '登录' } },
    {
      path: '/',
      component: MainLayout,
      children: [
        { path: '', component: () => import('./views/Overview.vue'), meta: { title: '概览' } },
        { path: 'users', component: () => import('./views/Users.vue'), meta: { title: '用户' } },
        { path: 'users/new', component: () => import('./views/UserForm.vue'), meta: { title: '新建用户' } },
        { path: 'users/:id/edit', component: () => import('./views/UserForm.vue'), meta: { title: '编辑用户' } },
        { path: 'users/:id', component: () => import('./views/UserDetail.vue'), meta: { title: '用户详情' } },
        { path: 'proxies', component: () => import('./views/Proxies.vue'), meta: { title: '代理' } },
        { path: 'logs', component: () => import('./views/Logs.vue'), meta: { title: '审计日志' } },
        { path: 'settings', component: () => import('./views/Settings.vue'), meta: { title: '设置' } },
      ],
    },
    { path: '/:pathMatch(.*)*', redirect: '/' },
  ],
})

setAuthHandlers(
  () => {
    session.admin = null
    const cur = router.currentRoute.value
    if (!cur.meta.public) router.replace({ path: '/login', query: { redirect: cur.fullPath } })
  },
  () => {
    if (session.admin) session.admin.must_change_password = true
    router.replace({ path: '/settings', query: { force: '1' } })
  },
)

// 首次进入时确定状态：未设置 → /setup；未登录 → /login；必须改密 → /settings
router.beforeEach(async (to) => {
  if (!session.loaded) {
    try {
      const st = await api.get<{ needs_setup: boolean }>('/api/setup/status')
      session.needsSetup = st.needs_setup
      if (!st.needs_setup) {
        session.admin = await api.get<Admin>('/api/auth/me').catch(() => null)
      }
    } catch {
      /* 网络错误时按未登录处理 */
    }
    session.loaded = true
  }
  if (session.needsSetup) return to.path === '/setup' ? true : '/setup'
  if (to.path === '/setup') return '/'
  if (to.meta.public) return session.admin && to.path === '/login' ? '/' : true
  if (!session.admin) return { path: '/login', query: to.fullPath !== '/' ? { redirect: to.fullPath } : {} }
  if (session.admin.must_change_password && to.path !== '/settings') return { path: '/settings', query: { force: '1' } }
  return true
})

router.afterEach((to) => {
  document.title = `${(to.meta.title as string) || ''} · frp-auth`
})
