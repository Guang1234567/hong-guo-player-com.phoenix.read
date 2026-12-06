<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount } from 'vue'
import NavBar from '@/components/NavBar.vue'
import { api, formatBytes, type ServerStatus } from '@/api/client'
import { initRuntimeStatus } from '@/stores/runtime'
import { RefreshCw, Trash2, X, CheckCircle2, AlertTriangle } from 'lucide-vue-next'

const settingsOpen = ref(false)

function onGlobalKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && settingsOpen.value) {
    settingsOpen.value = false
  }
}

onMounted(() => {
  window.addEventListener('keydown', onGlobalKeydown)
  // 启动时探测一次 ffmpeg 可用性，结果全局缓存
  initRuntimeStatus()
})
onBeforeUnmount(() => window.removeEventListener('keydown', onGlobalKeydown))
const status = ref<ServerStatus | null>(null)
const statusLoading = ref(false)
const actionMsg = ref('')
const actionErr = ref(false)
const actionBusy = ref(false)
const signerUrlInput = ref('')
const signerTokenInput = ref('')

async function openSettings() {
  settingsOpen.value = true
  actionMsg.value = ''
  actionErr.value = false
  await loadStatus()
}

async function loadStatus() {
  statusLoading.value = true
  try {
    status.value = await api.status()
    signerUrlInput.value = status.value.signer_url || ''
  } catch (e: any) {
    actionErr.value = true
    actionMsg.value = e?.message || '无法获取服务状态'
  } finally {
    statusLoading.value = false
  }
}

async function handleSaveSigner() {
  actionBusy.value = true
  actionMsg.value = ''
  actionErr.value = false
  try {
    const res = await api.updateSigner(signerUrlInput.value.trim(), signerTokenInput.value.trim())
    actionMsg.value = res.message || '签名设置已更新'
    await loadStatus()
  } catch (e: any) {
    actionErr.value = true
    actionMsg.value = e?.message || '保存签名设置失败'
  } finally {
    actionBusy.value = false
  }
}

async function handleResetDevice() {
  actionBusy.value = true
  actionMsg.value = ''
  actionErr.value = false
  try {
    const res = await api.resetDevice()
    actionMsg.value = res.message || '匿名设备已重置'
    await loadStatus()
  } catch (e: any) {
    actionErr.value = true
    actionMsg.value = e?.message || '重置失败'
  } finally {
    actionBusy.value = false
  }
}

async function handleClearCache() {
  actionBusy.value = true
  actionMsg.value = ''
  actionErr.value = false
  try {
    await api.clearCache()
    actionMsg.value = '已清空服务端视频解密缓存'
    await loadStatus()
  } catch (e: any) {
    actionErr.value = true
    actionMsg.value = e?.message || '清理失败'
  } finally {
    actionBusy.value = false
  }
}
</script>

