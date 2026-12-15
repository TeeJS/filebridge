<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { FileOutcome, RunDetail } from '../api/types'
import PagerBar from '../components/PagerBar.vue'
import PathText from '../components/PathText.vue'
import { formatBytes, formatDateTime, isActive, runStateText, runStateTone } from '../lib/format'
import type { Tone } from '../lib/format'
import { data, scheduleRefresh } from '../stores/data'
import { canWrite } from '../stores/session'

const route = useRoute()
const LIMIT = 100

const run = ref<RunDetail | null>(null)
const offset = ref(0)
const error = ref('')
const busy = ref(false)
let timer: ReturnType<typeof setInterval> | null = null

const active = computed(() => run.value !== null && isActive(run.value))

async function load(): Promise<void> {
  try {
    run.value = await api.run(String(route.params.id), { offset: offset.value, limit: LIMIT })
    error.value = ''
  } catch (err) {
    error.value = errorMessage(err)
  }
}

function goTo(next: number): void {
  offset.value = next
  void load()
}

async function cancel(): Promise<void> {
  if (!run.value) return
  busy.value = true
  try {
    await api.cancelRun(run.value.id)
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    busy.value = false
    scheduleRefresh()
    void load()
  }
}

function outcomeText(outcome: FileOutcome): string {
  switch (outcome.state) {
    case 'downloaded':
      return 'Downloaded'
    case 'unchanged':
      return 'Unchanged'
    case 'skipped':
      return 'Skipped'
    case 'failed':
      return 'Failed'
  }
}

function outcomeTone(outcome: FileOutcome): Tone {
  if (outcome.state === 'failed') return 'bad'
  if (outcome.state === 'downloaded') return 'ok'
  return 'muted'
}

watch(() => data.tick, () => void load())
watch(() => route.params.id, () => goTo(0))

onMounted(() => {
  void load()
  timer = setInterval(() => {
    if (active.value) void load()
  }, 2000)
})
onBeforeUnmount(() => {
  if (timer) clearInterval(timer)
})
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1>{{ run ? run.jobName : 'Run' }}</h1>
        <p
          v-if="run"
          :class="'tone-' + runStateTone(run.state)"
        >
          {{ runStateText(run.state) }}
        </p>
      </div>
      <div class="actions">
        <button
          v-if="run && active && canWrite"
          type="button"
          :disabled="busy"
          @click="cancel"
        >
          Cancel run
        </button>
        <RouterLink
          class="button"
          to="/history"
        >Back to history</RouterLink>
      </div>
    </div>

    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>
    <div
      v-if="!run && !error"
      class="empty"
    >
      Loading…
    </div>

    <template v-if="run">
      <div
        v-if="run.error"
        class="notice bad"
      >
        {{ run.error }}
      </div>
      <div
        v-if="run.issues.length > 0"
        class="notice bad"
      >
        <strong>Not downloaded, because of a problem found before the run started</strong>
        <ul>
          <li
            v-for="(issue, index) in run.issues"
            :key="index"
          >
            <span
              v-if="issue.path"
              class="mono"
            >{{ issue.path }}: </span>{{ issue.message }}
          </li>
        </ul>
      </div>
      <div
        v-if="run.state === 'cancelled'"
        class="notice"
      >
        This run was cancelled. Files that were already verified were kept.
      </div>
      <div
        v-if="run.warnings.length > 0"
        class="notice warn"
      >
        <strong>Warnings</strong>
        <ul>
          <li
            v-for="(warning, index) in run.warnings"
            :key="index"
          >
            {{ warning }}
          </li>
        </ul>
      </div>

      <dl class="facts panel">
        <dt>Started by</dt>
        <dd>{{ run.trigger === 'schedule' ? 'Schedule' : run.trigger === 'agent' ? 'Agent' : 'By hand' }}</dd>
        <dt>Requested</dt>
        <dd>{{ formatDateTime(run.createdAt) }}</dd>
        <dt>Started</dt>
        <dd>{{ formatDateTime(run.startedAt) }}</dd>
        <dt>Finished</dt>
        <dd>{{ formatDateTime(run.finishedAt) }}</dd>
        <dt>Files</dt>
        <dd>{{ run.files.toLocaleString() }}</dd>
        <dt>Size</dt>
        <dd>{{ formatBytes(run.bytes) }}</dd>
        <template v-if="run.progress && active">
          <dt>Now</dt>
          <dd>
            {{ run.progress.phase }}<template v-if="run.progress.relativePath">
              · {{ run.progress.relativePath }}
            </template>
          </dd>
        </template>
      </dl>

      <div class="table-wrap">
        <table class="stack">
          <thead>
            <tr>
              <th>File</th><th>Result</th><th class="num">
                Size
              </th><th>Note</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="outcome in run.outcomes.items"
              :key="outcome.relativePath"
            >
              <td class="path-cell mono">
                <PathText :path="outcome.relativePath" />
              </td>
              <td :class="'tone-' + outcomeTone(outcome)">
                {{ outcomeText(outcome) }}
              </td>
              <td class="num">
                {{ formatBytes(outcome.bytes) }}
              </td>
              <td class="wrap">
                {{ outcome.message ?? '' }}
              </td>
            </tr>
            <tr v-if="run.outcomes.items.length === 0">
              <td
                colspan="4"
                class="empty"
              >
                {{ active ? 'No files have finished yet.' : 'No files were recorded for this run.' }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <PagerBar
        :offset="run.outcomes.offset"
        :limit="run.outcomes.limit"
        :total="run.outcomes.total"
        @change="goTo"
      />
    </template>
  </div>
</template>
