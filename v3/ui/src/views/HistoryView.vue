<script setup lang="ts">
import { onMounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Page, Run, RunState } from '../api/types'
import PagerBar from '../components/PagerBar.vue'
import { formatBytes, formatDateTime, runStateText, runStateTone } from '../lib/format'
import { data } from '../stores/data'

const route = useRoute()
const LIMIT = 50

const jobFilter = ref(typeof route.query.job === 'string' ? route.query.job : '')
const stateFilter = ref<RunState | ''>('')
const page = ref<Page<Run> | null>(null)
const offset = ref(0)
const error = ref('')

const states: RunState[] = ['succeeded', 'failed', 'cancelled', 'interrupted', 'needs_login', 'running', 'queued']

async function load(): Promise<void> {
  try {
    const params: { offset: number; limit: number; jobId?: string; states?: RunState[] } = { offset: offset.value, limit: LIMIT }
    if (jobFilter.value !== '') params.jobId = jobFilter.value
    if (stateFilter.value !== '') params.states = [stateFilter.value]
    page.value = await api.runs(params)
    error.value = ''
  } catch (err) {
    error.value = errorMessage(err)
  }
}

function goTo(next: number): void {
  offset.value = next
  void load()
}

watch([jobFilter, stateFilter], () => goTo(0))
watch(() => data.tick, () => void load())
onMounted(load)
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1>History</h1>
        <p>Every run, newest first.</p>
      </div>
    </div>

    <div
      class="row"
      style="max-width: 36rem; margin-bottom: 1rem"
    >
      <div class="field">
        <label for="hist-job">Job</label>
        <select
          id="hist-job"
          v-model="jobFilter"
        >
          <option value="">
            All jobs
          </option>
          <option
            v-for="job in data.jobs"
            :key="job.id"
            :value="job.id"
          >
            {{ job.name }}
          </option>
        </select>
      </div>
      <div class="field">
        <label for="hist-state">Result</label>
        <select
          id="hist-state"
          v-model="stateFilter"
        >
          <option value="">
            Any result
          </option>
          <option
            v-for="state in states"
            :key="state"
            :value="state"
          >
            {{ runStateText(state) }}
          </option>
        </select>
      </div>
    </div>

    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>

    <div class="table-wrap">
      <table class="stack">
        <thead>
          <tr>
            <th>Job</th><th>Started</th><th>Result</th><th>Started by</th><th class="num">
              Files
            </th><th class="num">
              Size
            </th>
          </tr>
        </thead>
        <tbody>
          <template v-if="page">
            <tr
              v-for="run in page.items"
              :key="run.id"
            >
              <td><RouterLink :to="{ name: 'run', params: { id: run.id } }">{{ run.jobName }}</RouterLink></td>
              <td>{{ formatDateTime(run.startedAt ?? run.createdAt) }}</td>
              <td :class="'tone-' + runStateTone(run.state)">
                {{ runStateText(run.state) }}
              </td>
              <td>{{ run.trigger === 'schedule' ? 'Schedule' : run.trigger === 'agent' ? 'Agent' : 'By hand' }}</td>
              <td class="num">
                {{ run.files.toLocaleString() }}
              </td>
              <td class="num">
                {{ formatBytes(run.bytes) }}
              </td>
            </tr>
            <tr v-if="page.items.length === 0">
              <td
                colspan="6"
                class="empty"
              >
                No runs match.
              </td>
            </tr>
          </template>
          <tr v-else>
            <td
              colspan="6"
              class="empty"
            >
              Loading…
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <PagerBar
      v-if="page"
      :offset="page.offset"
      :limit="page.limit"
      :total="page.total"
      @change="goTo"
    />
  </div>
</template>
