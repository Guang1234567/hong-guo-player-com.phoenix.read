<script setup lang="ts">
import { ref, computed, watch, onMounted } from 'vue'
import { api, formatAgo, proxyImg, type Comment } from '@/api/client'
import { splitSpans, type DmSpan } from '@/components/danmaku/emoji'
import { useInfiniteScroll } from '@/composables/useInfiniteScroll'

export type CommentSub = 'episode' | 'series'

const props = defineProps<{
  seriesId: string
  episodeId: string
  commentSub: CommentSub
}>()

const emit = defineEmits<{
  (e: 'counts', p: { episodeTotal: number; episodeLoadedLen: number }): void
  (e: 'update:commentSub', v: CommentSub): void
}>()

// --- 评论面板状态 ---
const commentList = ref<Comment[]>([])
const episodeTotal = ref(0)
const seriesTotal = ref(0)
const episodeLoadedLen = ref(0)
const seriesLoadedLen = ref(0)
const commentCursor = ref('')
const commentHasMore = ref(false)
const commentLoading = ref(false)
const commentError = ref('')
const commentSentinel = ref<HTMLElement | null>(null)
const commentScore = ref('')
const commentScoreCount = ref(0)
const replyMap = ref<Record<string, Comment[]>>({})
const replyLoading = ref<Record<string, boolean>>({})
const replyExpanded = ref<Record<string, boolean>>({})
const commentGen = ref(0)

function emitCounts() {
  emit('counts', { episodeTotal: episodeTotal.value, episodeLoadedLen: episodeLoadedLen.value })
}

function resetComments() {
  commentList.value = []
  episodeLoadedLen.value = 0
  seriesLoadedLen.value = 0
  episodeTotal.value = 0
  seriesTotal.value = 0
  commentCursor.value = ''
  commentHasMore.value = false
  commentError.value = ''
  commentScore.value = ''
  commentScoreCount.value = 0
  replyMap.value = {}
  replyLoading.value = {}
  replyExpanded.value = {}
  emitCounts()
}

async function loadComments(reset = false) {
  if (!props.seriesId) return
  if (reset) resetComments()
  commentLoading.value = true
  commentError.value = ''
  const gen = ++commentGen.value
  try {
    const cursor = reset ? '' : commentCursor.value
    const res =
      props.commentSub === 'episode'
        ? await api.episodeComments(props.seriesId, props.episodeId, cursor)
        : await api.seriesComments(props.seriesId, cursor)
    if (gen !== commentGen.value) return
    const items = res.items || []
    if (reset) {
      commentList.value = items
    } else {
      const seen = new Set(commentList.value.map((c) => c.id))
      for (const it of items) {
        if (!seen.has(it.id)) commentList.value.push(it)
      }
    }
    if (props.commentSub === 'episode') {
      episodeLoadedLen.value = commentList.value.length
      episodeTotal.value = Math.max(episodeTotal.value, res.total || 0, commentList.value.length)
    } else {
      seriesLoadedLen.value = commentList.value.length
      seriesTotal.value = Math.max(seriesTotal.value, res.total || 0, commentList.value.length)
    }
    commentCursor.value = res.cursor || ''
    commentHasMore.value = res.has_more
    commentScore.value = res.score || ''
    commentScoreCount.value = res.score_count || 0
    if (props.commentSub === 'episode') emitCounts()
  } catch (e: any) {
    if (gen !== commentGen.value) return
    commentError.value = e?.message || '评论加载失败，请重试'
  } finally {
    if (gen === commentGen.value) commentLoading.value = false
  }
}

function switchCommentSub(sub: CommentSub) {
  if (props.commentSub === sub) return
  emit('update:commentSub', sub)
  loadComments(true)
}

const { spinVisible: commentSpin } = useInfiniteScroll({
  sentinel: commentSentinel,
  count: computed(() => commentList.value.length),
  can: () => commentHasMore.value && !commentLoading.value && commentList.value.length > 0,
  onLoadMore: () => loadComments(false),
})

