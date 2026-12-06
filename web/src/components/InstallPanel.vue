<template>
  <div>
    <p class="muted">
      生成一条只能用一次、24 小时内有效的安装链接，发给家人照着做即可：自动下载 frpc {{ link?.frpc_version || '' }}、写入配置（含上面勾选的示例）并设为开机自启。
      链接里不含 token。
    </p>
    <div class="toolbar">
      <el-radio-group v-model="platform" @change="link = undefined">
        <el-radio-button value="linux">Linux / 树莓派</el-radio-button>
        <el-radio-button value="darwin">macOS</el-radio-button>
        <el-radio-button value="windows">Windows</el-radio-button>
        <el-radio-button value="docker">NAS（Docker）</el-radio-button>
      </el-radio-group>
      <el-button type="primary" :loading="busy" @click="create">{{ link ? '重新生成' : '生成安装链接' }}</el-button>
    </div>

    <template v-if="link">
      <el-alert type="success" :closable="false" show-icon class="gap"
        :title="`已生成，${formatTime(link.expire_at)} 前有效，只能使用一次。用过或过期后请重新生成。`" />
      <template v-if="link.platform === 'windows'">
        <p>把下面的链接发给对方：用浏览器打开会下载安装包，解压后双击 <span class="mono">install.bat</span>，允许管理员权限即可。</p>
        <div class="cmd-row">
          <code class="cmd">{{ url }}</code>
          <el-button :icon="CopyDocument" @click="copy(url)">复制</el-button>
        </div>
        <p v-if="link.pin" class="muted">
          本服务器使用自签证书，浏览器会提示“不安全”：请对方核对证书 SHA-256 指纹是
          <span class="mono">{{ link.fingerprint }}</span> 后选择继续访问。安装包下载 frpc 时会自动校验这张证书。
        </p>
        <p class="muted">部分杀毒软件会误报 frpc，如被拦截需要允许后重新运行 install.bat。</p>
      </template>
      <template v-else>
        <p v-if="link.platform === 'docker'">在 NAS 的 SSH 终端里，进入想存放配置的目录，运行：</p>
        <p v-else>让对方打开「终端」，粘贴下面这条命令并回车（会提示输入本机密码）：</p>
        <div class="cmd-row">
          <code class="cmd">{{ command }}</code>
          <el-button :icon="CopyDocument" @click="copy(command)">复制</el-button>
        </div>
        <p class="muted">直接在浏览器或聊天软件里点开链接不会把它用掉，只有在终端里运行才会。</p>
      </template>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { CopyDocument } from '@element-plus/icons-vue'
import { api, type InstallLink } from '../api'
import { copyText, formatTime, run } from '../utils'

const props = defineProps<{ userId: number; examples: string[] }>()
const platform = ref<InstallLink['platform']>('linux')
const link = ref<InstallLink>()
const busy = ref(false)

const url = computed(() => (link.value ? `${location.origin}${link.value.path}` : ''))
const command = computed(() => {
  const l = link.value
  if (!l) return ''
  // IP 模式：自签证书，用 -k 跳过 CA 校验，同时用公钥指纹确认连到的是本服务器
  const curl = l.pin ? `curl -fsSLk --pinnedpubkey '${l.pin}'` : 'curl -fsSL'
  if (l.platform === 'docker') {
    return `mkdir -p frpc && ${curl} '${url.value}' -o frpc/frpc.toml && chmod 600 frpc/frpc.toml && ` +
      `docker run -d --name frpc --restart unless-stopped --network host -v "$PWD/frpc/frpc.toml:/etc/frp/frpc.toml:ro" ` +
      `${l.docker_image}:v${l.frpc_version} -c /etc/frp/frpc.toml`
  }
  return `${curl} '${url.value}' | sh`
})

async function create() {
  busy.value = true
  await run(async () => {
    link.value = await api.post<InstallLink>(`/api/users/${props.userId}/install-links`, {
      platform: platform.value,
      examples: props.examples,
    })
  })
  busy.value = false
}

const copy = (t: string) => run(() => copyText(t), '已复制')
</script>

<style scoped>
.gap {
  margin-bottom: 12px;
}
.cmd-row {
  display: flex;
  gap: 8px;
  align-items: center;
}
.cmd-row .cmd {
  flex: 1;
  min-width: 0;
}
</style>
