<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { ApiFailure, errorMessage, newRequestId } from '../api/client'
import { api } from '../api/endpoints'
import type { ForgetSeenInput, Job, SeenItem, SeenPage } from '../api/types'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import PagerBar from '../components/PagerBar.vue'
import { formatDateTime } from '../lib/format'
import { data, scheduleRefresh } from '../stores/data'
import { canWrite } from '../stores/session'

const route = useRoute()
const job = ref<Job | null>(null)
const page = ref<SeenPage | null>(null)
const selected = ref<string[]>([])
const offset = ref(0)
const loading = ref(false)
const refreshing = ref(false)
const busy = ref(false)
const error = ref('')
const status = ref('')
const pending = ref<{ jobId: string; body: ForgetSeenInput; items: SeenItem[] } | null>(null)
const confirmed = ref(false)
const actionError = ref('')
let loadVersion = 0

const selectedItems = computed(() => (page.value?.items ?? []).filter((item) => selected.value.includes(item.id)))
const allSelected = computed(() => !!page.value?.items.length && selectedItems.value.length === page.value.items.length)

async function load(next = offset.value, quiet = false): Promise<void> {
  if (!canWrite.value) return
  const version = ++loadVersion
  refreshing.value = true
  loading.value = !quiet || page.value === null
  error.value = ''
  selected.value = []
  const jobId = String(route.params.id)
  try {
    const [currentJob, currentPage] = await Promise.all([api.job(jobId), api.seenItems(jobId, { offset: next, limit: 50 })])
    if (version !== loadVersion) return
    if (next > 0 && next >= currentPage.total) {
      await load(0)
      return
    }
    job.value = currentJob
    page.value = currentPage
    offset.value = next
  } catch (err) {
    if (version === loadVersion) {
      page.value = null
      error.value = errorMessage(err)
    }
  } finally {
    if (version === loadVersion) {
      loading.value = false
      refreshing.value = false
    }
  }
}

function selectPage(): void {
  selected.value = allSelected.value ? [] : (page.value?.items ?? []).slice(0, 50).map((item) => item.id)
}

function askForget(): void {
  const current = page.value
  if (!current || selectedItems.value.length === 0 || selectedItems.value.length > 50) return
  pending.value = {
    jobId: current.jobId,
    body: { expectedRevision: current.jobRevision, scope: current.scope, entries: selectedItems.value.map(({ id, version }) => ({ id, version })), requestId: newRequestId(), confirmForget: true },
    items: [...selectedItems.value],
  }
  confirmed.value = false
  actionError.value = ''
  status.value = ''
}

async function forget(): Promise<void> {
  const selection = pending.value
  if (!selection || !confirmed.value || busy.value) return
  busy.value = true
  actionError.value = ''
  try {
    // The frozen request ID and versions remain identical on a lost-response retry.
    const receipt = await api.forgetSeen(selection.jobId, selection.body)
    pending.value = null
    const previews = receipt.stalePreviews > 0 ? ` ${receipt.stalePreviews} ${receipt.stalePreviews === 1 ? 'preview is' : 'previews are'} now stale.` : ''
    status.value = `${receipt.forgotten} fetched ${receipt.forgotten === 1 ? 'item' : 'items'} forgotten.${previews} Files were left in place; no download was started.`
    await load(0)
  } catch (err) {
    actionError.value = errorMessage(err)
    if (err instanceof ApiFailure && (err.status === 409 || err.status === 404)) {
      actionError.value += ' Go back and refresh the list before selecting again.'
    }
  } finally {
    busy.value = false
    scheduleRefresh()
  }
}

