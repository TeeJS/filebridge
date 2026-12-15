<script setup lang="ts">
// Preview a job exactly as it is saved, then approve and run it. Opening the page starts
// the preview; there is nothing to fill in first.
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute } from 'vue-router'
import { errorMessage, isAbort, newRequestId } from '../api/client'
import { api } from '../api/endpoints'
import type { Job, PreviewRequest, Proposal } from '../api/types'
import PathText from '../components/PathText.vue'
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
let controller: AbortController | null = null

async function runPreview(): Promise<void> {
  controller?.abort()
  const mine = new AbortController()
  controller = mine
  loading.value = true
  error.value = ''
  proposal.value = null
  try {
    // Read the job again each time: it may have been edited since the last preview.
    const current = await api.job(jobId)
    mine.signal.throwIfAborted()
    job.value = current
    const body: PreviewRequest = { expectedRevision: current.revision, requestId: newRequestId() }
    proposal.value = await waitForPreview(current.id, () => api.preview(current.id, body, mine.signal), mine.signal)
  } catch (err) {
    if (isAbort(err)) return
    error.value = errorMessage(err)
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

onMounted(() => void runPreview())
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
      <div class="actions">
        <button
          v-if="!loading"
          type="button"
          @click="runPreview"
        >
          Preview again
        </button>
        <RouterLink
          class="button"
          to="/jobs"
        >Back to jobs</RouterLink>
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
      v-if="loading"
      class="notice"
      role="status"
    >
      <strong>{{ activity?.phase ?? 'Starting' }}</strong>
      <PathText
        v-if="activity?.detail"
        :path="activity.detail"
      />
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

    <ProposalPanel
      v-if="proposal"
      :proposal="proposal"
      @updated="proposal = $event"
    />
  </div>
</template>
