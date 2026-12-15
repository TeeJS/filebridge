<script setup lang="ts">
// Pinned to the bottom of every screen while a run is active.
import { computed, ref } from 'vue'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import { formatBytes, runStateText } from '../lib/format'
import { data, scheduleRefresh } from '../stores/data'
import { canWrite } from '../stores/session'
import PathText from './PathText.vue'

const run = computed(() => data.activeRuns.find((r) => r.state === 'running') ?? data.activeRuns[0] ?? null)
const waiting = computed(() => Math.max(0, data.activeRuns.length - 1))
const busy = ref(false)
const error = ref('')

const percent = computed<number | null>(() => {
  const p = run.value?.progress
  if (!p) return null
  if (p.bytesTotal !== null && p.bytesTotal > 0) return Math.min(100, (p.bytesDone / p.bytesTotal) * 100)
  if (p.filesTotal !== null && p.filesTotal > 0) return Math.min(100, (p.filesDone / p.filesTotal) * 100)
  return null
})

const what = computed(() => {
  const r = run.value
  if (!r) return ''
  const p = r.progress
  if (!p) return runStateText(r.state)
  return p.phase
})

const amount = computed(() => {
  const p = run.value?.progress
  if (!p) return ''
  const bytes = p.bytesTotal !== null ? `${formatBytes(p.bytesDone)} / ${formatBytes(p.bytesTotal)}` : formatBytes(p.bytesDone)
  const files = p.filesTotal !== null ? `${p.filesDone} / ${p.filesTotal} files` : `${p.filesDone} files`
  const rate = p.bytesPerSecond > 0 ? ` · ${formatBytes(p.bytesPerSecond)}/s` : ''
  return `${files} · ${bytes}${rate}`
})

async function cancel(): Promise<void> {
  const r = run.value
  if (!r) return
  busy.value = true
  error.value = ''
  try {
    await api.cancelRun(r.id)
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
    v-if="run"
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
