<script setup lang="ts">
import { ref, computed, onMounted, onBeforeUnmount, watch, nextTick } from 'vue'
import { useRouter, useRoute } from 'vue-router'
import { Search, Bookmark, SlidersHorizontal, ArrowLeft } from 'lucide-vue-next'
import { api, type Suggestion } from '@/api/client'
import { libraryStore } from '@/stores/history'

const emit = defineEmits<{ (e: 'open-settings'): void }>()

const router = useRouter()
const route = useRoute()

// 桌面应用无系统返回键：非首页显示返回按钮；有历史条目则后退，否则回发现页。
const canGoBack = computed(() => route.path !== '/')

function goBack() {
  const state = router.options.history.state as { back?: string | null }
  if (state.back) {
    router.back()
  } else {
    router.push('/')
  }
}

const query = ref('')
const suggestions = ref<Suggestion[]>([])
const showDropdown = ref(false)
const placeholder = ref('搜索短剧、漫剧、演员…')
const searchBoxRef = ref<HTMLElement | null>(null)

let suggestTimer: ReturnType<typeof setTimeout> | null = null

const navItems = [
  { label: '发现', to: '/' },
  { label: '排行', to: '/rank' },
  { label: '筛选', to: '/filter' },
  { label: '上新', to: '/new' },
]

watch(
  () => route.query.q,
  (val) => {
    if (route.name === 'search' && typeof val === 'string') {
      query.value = val
    }
  },
  { immediate: true },
)

// 流星入场只在首次进入首页播放一次：中央大图标沿弧线缩小、旋转飞回左上角。
const meteor = ref(false)
let meteorTimer: ReturnType<typeof setTimeout> | null = null
let meteorPlayed = false
watch(
  () => route.path,
  (p) => {
    if (p !== '/' || meteorPlayed) return
    meteorPlayed = true
    meteor.value = true
    if (meteorTimer) clearTimeout(meteorTimer)
    meteorTimer = setTimeout(() => {
      meteor.value = false
    }, 4300)
  },
  { immediate: true },
)

onMounted(async () => {
  document.addEventListener('click', handleOutsideClick)
  try {
    const res = await api.searchCues()
    if (res.items?.length) {
      placeholder.value = `搜「${res.items[0]}」或剧名…`
    }
  } catch {
    // non-critical
  }
})

onBeforeUnmount(() => {
  document.removeEventListener('click', handleOutsideClick)
  if (meteorTimer) clearTimeout(meteorTimer)
})

function handleOutsideClick(e: MouseEvent) {
  if (searchBoxRef.value && !searchBoxRef.value.contains(e.target as Node)) {
    showDropdown.value = false
  }
}

function handleInput() {
  if (suggestTimer) clearTimeout(suggestTimer)
  const text = query.value.trim()
  if (!text) {
    suggestions.value = []
    return
  }
  suggestTimer = setTimeout(async () => {
    try {
      const res = await api.suggest(text)
      suggestions.value = (res.items || []).slice(0, 8)
    } catch {
      suggestions.value = []
    }
  }, 220)
}

function submitSearch(term?: string) {
  const kw = (term ?? query.value).trim()
  showDropdown.value = false
  if (!kw) {
    router.push('/search')
    return
  }
  query.value = kw
  libraryStore.addSearchTerm(kw)
  router.push({ path: '/search', query: { q: kw } })
}

// 直达判定：仅 word_type=2（单部剧集，short_play_name/title）直达播放页，
// keyword 即 series_id。其余类别回落搜索列表：
//   1=通用词 common_query / 合集 album；4=分类 short_play_category；
//   演员类 actor_name/short_play_actor 本批未出现。
// 注意：纯数字不能作为直达依据——合集/分类的 keyword 同样是数字。
function pickSuggestion(s: Suggestion) {
  const kw = (s.keyword || '').trim()
  if (s.kind === 2 && /^\d{6,}$/.test(kw)) {
    showDropdown.value = false
    query.value = s.text
    router.push(`/watch/${kw}`)
    return
  }
  // 非剧集回落搜索：keyword 可能是合集/分类 id 或哈希串，不适合当查询，用展示文本检索。
  submitSearch(s.text)
}
</script>

