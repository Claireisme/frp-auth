import { ElMessage } from 'element-plus'

const GB = 1024 ** 3

export function formatBytes(n: number): string {
  if (!n) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let i = 0
  let v = n
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`
}

export function bytesToGB(n: number): number {
  return Math.round((n / GB) * 100) / 100
}

export function gbToBytes(gb: number): number {
  return Math.round(gb * GB)
}

export function formatTime(s: string | null | undefined): string {
  if (!s) return '—'
  const d = new Date(s)
  if (isNaN(d.getTime())) return s
  return d.toLocaleString('zh-CN', { hour12: false })
}

export function formatDate(s: string | null | undefined): string {
  if (!s) return '永不过期'
  const d = new Date(s)
  return isNaN(d.getTime()) ? s : d.toLocaleDateString('zh-CN')
}

/** 执行异步操作，失败时弹出错误提示；成功返回 true。 */
export async function run(fn: () => Promise<unknown>, okMsg?: string): Promise<boolean> {
  try {
    await fn()
    if (okMsg) ElMessage.success(okMsg)
    return true
  } catch (e) {
    const err = e as Error & { status?: number }
    // 401 / 强制改密由全局处理，不重复提示
    if (err.status !== 401 && !(err.status === 403 && /初始密码/.test(err.message))) {
      ElMessage.error({ message: err.message || '操作失败', duration: 5000, showClose: true })
    }
    return false
  }
}

export async function copyText(text: string): Promise<void> {
  if (navigator.clipboard && window.isSecureContext) {
    await navigator.clipboard.writeText(text)
    return
  }
  // 非 HTTPS 环境下的兜底
  const ta = document.createElement('textarea')
  ta.value = text
  ta.style.position = 'fixed'
  ta.style.opacity = '0'
  document.body.appendChild(ta)
  ta.select()
  document.execCommand('copy')
  document.body.removeChild(ta)
}

export const actionLabels: Record<string, string> = {
  login_ok: '客户端登录',
  login_reject: '登录被拒',
  proxy_reject: '代理被拒',
  quota_exceeded: '超出配额',
  user_expired: '用户到期',
  install_link_create: '生成安装链接',
  install_link_used: '使用安装链接',
  user_create: '创建用户',
  user_update: '修改用户',
  user_delete: '删除用户',
  user_enable: '启用用户',
  user_disable: '禁用用户',
  token_reset: '重置 token',
  domain_add: '添加域名',
  domain_remove: '删除域名',
  admin_setup: '初始设置',
  admin_login: '管理员登录',
  admin_password: '修改密码',
  admin_password_reset: '重置管理员密码',
}

export function isRejectAction(a: string): boolean {
  return /reject|exceeded/.test(a)
}

export const typeTips: Record<string, string> = {
  tcp: 'TCP 端口映射（SSH、远程桌面等）',
  udp: 'UDP 端口映射（游戏、DNS 等）',
  http: '通过子域名访问的网站（推荐，由 Caddy 统一提供 HTTPS）',
  https: '自带证书的 HTTPS 站点（默认架构下不可用）',
  tcpmux: '基于 HTTP CONNECT 的端口复用',
  stcp: '私密 TCP，访问方也需运行 frpc',
  sudp: '私密 UDP，访问方也需运行 frpc',
  xtcp: 'P2P 直连：流量不经服务器，无法统计、限速或切断',
}