async function toggleReplies(c: Comment) {
  const sid = props.seriesId
  const eid = props.episodeId
  if (replyExpanded.value[c.id]) {
    replyExpanded.value = { ...replyExpanded.value, [c.id]: false }
    return
  }
  replyExpanded.value = { ...replyExpanded.value, [c.id]: true }
  if (replyMap.value[c.id]) return
  replyLoading.value = { ...replyLoading.value, [c.id]: true }
  try {
    const res =
      props.commentSub === 'episode'
        ? await api.episodeCommentReplies(sid, eid, c.id)
        : await api.seriesCommentReplies(sid, c.id)
    replyMap.value = { ...replyMap.value, [c.id]: res.items || [] }
  } catch {
    replyMap.value = { ...replyMap.value, [c.id]: [] }
  } finally {
    replyLoading.value = { ...replyLoading.value, [c.id]: false }
  }
}

function commentSpans(text: string): DmSpan[] {
  return splitSpans(text)
}

onMounted(() => loadComments(true))
watch(
  () => [props.seriesId, props.episodeId],
  () => {
    resetComments()
    loadComments(true)
  },
)
</script>

<template>
  <div class="cm-panel">
    <div class="cm-chips">
      <button
        class="cm-chip"
        :class="{ active: commentSub === 'episode' }"
        @click="switchCommentSub('episode')"
      >
        本集评论{{ episodeTotal || episodeLoadedLen ? ` ${episodeTotal || episodeLoadedLen}` : '' }}
      </button>
      <button
        class="cm-chip"
        :class="{ active: commentSub === 'series' }"
        @click="switchCommentSub('series')"
      >
        剧评{{ seriesTotal || seriesLoadedLen ? ` ${seriesTotal || seriesLoadedLen}` : '' }}
      </button>
    </div>
    <div v-if="commentSub === 'series' && commentScore" class="cm-score-bar">
      <span class="cm-score-value">{{ commentScore }} 分</span>
      <span v-if="commentScoreCount > 0" class="cm-score-count">{{ commentScoreCount }} 人评分</span>
    </div>

    <div v-if="commentLoading && !commentList.length" class="cm-empty">正在加载评论…</div>
    <div v-else-if="commentError" class="cm-empty">
      <span>{{ commentError }}</span>
      <button class="cm-retry" @click="loadComments(true)">重试</button>
    </div>
    <template v-else>
      <div v-if="commentList.length" class="cm-list">
        <div v-for="c in commentList" :key="c.id" class="cm-row">
          <img
            v-if="c.avatar_url"
            class="cm-avatar"
            :src="proxyImg(c.avatar_url)"
            :alt="c.author"
          />
          <span v-else class="cm-avatar cm-avatar-fallback">{{ c.author.slice(0, 1) }}</span>
          <div class="cm-body">
            <div class="cm-head">
              <span class="cm-author">{{ c.author }}</span>
              <span v-if="c.score" class="cm-score">{{ c.score }} 分</span>
            </div>
            <div class="cm-text">
              <template v-for="(span, si) in commentSpans(c.text)" :key="si">
                <span v-if="span.kind === 'emoji'" class="cm-emoji">{{ span.value }}</span>
                <template v-else>{{ span.value }}</template>
              </template>
            </div>
            <div class="cm-meta">
              <span class="cm-time">{{ formatAgo(c.created_at) }}</span>
              <span v-if="c.likes && c.likes > 0" class="cm-likes">♡ {{ c.likes }}</span>
            </div>
            <button
              v-if="c.reply_count && c.reply_count > 0"
              class="cm-reply-toggle"
              @click="toggleReplies(c)"
            >
              {{ replyExpanded[c.id] ? '收起' : `展开 ${c.reply_count} 条回复` }}
            </button>
            <div v-if="replyExpanded[c.id]" class="cm-replies">
              <div v-if="replyLoading[c.id]" class="cm-empty-sm">载入回复中…</div>
              <div v-for="r in replyMap[c.id] || []" :key="r.id" class="cm-row reply">
                <img
                  v-if="r.avatar_url"
                  class="cm-avatar sm"
                  :src="proxyImg(r.avatar_url)"
                  :alt="r.author"
                />
                <span v-else class="cm-avatar sm cm-avatar-fallback">{{ r.author.slice(0, 1) }}</span>
                <div class="cm-body">
                  <div class="cm-head">
                    <span v-if="r.reply_to" class="cm-reply-to">▸ {{ r.reply_to }}</span>
                    <span class="cm-author">{{ r.author }}</span>
                  </div>
                  <div class="cm-text">
                    <template v-for="(span, si) in commentSpans(r.text)" :key="si">
                      <span v-if="span.kind === 'emoji'" class="cm-emoji">{{ span.value }}</span>
                      <template v-else>{{ span.value }}</template>
                    </template>
                  </div>
                  <div class="cm-meta">
                    <span class="cm-time">{{ formatAgo(r.created_at) }}</span>
                    <span v-if="r.likes && r.likes > 0" class="cm-likes">♡ {{ r.likes }}</span>
                  </div>
                </div>
              </div>
            </div>
          </div>
        </div>
        <div ref="commentSentinel" class="list-sentinel" />
      </div>
      <div v-else class="cm-empty">{{ commentSub === 'episode' ? '本集暂无评论' : '暂无剧评' }}</div>
      <div class="cm-footer">
        <span v-show="commentSpin" class="list-spinner" aria-label="加载中" />
        <span v-if="commentList.length && !commentHasMore" class="cm-footer-note">已经到底了</span>
      </div>
    </template>
  </div>