<template>
  <header class="navbar">
    <div class="container nav-inner">
      <button
        v-if="canGoBack"
        type="button"
        class="back-btn"
        title="返回"
        aria-label="返回"
        @click="goBack"
      >
        <ArrowLeft :size="18" />
      </button>
      <RouterLink to="/" class="brand">
        <img
          class="brand-mark"
          :class="{ 'brand-mark--hidden': meteor }"
          src="/appicon.png"
          alt="红果短剧"
        />
        <span class="brand-name">红果短剧</span>
      </RouterLink>

      <nav class="nav-links" aria-label="主导航">
        <RouterLink
          v-for="item in navItems"
          :key="item.to"
          :to="item.to"
          class="nav-link"
          :class="{ active: route.path === item.to }"
        >
          {{ item.label }}
        </RouterLink>
      </nav>

      <div ref="searchBoxRef" class="search-wrap">
        <form class="search-form" @submit.prevent="submitSearch()">
          <Search :size="15" class="search-icon" />
          <input
            v-model="query"
            type="search"
            class="search-input"
            :placeholder="placeholder"
            @focus="showDropdown = true"
            @input="handleInput"
          />
        </form>

        <div v-if="showDropdown && (suggestions.length || (!query.trim() && libraryStore.searchHistory.length))" class="suggest-menu">
          <template v-if="query.trim() && suggestions.length">
            <button
              v-for="(s, idx) in suggestions"
              :key="idx"
              type="button"
              class="suggest-item"
              @click="pickSuggestion(s)"
            >
              <Search :size="13" class="muted-icon" />
              <span>{{ s.text }}</span>
            </button>
          </template>
          <template v-else-if="!query.trim() && libraryStore.searchHistory.length">
            <div class="suggest-head">
              <span>最近搜索</span>
              <button type="button" class="link-btn" @click="libraryStore.clearSearchHistory()">清空</button>
            </div>
            <button
              v-for="term in libraryStore.searchHistory.slice(0, 6)"
              :key="term"
              type="button"
              class="suggest-item"
              @click="submitSearch(term)"
            >
              <Search :size="13" class="muted-icon" />
              <span>{{ term }}</span>
            </button>
          </template>
        </div>
      </div>

      <div class="nav-actions">
        <RouterLink to="/library" class="action-btn" :class="{ active: route.path === '/library' }" title="追剧与历史">
          <Bookmark :size="17" />
          <span class="action-label">片单</span>
        </RouterLink>
        <button type="button" class="action-btn" title="服务状态与设备管理" @click="emit('open-settings')">
          <SlidersHorizontal :size="17" />
          <span class="action-label">状态</span>
        </button>
      </div>
    </div>

    <nav class="mobile-subnav container">
      <RouterLink
        v-for="item in navItems"
        :key="item.to"
        :to="item.to"
        class="mobile-link"
        :class="{ active: route.path === item.to }"
      >
        {{ item.label }}
      </RouterLink>
    </nav>
  </header>

  <img v-if="meteor" class="meteor-icon" src="/appicon.png" alt="" />
</template>

<style scoped>
.navbar {
  position: sticky;
  top: 0;
  z-index: 100;
  background: rgba(12, 13, 16, 0.92);
  backdrop-filter: blur(12px);
  border-bottom: 1px solid var(--border);
}

.nav-inner {
  height: var(--header-height);
  display: flex;
  align-items: center;
  gap: 20px;
}

.back-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 36px;
  height: 36px;
  border-radius: var(--radius-sm);
  color: var(--text-secondary);
  flex-shrink: 0;
  transition: color 0.15s, background-color 0.15s;
}

.back-btn:hover {
  color: var(--text);
  background: var(--bg-surface);
}

.brand {
  display: inline-flex;
  align-items: center;
  gap: 9px;
  font-weight: 700;
  font-size: 16px;
  letter-spacing: -0.01em;
  flex-shrink: 0;
  perspective: 420px;
}

.brand-mark {
  width: 32px;
  height: 32px;
  border-radius: 8px;
  object-fit: cover;
  transform-style: preserve-3d;
  transition: transform 0.25s cubic-bezier(0.34, 1.56, 0.64, 1), box-shadow 0.25s ease, opacity 0.2s ease;
}

.brand-mark--hidden {
  opacity: 0;
}

