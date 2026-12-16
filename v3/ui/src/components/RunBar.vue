<script setup lang="ts">
// One active run, pinned to the bottom of every screen.
import { computed, ref } from 'vue'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Run } from '../api/types'
import { formatBytes, runStateText } from '../lib/format'
import { scheduleRefresh } from '../stores/data'
import { canWrite } from '../stores/session'
import PathText from './PathText.vue'

const props = defineProps<{
  run: Run
  /** How many more runs have not started yet. */
  waiting: number
}>()
const busy = ref(false)
const error = ref('')

const percent = computed<number | null>(() => {
  const p = props.run.progress
  if (!p) return null
  if (p.bytesTotal !== null && p.bytesTotal > 0) return Math.min(100, (p.bytesDone / p.bytesTotal) * 100)
  if (p.filesTotal !== null && p.filesTotal > 0) return Math.min(100, (p.filesDone / p.filesTotal) * 100)
  return null
})

const what = computed(() => props.run.progress?.phase ?? runStateText(props.run.state))

const amount = computed(() => {
  const p = props.run.progress
  if (!p) return ''
  const bytes = p.bytesTotal !== null ? `${formatBytes(p.bytesDone)} / ${formatBytes(p.bytesTotal)}` : formatBytes(p.bytesDone)
  const files = p.filesTotal !== null ? `${p.filesDone} / ${p.filesTotal} files` : `${p.filesDone} files`
  const rate = p.bytesPerSecond > 0 ? ` · ${formatBytes(p.bytesPerSecond)}/s` : ''
  return `${files} · ${bytes}${rate}`
})

async function cancel(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    await api.cancelRun(props.run.id)
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    busy.value = false
    scheduleRefresh()
  }
}
</script>

<template>
  <div
    class="runbar"
    role="status"
    aria-live="off"
  >
    <RouterLink
      class="name"
      :to="{ name: 'run', params: { id: run.id } }"
      :title="run.jobName"
    >{{ run.jobName }}</RouterLink>
    <span class="what">
      <span class="phase">{{ what }}</span>
      <PathText
        v-if="run.progress?.relativePath"
        :path="run.progress.relativePath"
      />
    </span>
    <div
      class="meter"
      :class="{ unknown: percent === null }"
      role="progressbar"
      aria-label="Run progress"
      :aria-valuenow="percent === null ? undefined : Math.round(percent)"
      aria-valuemin="0"
      aria-valuemax="100"
    >
      <i :style="percent === null ? undefined : { width: percent + '%' }" />
    </div>
    <span class="amount">{{ amount }}</span>
    <span
      v-if="waiting > 0"
      class="amount"
    >+{{ waiting }} waiting</span>
    <span
      v-if="error"
      class="tone-bad"
    >{{ error }}</span>
    <button
      v-if="canWrite"
      type="button"
      :disabled="busy"
      @click="cancel"
    >
      Cancel
    </button>
  </div>
</template>
