// 与后端 /api 交互的封装。统一响应 { code, msg, data }，code 非 0 视为错误。
import { reactive } from 'vue'

export class ApiError extends Error {
  status: number
  data: unknown
  constructor(msg: string, status: number, data?: unknown) {
    super(msg)
    this.status = status
    this.data = data
  }
}

export interface Admin {
  id: number
  username: string
  must_change_password: boolean
}

// 全局会话状态
export const session = reactive({
  loaded: false,
  needsSetup: false,
  admin: null as Admin | null,
})

type Handler = (err: ApiError) => void
let onUnauthorized: Handler = () => {}
let onMustChange: Handler = () => {}

export function setAuthHandlers(unauth: Handler, mustChange: Handler) {
  onUnauthorized = unauth
  onMustChange = mustChange
}

async function request<T>(method: string, url: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method, credentials: 'same-origin', headers: {} }
  if (body !== undefined) {
    ;(init.headers as Record<string, string>)['Content-Type'] = 'application/json'
    init.body = JSON.stringify(body)
  }
  let res: Response
  try {
    res = await fetch(url, init)
  } catch {
    throw new ApiError('无法连接服务器，请检查网络', 0)
  }
  const ct = res.headers.get('content-type') || ''
  if (!ct.includes('application/json')) {
    const text = await res.text()
    if (!res.ok) throw new ApiError(text || `请求失败（HTTP ${res.status}）`, res.status)
    return text as unknown as T
  }
  const j = await res.json()
  if (res.status === 401 && !url.startsWith('/api/auth/login')) {
    const err = new ApiError(j.msg || '请先登录', 401)
    onUnauthorized(err)
    throw err
  }
  if (res.status === 403 && j.data?.must_change_password) {
    const err = new ApiError(j.msg, 403, j.data)
    onMustChange(err)
    throw err
  }
  if (j.code !== 0) throw new ApiError(j.msg || `请求失败（HTTP ${res.status}）`, res.status, j.data)
  return j.data as T
}

export const api = {
  get: <T>(url: string) => request<T>('GET', url),
  post: <T>(url: string, body?: unknown) => request<T>('POST', url, body ?? {}),
  put: <T>(url: string, body?: unknown) => request<T>('PUT', url, body ?? {}),
  del: <T>(url: string) => request<T>('DELETE', url),
}

// ---- 类型 ----

export interface Domain {
  id: number
  kind: 'subdomain' | 'custom'
  value: string
}

export interface User {
  id: number
  username: string
  display_name: string
  status: 'active' | 'disabled'
  expired: boolean
  over_quota: boolean
  expire_at: string | null
  port_min: number
  port_max: number
  max_proxies: number
  allowed_types: string[]
  bandwidth_limit: string
  monthly_quota_bytes: number
  allowed_visitor_cidrs: string[]
  note: string
  last_login_at: string | null
  last_login_ip: string
  created_at: string
  updated_at: string
  online_proxies: number
  month_traffic_bytes: number
  domains?: Domain[]
}

export interface Proxy {
  id: number
  user_id: number
  username: string
  display_name: string
  name: string
  type: string
  remote_port: number
  subdomain: string
  custom_domains: string
  online: boolean
  last_start_at: string | null
  last_close_at: string | null
  today_traffic_bytes: number
}

export interface AuditLog {
  id: number
  time: string
  actor: string
  user_id: number | null
  username: string
  action: string
  detail: Record<string, unknown>
  ip: string
}

export interface Settings {
  public_addr: string
  bind_port: number
  subdomain_host: string
  allow_ports: string
  default_port_block: number
  tls: boolean
  timezone: string
  version: string
  frp_tested: string[]
  all_proxy_types: string[]
  default_types: string[]
  http_proxies: boolean
  fingerprint: string
}

export interface ServerInfo {
  reachable: boolean
  tested?: boolean
  tested_versions: string[]
  error?: string
  info?: {
    version: string
    bindPort: number
    vhostHTTPPort: number
    clientCounts: number
    curConns: number
    proxyTypeCount: Record<string, number>
  }
}

export interface DailyTraffic {
  date: string
  bytes_in: number
  bytes_out: number
}

export interface Summary {
  users_total: number
  users_active: number
  users_expired: number
  users_disabled: number
  users_overquota: number
  online_users: number
  online_proxies: number
  today_bytes: number
  month_bytes: number
  daily: DailyTraffic[]
  top_users: { id: number; username: string; display_name: string; bytes: number; quota_bytes: number }[]
  timezone: string
}

export interface TrafficRow {
  period: string
  proxy_name?: string
  bytes_in: number
  bytes_out: number
}

export interface InstallLink {
  code: string
  path: string
  platform: 'linux' | 'darwin' | 'windows' | 'docker'
  expire_at: string
  frpc_version: string
  docker_image: string
  // IP 模式：面板自签证书的公钥指纹（curl --pinnedpubkey）与证书 SHA-256 指纹
  pin?: string
  fingerprint?: string
}

export interface Page<T> {
  items: T[]
  total: number
}

// 设置只读、很少变化，缓存一份
let settingsCache: Promise<Settings> | null = null
export function getSettings(): Promise<Settings> {
  if (!settingsCache) settingsCache = api.get<Settings>('/api/settings').catch((e) => {
    settingsCache = null
    throw e
  })
  return settingsCache
}
