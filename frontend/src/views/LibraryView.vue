<script setup lang="ts">
import { ref } from 'vue'
import { libraryStore } from '@/stores/history'
import { formatDuration } from '@/api/client'
import DramaCard from '@/components/DramaCard.vue'
import CoverImage from '@/components/CoverImage.vue'
import { Trash2, X } from 'lucide-vue-next'

const tab = ref<'history' | 'favorites'>('history')
</script>

<template>
  <div class="container page">
    <div class="lib-head">
      <div class="chip-bar">
        <button class="chip" :class="{ active: tab === 'history' }" @click="tab = 'history'">
          观看历史 ({{ libraryStore.history.length }})
        </button>
        <button class="chip" :class="{ active: tab === 'favorites' }" @click="tab = 'favorites'">
          我的追剧 ({{ libraryStore.favorites.length }})
        </button>
      </div>

      <button
        v-if="tab === 'history' && libraryStore.history.length"
        class="btn btn-sm"
        @click="libraryStore.clearHistory()"
      >
        <Trash2 :size="14" />
        清空历史
      </button>
    </div>

    <template v-if="tab === 'history'">
      <div v-if="!libraryStore.history.length" class="state-box">
        <p>还没有观看记录，所有记录均保存在当前浏览器本地，无需登录。</p>
        <RouterLink to="/" class="btn btn-primary">去发现好剧</RouterLink>
      </div>
      <div v-else class="history-grid">
        <div v-for="rec in libraryStore.history" :key="rec.seriesId" class="history-item">
          <RouterLink :to="`/watch/${rec.seriesId}?ep=${rec.episodeNumber}`" class="history-link">
            <div class="hist-poster">
              <CoverImage v-if="rec.coverUrl" :src="rec.coverUrl" :alt="rec.title" />
            </div>
            <div class="hist-info">
              <h3>{{ rec.title }}</h3>
              <p class="hist-ep">
                看到第 {{ rec.episodeNumber }} 集
                <template v-if="rec.totalEpisodes"> / 共 {{ rec.totalEpisodes }} 集</template>
              </p>
              <p v-if="rec.position > 0" class="hist-pos">
                进度 {{ formatDuration(rec.position) }}
                <template v-if="rec.duration"> / {{ formatDuration(rec.duration) }}</template>
              </p>
            </div>
          </RouterLink>
          <button
            class="del-btn"
            title="移除记录"
            @click="libraryStore.removeHistory(rec.seriesId)"
          >
            <X :size="15" />
          </button>
        </div>
      </div>
    </template>

    <template v-else>
      <div v-if="!libraryStore.favorites.length" class="state-box">
        <p>还没有加入片单的短剧，点击播放页的「加入片单」即可收藏。</p>
        <RouterLink to="/" class="btn btn-primary">去发现好剧</RouterLink>
      </div>
      <div v-else class="drama-grid">
        <DramaCard
          v-for="fav in libraryStore.favorites"
          :key="fav.seriesId"
          :id="fav.seriesId"
          :title="fav.title"
          :cover-url="fav.coverUrl"
          :episode-count="fav.episodeCount"
        />
      </div>
    </template>
  </div>
</template>

<style scoped>
.lib-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 20px;
}

.history-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(300px, 1fr));
  gap: 12px;
}

.history-item {
  position: relative;
  display: flex;
  align-items: center;
  background: var(--bg-elevated);
  border: 1px solid var(--border);
  border-radius: var(--radius-md);
  overflow: hidden;
  transition: border-color 0.15s;
}

.history-item:hover {
  border-color: var(--border-strong);
}

.history-link {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 10px 36px 10px 10px;
}

.hist-poster {
  width: 58px;
  height: 76px;
  border-radius: 6px;
  overflow: hidden;
  background: var(--bg-surface);
  flex-shrink: 0;
}

.hist-poster img {
  width: 100%;
  height: 100%;
  object-fit: cover;
}

.hist-info {
  min-width: 0;
  flex: 1;
}

.hist-info h3 {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.hist-ep {
  margin: 5px 0 0;
  font-size: 12px;
  color: var(--text-secondary);
}

.hist-pos {
  margin: 3px 0 0;
  font-size: 12px;
  color: var(--text-muted);
}

.del-btn {
  position: absolute;
  top: 8px;
  right: 8px;
  width: 26px;
  height: 26px;
  border-radius: 6px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  color: var(--text-muted);
}

.del-btn:hover {
  background: var(--bg-surface);
  color: var(--text);
}
</style>