.brand:hover .brand-mark {
  transform: scale(1.12);
  animation: brand-coin-spin 0.8s cubic-bezier(0.4, 0, 0.2, 1);
  box-shadow:
    0 0 22px rgba(255, 100, 66, 0.8),
    0 0 44px rgba(255, 130, 86, 0.5);
}

@keyframes brand-coin-spin {
  0% {
    transform: rotateY(0deg) rotateX(0deg) scale(1.12);
  }
  25% {
    transform: rotateY(90deg) rotateX(10deg) scale(1.12);
  }
  50% {
    transform: rotateY(180deg) rotateX(0deg) scale(1.12);
  }
  75% {
    transform: rotateY(270deg) rotateX(-10deg) scale(1.12);
  }
  100% {
    transform: rotateY(360deg) rotateX(0deg) scale(1.12);
  }
}

.meteor-icon {
  position: fixed;
  left: 50%;
  top: 50%;
  width: 240px;
  height: 240px;
  z-index: 2000;
  pointer-events: none;
  transform-style: preserve-3d;
  filter: drop-shadow(0 0 18px rgba(255, 120, 80, 0.55));
  animation:
    meteor-idle 3s ease-in-out infinite,
    meteor-fly 1.3s cubic-bezier(0.5, 0, 0.3, 1) 3s forwards;
}

@keyframes meteor-idle {
  0% {
    transform: translate(-50%, -50%) perspective(600px) rotateY(0deg) rotateX(0deg) scale(1);
  }
  50% {
    transform: translate(-50%, -50%) perspective(600px) rotateY(180deg) rotateX(8deg) scale(1);
  }
  100% {
    transform: translate(-50%, -50%) perspective(600px) rotateY(360deg) rotateX(0deg) scale(1);
  }
}

@keyframes meteor-fly {
  0% {
    left: 50%;
    top: 50%;
    transform: translate(-50%, -50%) scale(1) rotate(0deg);
    opacity: 1;
    animation-timing-function: ease-in-out;
  }
  5% {
    left: 53.5%;
    top: 46.5%;
    transform: translate(-50%, -50%) scale(0.92) rotate(20deg);
    animation-timing-function: ease-in-out;
  }
  10% {
    left: 57%;
    top: 43%;
    transform: translate(-50%, -50%) scale(0.84) rotate(40deg);
    animation-timing-function: ease-in-out;
  }
  15% {
    left: 60%;
    top: 39%;
    transform: translate(-50%, -50%) scale(0.77) rotate(63deg);
    animation-timing-function: ease-in-out;
  }
  20% {
    left: 63%;
    top: 35%;
    transform: translate(-50%, -50%) scale(0.7) rotate(85deg);
    animation-timing-function: ease-in-out;
  }
  25% {
    left: 64.5%;
    top: 31.5%;
    transform: translate(-50%, -50%) scale(0.64) rotate(108deg);
    animation-timing-function: ease-in-out;
  }
  30% {
    left: 66%;
    top: 28%;
    transform: translate(-50%, -50%) scale(0.58) rotate(130deg);
    animation-timing-function: ease-in-out;
  }
  35% {
    left: 65%;
    top: 25%;
    transform: translate(-50%, -50%) scale(0.53) rotate(153deg);
    animation-timing-function: ease-in-out;
  }
  40% {
    left: 64%;
    top: 22%;
    transform: translate(-50%, -50%) scale(0.48) rotate(175deg);
    animation-timing-function: ease-in-out;
  }
  45% {
    left: 60.5%;
    top: 19.5%;
    transform: translate(-50%, -50%) scale(0.44) rotate(198deg);
    animation-timing-function: ease-in-out;
  }
  50% {
    left: 57%;
    top: 17%;
    transform: translate(-50%, -50%) scale(0.4) rotate(220deg);
    animation-timing-function: ease-in-out;
  }
  55% {
    left: 52%;
    top: 15.5%;
    transform: translate(-50%, -50%) scale(0.37) rotate(240deg);
    animation-timing-function: ease-in-out;
  }
  60% {
    left: 47%;
    top: 14%;
    transform: translate(-50%, -50%) scale(0.33) rotate(260deg);
    animation-timing-function: ease-in-out;
  }
  65% {
    left: 41.5%;
    top: 13%;
    transform: translate(-50%, -50%) scale(0.3) rotate(278deg);
    animation-timing-function: ease-in-out;
  }
  70% {
    left: 36%;
    top: 12%;
    transform: translate(-50%, -50%) scale(0.27) rotate(295deg);
    animation-timing-function: ease-in-out;
  }
  75% {
    left: 30.5%;
    top: 12.5%;
    transform: translate(-50%, -50%) scale(0.24) rotate(310deg);
    animation-timing-function: ease-in-out;
  }
  80% {
    left: 25%;
    top: 13%;
    transform: translate(-50%, -50%) scale(0.21) rotate(325deg);
    animation-timing-function: ease-in-out;
  }
  85% {
    left: 20.5%;
    top: 16.5%;
    transform: translate(-50%, -50%) scale(0.19) rotate(335deg);
    animation-timing-function: ease-in-out;
  }
  90% {
    left: 16%;
    top: 20%;
    transform: translate(-50%, -50%) scale(0.16) rotate(345deg);
    animation-timing-function: ease-in-out;
  }
  95% {
    left: 12%;
    top: 24%;
    transform: translate(-50%, -50%) scale(0.15) rotate(352deg);
    animation-timing-function: ease-in-out;
  }
  100% {
    left: 36px;
    top: 30px;
    transform: translate(-50%, -50%) scale(0.133) rotate(360deg);
    opacity: 1;
  }
}