</template>

<style scoped>
.cm-panel {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.cm-chips {
  display: flex;
  gap: 8px;
}

.cm-chip {
  flex: none;
  padding: 5px 12px;
  border-radius: 14px;
  border: 1px solid var(--border);
  background: transparent;
  color: var(--text-muted);
  font-size: 12px;
  cursor: pointer;
}

.cm-chip.active {
  background: var(--accent-soft);
  color: var(--accent);
  border-color: var(--accent);
}

.cm-score-bar {
  display: flex;
  align-items: baseline;
  gap: 8px;
  margin: 10px 2px 2px;
}

.cm-score-value {
  color: var(--accent);
  font-size: 18px;
  font-weight: 600;
}

.cm-score-count {
  color: var(--text-muted);
  font-size: 12px;
}

.cm-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.cm-row {
  display: flex;
  gap: 10px;
  padding: 10px;
  border-radius: 10px;
  background: var(--bg-surface);
  border: 1px solid var(--border-strong);
}

.cm-row.reply {
  background: transparent;
  border: none;
  padding: 6px 0 6px 2px;
}

.cm-avatar {
  flex: none;
  width: 34px;
  height: 34px;
  border-radius: 50%;
  object-fit: cover;
  background: var(--bg-elevated);
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 14px;
  color: var(--accent);
}

.cm-avatar.sm {
  width: 26px;
  height: 26px;
  font-size: 12px;
}

.cm-body {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.cm-head {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
}

.cm-author {
  color: var(--text);
  font-weight: 500;
}

.cm-reply-to {
  color: var(--text-muted);
}

.cm-score {
  color: var(--accent);
}

.cm-text {
  font-size: 13px;
  line-height: 1.45;
  color: var(--text);
  white-space: pre-wrap;
  word-break: break-word;
}

.cm-emoji {
  font-size: 1.3em;
  vertical-align: -0.15em;
}

.cm-meta {
  display: flex;
  align-items: center;
  gap: 10px;
  font-size: 12px;
  color: var(--text-muted);
}

.cm-reply-toggle {
  align-self: flex-start;
  margin-top: 2px;
  padding: 0;
  border: none;
  background: transparent;
  color: var(--accent);
  font-size: 12px;
  cursor: pointer;
}

.cm-replies {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 6px;
  padding-left: 4px;
}

.cm-empty-sm {
  font-size: 12px;
  color: var(--text-muted);
  padding: 4px 0;
}

.cm-empty {
  padding: 32px 0;
  text-align: center;
  font-size: 13px;
  color: var(--text-muted);
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 10px;
}

.cm-retry {
  padding: 5px 14px;
  border-radius: 8px;
  border: 1px solid var(--accent);
  background: transparent;
  color: var(--accent);
  font-size: 12px;
  cursor: pointer;
}

.cm-footer {
  display: flex;
  justify-content: center;
  padding: 6px 0;
}

.cm-more {
  padding: 6px 16px;
  border-radius: 8px;
  border: 1px solid var(--border);
  background: transparent;
  color: var(--text-muted);
  font-size: 12px;
  cursor: pointer;
}

.cm-footer-note {
  font-size: 12px;
  color: var(--text-muted);
}
</style>