watch(() => route.params.id, () => {
  job.value = null
  page.value = null
  pending.value = null
  status.value = ''
  void load(0)
}, { immediate: true })
// Keep a selected page frozen for the owner's review; the server checks every
// original version. Idle pages refresh on normal application change events.
watch(() => data.tick, () => {
  if (!pending.value && selected.value.length === 0 && !busy.value && !refreshing.value) void load(offset.value, true)
})
onBeforeUnmount(() => { loadVersion++ })
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1>Fetched items</h1>
        <p>{{ job?.name ?? 'Web job history' }}</p>
      </div>
      <div class="actions">
        <button
          v-if="canWrite"
          type="button"
          :disabled="loading || busy"
          @click="load()"
        >
          Refresh
        </button>
        <RouterLink
          class="button"
          :to="{ name: 'jobs' }"
        >Back to jobs</RouterLink>
      </div>
    </div>

    <div
      v-if="!canWrite"
      class="notice"
    >
      Only the installation owner can review fetched-item history.
    </div>
    <template v-else>
      <div
        v-if="error"
        class="notice bad"
        role="alert"
      >
        {{ error }}
      </div>
      <div
        v-if="status"
        class="notice"
        role="status"
      >
        {{ status }}
      </div>
      <p class="sub">
        These records apply to the current source, destination, filters and configured issue month. Earlier configurations keep their own history.
      </p>
      <p class="sub">
        Forgetting changes no files and starts no download. Future previews follow this job's approval settings. Enabled autonomous jobs may download forgotten items on a later run.
      </p>
      <div
        v-if="loading"
        class="empty"
      >
        Loading…
      </div>
      <template v-else-if="page">
        <div
          v-if="page.total === 0"
          class="panel empty"
        >
          Nothing is currently marked as fetched for this configuration.
        </div>
        <template v-else>
          <div
            class="actions"
            style="margin-bottom: 1rem"
          >
            <button
              type="button"
              :disabled="busy"
              @click="selectPage()"
            >
              {{ allSelected ? 'Clear selection' : 'Select page' }}
            </button>
            <button
              type="button"
              class="danger"
              :disabled="selectedItems.length === 0 || busy"
              @click="askForget()"
            >
              Forget selected…
            </button>
            <span class="sub">{{ selectedItems.length }} selected · up to 50 on this page</span>
          </div>
          <PagerBar
            :offset="page.offset"
            :limit="page.limit"
            :total="page.total"
            @change="load"
          />
          <div class="table-wrap">
            <table class="stack">
              <thead><tr><th>Select</th><th>Item</th><th>Period</th><th>Completed</th><th>Run</th></tr></thead>
              <tbody>
                <tr
                  v-for="item in page.items"
                  :key="item.id"
                >
                  <td>
                    <input
                      v-model="selected"
                      type="checkbox"
                      :value="item.id"
                      :aria-label="'Select fetched item ' + item.itemId"
                      :disabled="busy || (selected.length >= 50 && !selected.includes(item.id))"
                    >
                  </td>
                  <td class="wrap mono">
                    {{ item.itemId }}
                  </td>
                  <td class="nowrap">
                    {{ item.issuePeriod }}
                  </td>
                  <td>{{ formatDateTime(item.completedAt) }}</td>
                  <td class="nowrap">
                    <RouterLink :to="{ name: 'run', params: { id: item.runId } }">Open run</RouterLink>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>
      </template>
    </template>

    <ConfirmDialog
      v-if="pending"
      title="Forget fetched items"
      message="These items may appear in a future preview. Files stay where they are, and no download starts now. Existing previews for this job become stale. Enabled autonomous jobs may download these items on a later run."
      confirm-label="Forget selected"
      cancel-label="Go back"
      :busy="busy"
      :confirm-disabled="!confirmed"
      @cancel="pending = null"
      @confirm="forget"
    >
      <p>{{ pending.items.length }} selected for {{ job?.name }}:</p>
      <ul class="mono">
        <li
          v-for="item in pending.items"
          :key="item.id"
        >
          {{ item.itemId }}
        </li>
      </ul>
      <label class="check"><input
        v-model="confirmed"
        type="checkbox"
        :disabled="busy"
      >I understand a future run may download these items again.</label>
      <div
        v-if="actionError"
        class="notice bad"
        role="alert"
      >
        {{ actionError }}
      </div>
    </ConfirmDialog>
  </div>
</template>