.nav-links {
  display: flex;
  align-items: center;
  gap: 4px;
}

.nav-link {
  padding: 6px 12px;
  border-radius: var(--radius-sm);
  font-size: 14px;
  color: var(--text-secondary);
  transition: color 0.15s, background-color 0.15s;
}

.nav-link:hover {
  color: var(--text);
  background: var(--bg-surface);
}

.nav-link.active {
  color: var(--text);
  font-weight: 600;
  background: var(--bg-surface);
}

.search-wrap {
  position: relative;
  flex: 1;
  max-width: 380px;
  margin-left: auto;
}

.search-form {
  display: flex;
  align-items: center;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: 999px;
  padding: 0 12px;
  height: 36px;
  transition: border-color 0.15s;
}

.search-form:focus-within {
  border-color: var(--border-strong);
  background: var(--bg-surface);
}

.search-icon {
  color: var(--text-muted);
  flex-shrink: 0;
}

.search-input {
  width: 100%;
  border: none;
  outline: none;
  background: transparent;
  padding: 0 8px;
  font-size: 13px;
  color: var(--text);
}

.search-input::placeholder {
  color: var(--text-muted);
}

.suggest-menu {
  position: absolute;
  top: calc(100% + 6px);
  left: 0;
  right: 0;
  background: var(--bg-elevated);
  border: 1px solid var(--border-strong);
  border-radius: var(--radius-md);
  padding: 6px;
  box-shadow: 0 12px 28px rgba(0, 0, 0, 0.5);
  z-index: 120;
}

.suggest-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 4px 8px 6px;
  font-size: 12px;
  color: var(--text-muted);
}

.link-btn {
  font-size: 12px;
  color: var(--text-secondary);
}

.link-btn:hover {
  color: var(--text);
}

.suggest-item {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 10px;
  border-radius: var(--radius-sm);
  font-size: 13px;
  text-align: left;
  color: var(--text);
}

.suggest-item:hover {
  background: var(--bg-surface);
}

.muted-icon {
  color: var(--text-muted);
  flex-shrink: 0;
}

.nav-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.action-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 7px 11px;
  border-radius: var(--radius-sm);
  font-size: 13px;
  color: var(--text-secondary);
  transition: color 0.15s, background-color 0.15s;
}

.action-btn:hover,
.action-btn.active {
  color: var(--text);
  background: var(--bg-surface);
}

.mobile-subnav {
  display: none;
}

@media (max-width: 780px) {
  .nav-inner {
    gap: 10px;
  }
  .nav-links {
    display: none;
  }
  .brand-name,
  .action-label {
    display: none;
  }
  .mobile-subnav {
    display: flex;
    align-items: center;
    gap: 6px;
    padding-bottom: 10px;
    overflow-x: auto;
  }
  .mobile-link {
    padding: 4px 12px;
    border-radius: 999px;
    font-size: 13px;
    color: var(--text-secondary);
    white-space: nowrap;
  }
  .mobile-link.active {
    background: var(--bg-surface);
    color: var(--text);
    font-weight: 600;
  }
}
</style>