<template>
  <div class="app-shell">
    <NavBar @open-settings="openSettings" />
    <main class="main-content">
      <RouterView v-slot="{ Component }">
        <KeepAlive :include="['HomeView', 'RankView', 'FilterView', 'NewReleasesView', 'SearchView']">
          <component :is="Component" />
        </KeepAlive>
      </RouterView>
    </main>

    <Teleport to="body">
      <div v-if="settingsOpen" class="modal-backdrop" @click.self="settingsOpen = false">
        <div class="modal-panel" role="dialog" aria-modal="true" aria-labelledby="settings-modal-title">
          <div class="modal-header">
            <h3 id="settings-modal-title">服务状态与设备管理</h3>
            <button class="icon-btn" @click="settingsOpen = false" aria-label="关闭">
              <X :size="18" />
            </button>
          </div>

          <div class="modal-body">
            <div v-if="statusLoading && !status" class="muted-text">正在检查服务状态…</div>
            <div v-else-if="status" class="status-list">
              <div class="status-row">
                <span class="label">访问模式</span>
                <span class="val">纯匿名设备（免登录）</span>
              </div>
              <div class="status-row">
                <span class="label">签名通道</span>
                <span class="val">{{ status.signer_mode === 'remote' ? '外置签名服务 (SignerURL)' : '内置 Go 签名' }}</span>
              </div>
              <div class="status-row">
                <span class="label">媒体解密引擎</span>
                <span class="val">前端直连 CDN 本地解密（0 服务器媒体带宽）</span>
              </div>
              <div class="status-row">
                <span class="label">服务端 FFmpeg 兜底</span>
                <span class="val inline-status">
                  <CheckCircle2 v-if="status.ffmpeg_available" :size="15" class="text-ok" />
                  <AlertTriangle v-else :size="15" class="text-warn" />
                  {{ status.ffmpeg_available ? '可用（仅作不兼容浏览器兜底与合并下载）' : '未安装（前端直连仍可正常播放）' }}
                </span>
              </div>
              <div class="status-row">
                <span class="label">解密缓存占用</span>
                <span class="val">{{ status.cache_files }} 个文件 · {{ formatBytes(status.cache_bytes) }}</span>
              </div>
            </div>

            <div class="signer-box">
              <label class="field-label">外置签名服务（可选，留空使用内置签名）</label>
              <input
                v-model="signerUrlInput"
                type="url"
                class="field-input"
                placeholder="例如 http://127.0.0.1:19830"
              />
              <input
                v-model="signerTokenInput"
                type="password"
                class="field-input"
                placeholder="Signer Token（服务端未设可留空）"
              />
              <button class="btn btn-primary btn-sm" :disabled="actionBusy" @click="handleSaveSigner">
                保存签名配置
              </button>
            </div>

            <div class="modal-actions">
              <button class="btn" :disabled="actionBusy" @click="handleResetDevice">
                <RefreshCw :size="15" />
                重置匿名设备
              </button>
              <button class="btn" :disabled="actionBusy" @click="handleClearCache">
                <Trash2 :size="15" />
                清理视频缓存
              </button>
            </div>

            <p v-if="actionMsg" class="action-msg" :class="{ err: actionErr }">{{ actionMsg }}</p>
            <p class="hint-text">
              如果遇到内置签名无法获取播放地址或持续限流，可在服务器部署 Docker 镜像
              <code>beilunyang/openhongguo-signer</code> 并在上方填入地址，无需重启即可生效。
            </p>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<style scoped>
.app-shell {
  min-height: 100vh;
  display: flex;
  flex-direction: column;
}

.main-content {
  flex: 1;
}

.modal-backdrop {
  position: fixed;
  inset: 0;
  background: rgba(0, 0, 0, 0.72);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  z-index: 200;
}

.modal-panel {
  width: 100%;
  max-width: 460px;
  background: var(--bg-elevated);
  border: 1px solid var(--border-strong);
  border-radius: var(--radius-lg);
  overflow: hidden;
}

.modal-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 16px 20px;
  border-bottom: 1px solid var(--border);
}

.modal-header h3 {
  margin: 0;
  font-size: 16px;
  font-weight: 600;
}

.icon-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  border-radius: var(--radius-sm);
  color: var(--text-secondary);
}

.icon-btn:hover {
  background: var(--bg-surface);
  color: var(--text);
}

.modal-body {
  padding: 18px 20px 22px;
}

.status-list {
  display: flex;
  flex-direction: column;
  gap: 12px;
  margin-bottom: 18px;
}

.status-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  font-size: 14px;
}

.status-row .label {
  color: var(--text-secondary);
}

.status-row .val {
  color: var(--text);
  text-align: right;
}

.inline-status {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.text-ok {
  color: var(--success);
}

.text-warn {
  color: var(--amber);
}

.signer-box {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 12px;
  margin-bottom: 16px;
  background: var(--bg-surface);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
}

.field-label {
  font-size: 12px;
  color: var(--text-secondary);
}

.field-input {
  width: 100%;
  height: 34px;
  padding: 0 10px;
  border-radius: var(--radius-sm);
  border: 1px solid var(--border);
  background: var(--bg-elevated);
  color: var(--text);
  font-size: 13px;
  outline: none;
}

.field-input:focus {
  border-color: var(--border-strong);
}

.modal-actions {
  display: flex;
  gap: 10px;
  flex-wrap: wrap;
}

.action-msg {
  margin: 14px 0 0;
  font-size: 13px;
  color: var(--success);
}

.action-msg.err {
  color: #f87171;
}

.hint-text {
  margin: 14px 0 0;
  font-size: 12px;
  color: var(--text-muted);
  line-height: 1.6;
}

.muted-text {
  color: var(--text-secondary);
  font-size: 14px;
  margin-bottom: 16px;
}
</style>
