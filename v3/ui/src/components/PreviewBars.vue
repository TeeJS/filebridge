<script setup lang="ts">
// One bar per working preview, on every screen: what it is doing, for how long, and Cancel.
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { errorMessage } from '../api/client'
import type { PreviewActivity } from '../api/types'
import { cancelPreview, data } from '../stores/data'
import { canWrite } from '../stores/session'

const now = ref(Date.now())
const error = ref<{ jobId: string; message: string } | null>(null)
const asked = ref<string[]>([])
let timer: ReturnType<typeof setInterval> | null = null

onMounted(() => {
  timer = setInterval(() => {
    now.value = Date.now()
  }, 1000)
})
onBeforeUnmount(() => {
  if (timer) clearInterval(timer)
})

function what(preview: PreviewActivity): string {
  return preview.detail ? `${preview.phase} · ${preview.detail}` : preview.phase
}

function elapsed(preview: PreviewActivity): string {
  const seconds = Math.max(0, Math.floor((now.value - Date.parse(preview.startedAt)) / 1000))
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`
}

async function cancel(preview: PreviewActivity): Promise<void> {
  error.value = null
  asked.value.push(preview.jobId)
  try {
    await cancelPreview(preview.jobId)
  } catch (err) {
    error.value = { jobId: preview.jobId, message: errorMessage(err) }
  } finally {
    asked.value = asked.value.filter((jobId) => jobId !== preview.jobId)
  }
}
</script>

<template>
  <div
    v-for="preview in data.previews"
    :key="preview.jobId"
    class="runbar"
    role="status"
    aria-live="off"
  >
    <strong class="name">{{ preview.jobName }}</strong>
    <span
      class="what"
      style="flex: 1 1 22rem"
      :title="what(preview)"
    >{{ preview.scheduled ? 'Scheduled · ' : '' }}{{ what(preview) }}</span>
    <div
      class="meter unknown"
      style="flex: 0 1 12rem"
      role="progressbar"
      aria-label="Preview progress"
    >
      <i />
    </div>
    <span class="amount">{{ elapsed(preview) }}</span>
    <span
      v-if="error?.jobId === preview.jobId"
      class="tone-bad"
    >{{ error.message }}</span>
    <button
      v-if="canWrite"
      type="button"
      :disabled="preview.cancelling || asked.includes(preview.jobId)"
      @click="cancel(preview)"
    >
      {{ preview.cancelling ? 'Cancelling…' : 'Cancel' }}
    </button>
  </div>
</template>
