<script setup lang="ts">
// Preview a job, optionally with this month's new source link, then approve and run it.
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import { errorFields, errorMessage, isAbort, newRequestId } from '../api/client'
import { api } from '../api/endpoints'
import type { Job, PreviewRequest, Proposal } from '../api/types'
import ProposalPanel from '../components/ProposalPanel.vue'
import { providerText } from '../lib/format'
import { cancelPreview, data, waitForPreview } from '../stores/data'

const route = useRoute()
const jobId = String(route.params.id)

const job = ref<Job | null>(null)
const proposal = ref<Proposal | null>(null)
const loading = ref(false)
const stopping = ref(false)
const error = ref('')
const fields = ref<Record<string, string>>({})
const sourceUrl = ref('')
const issueMonth = ref('')
let controller: AbortController | null = null

async function runPreview(): Promise<void> {
  const current = job.value
  if (!current) return
  controller?.abort()
  const mine = new AbortController()
  controller = mine
  loading.value = true
  error.value = ''
  fields.value = {}
  proposal.value = null
  const body: PreviewRequest = { expectedRevision: current.revision, requestId: newRequestId() }
  if (sourceUrl.value.trim() !== '') body.sourceUrl = sourceUrl.value.trim()
  if (issueMonth.value !== '') body.issueMonth = issueMonth.value
  try {
    proposal.value = await waitForPreview(current.id, () => api.preview(current.id, body, mine.signal), mine.signal)
  } catch (err) {
    if (isAbort(err)) return
    error.value = errorMessage(err)
    fields.value = errorFields(err)
    // A revision conflict means the job changed; pick up the new revision for the next try.
    try {
      job.value = await api.job(jobId)
    } catch {
      // Keep the first error on screen.
    }
  } finally {
    if (controller === mine) loading.value = false
  }
}

const activity = computed(() => data.previews.find((preview) => preview.jobId === jobId) ?? null)

/** The engine keeps working when a request ends, so stopping has to be asked for. */
async function stop(): Promise<void> {
  stopping.value = true
  try {
    await cancelPreview(jobId)
    controller?.abort()
    controller = null
    loading.value = false
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    stopping.value = false
  }
}

onMounted(async () => {
  try {
    const loaded = await api.job(jobId)
    job.value = loaded
    issueMonth.value = loaded.issueMonth ?? ''
    // A web job has nothing to fill in first, so preview straight away.
    if (loaded.provider === 'web') void runPreview()
  } catch (err) {
    error.value = errorMessage(err)
  }
})

onBeforeUnmount(() => controller?.abort())
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1>Preview{{ job ? ' · ' + job.name : '' }}</h1>
        <p v-if="job">
          {{ providerText(job) }} · A preview reads the source and writes nothing.
        </p>
      </div>
      <RouterLink
        class="button"
        to="/jobs"
      >Back to jobs</RouterLink>
    </div>

    <form
      v-if="job && job.provider === 'drive'"
      class="form panel"
      @submit.prevent="runPreview"
    >
      <div class="field">
        <label for="pv-source">New Drive folder link</label>
        <input
          id="pv-source"
          v-model="sourceUrl"
          type="url"
          autocomplete="off"
          spellcheck="false"
          :disabled="job.sourceUrlRedacted || loading"
        >
        <span class="hint">Leave empty to preview the link already saved on the job.</span>
        <span
          v-if="fields.sourceUrl"
          class="error"
        >{{ fields.sourceUrl }}</span>
      </div>
      <div class="field">
        <label for="pv-month">Issue month</label>
        <input
          id="pv-month"
          v-model="issueMonth"
          type="month"
          :disabled="loading"
          style="max-width: 14rem"
        >
        <span
          v-if="fields.issueMonth"
          class="error"
        >{{ fields.issueMonth }}</span>
      </div>
      <div class="actions">
        <button
          type="submit"
          class="primary"
          :disabled="loading"
        >
          {{ loading ? 'Reading the source…' : 'Preview' }}
        </button>
      </div>
    </form>

    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>
    <div
      v-if="loading"
      class="notice"
      role="status"
    >
      <strong>{{ activity?.phase ?? 'Starting' }}</strong>
      <div
        v-if="activity?.detail"
        class="mono"
        style="overflow-wrap: anywhere"
      >
        {{ activity.detail }}
      </div>
      <p class="sub">
        You can leave this page; the finished preview will be in the Inbox.
      </p>
      <button
        type="button"
        :disabled="stopping || !activity"
        @click="stop"
      >
        {{ stopping ? 'Cancelling…' : 'Cancel' }}
      </button>
    </div>
    <div
      v-if="job && job.provider === 'web' && !loading && !proposal"
      class="actions"
    >
      <button
        type="button"
        class="primary"
        @click="runPreview"
      >
        Preview again
      </button>
    </div>

    <ProposalPanel
      v-if="proposal"
      :proposal="proposal"
      @updated="proposal = $event"
    />
  </div>
</template>
