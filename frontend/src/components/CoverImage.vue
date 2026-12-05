<script setup lang="ts">
import { ref, watch } from 'vue'
import { getCachedCoverUrl, resolveCoverUrl } from '@/media/heicLoader'

const props = defineProps<{
  src?: string
  alt?: string
  fallbackText?: string
}>()

const resolvedSrc = ref(getCachedCoverUrl(props.src))
const failed = ref(false)
let seq = 0

async function load(raw?: string) {
  const mySeq = ++seq
  failed.value = false
  if (!raw) {
    resolvedSrc.value = ''
    return
  }
  const cached = getCachedCoverUrl(raw)
  if (cached) {
    resolvedSrc.value = cached
    return
  }
  const out = await resolveCoverUrl(raw)
  if (mySeq !== seq) return
  resolvedSrc.value = out
}

function onError() {
  // If direct non-HEIC CDN URL failed, try server proxy once before falling back to placeholder
  if (props.src && resolvedSrc.value === props.src && /^https?:\/\//i.test(props.src)) {
    resolvedSrc.value = `/api/img?url=${encodeURIComponent(props.src)}`
    return
  }
  failed.value = true
}

watch(
  () => props.src,
  (val) => {
    void load(val)
  },
  { immediate: true },
)
</script>

<template>
  <img
    v-if="resolvedSrc && !failed"
    :src="resolvedSrc"
    :alt="alt || ''"
    loading="lazy"
    referrerpolicy="no-referrer"
    class="cover-img"
    @error="onError"
  />
  <div v-else-if="fallbackText" class="cover-fallback">
    <span>{{ fallbackText }}</span>
  </div>
</template>

<style scoped>
.cover-img {
  width: 100%;
  height: 100%;
  object-fit: cover;
  display: block;
}

.cover-fallback {
  width: 100%;
  height: 100%;
  display: flex;
  align-items: center;
  justify-content: center;
  color: var(--text-muted);
  font-size: 20px;
  font-weight: 600;
  background: var(--bg-surface);
}
</style>
