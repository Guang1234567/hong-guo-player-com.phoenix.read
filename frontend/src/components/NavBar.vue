<script setup lang="ts">
import { ref, computed, onMounted, onBeforeUnmount, watch } from 'vue'
import { useRouter, useRoute } from 'vue-router'
import { Search, Bookmark, SlidersHorizontal, Play, ArrowLeft } from 'lucide-vue-next'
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
        <span class="brand-mark">
          <Play :size="14" fill="currentColor" />
        </span>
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
}

.brand-mark {
  width: 28px;
  height: 28px;
  border-radius: 7px;
  background: var(--accent);
  color: #fff;
  display: inline-flex;
  align-items: center;
  justify-content: center;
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
