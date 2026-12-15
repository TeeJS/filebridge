<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { ApiFailure, errorMessage, newRequestId } from '../api/client'
import { api } from '../api/endpoints'
import type { ForgetSeenInput, Job, SeenItem, SeenPage } from '../api/types'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import OwnedDropsDialog from '../components/OwnedDropsDialog.vue'
import PagerBar from '../components/PagerBar.vue'
import { formatDateTime } from '../lib/format'
import { parseV2Seen, type V2SeenItem } from '../lib/v2Seen'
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
// A 2.0 seen file chosen for import, frozen with the configuration it was shown for.
const importing = ref<{ jobId: string; fileName: string; items: V2SeenItem[]; collections: number; expectedRevision: number; scope: string } | null>(null)
const importDone = ref(0)
const importStop = ref(false)
const importError = ref('')
const findingOwned = ref(false)
const fileInput = ref<HTMLInputElement | null>(null)
// Batches keep each request well under the server's 1 MiB limit.
const IMPORT_BATCH = 1000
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

function chooseImportFile(): void {
  status.value = ''
  error.value = ''
  fileInput.value?.click()
}

async function importFileChosen(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  const current = page.value
  if (!file || !current) return
  try {
    const parsed = parseV2Seen(await file.text())
    if (parsed.items.length === 0) {
      error.value = `${file.name} lists no fetched items, so there is nothing to import.`
      return
    }
    importing.value = { jobId: current.jobId, fileName: file.name, items: parsed.items, collections: parsed.collections, expectedRevision: current.jobRevision, scope: current.scope }
    importDone.value = 0
    importStop.value = false
    importError.value = ''
  } catch (err) {
    error.value = errorMessage(err)
  }
}

async function runImport(): Promise<void> {
  const plan = importing.value
  if (!plan || busy.value) return
  busy.value = true
  importError.value = ''
  importStop.value = false
  importDone.value = 0
  const totals = { imported: 0, alreadyFetched: 0, skipped: 0, stalePreviews: 0 }
  try {
    for (let start = 0; start < plan.items.length; start += IMPORT_BATCH) {
      if (importStop.value) break
      const result = await api.importSeen(plan.jobId, { expectedRevision: plan.expectedRevision, scope: plan.scope, items: plan.items.slice(start, start + IMPORT_BATCH) })
      totals.imported += result.imported
      totals.alreadyFetched += result.alreadyFetched
      totals.skipped += result.skipped
      totals.stalePreviews += result.stalePreviews
      importDone.value = Math.min(start + IMPORT_BATCH, plan.items.length)
    }
    const stopped = importDone.value < plan.items.length ? ` Stopped after ${importDone.value} of ${plan.items.length}; import the same file again to finish.` : ''
    const already = totals.alreadyFetched > 0 ? ` ${totals.alreadyFetched} were already marked as fetched.` : ''
    const skipped = totals.skipped > 0 ? ` ${totals.skipped} entries were not web addresses and were skipped.` : ''
    const previews = totals.stalePreviews > 0 ? ` Waiting previews for this job are now stale; make a new preview.` : ''
    importing.value = null
    status.value = `Imported ${totals.imported} ${totals.imported === 1 ? 'item' : 'items'} from ${plan.fileName}.${already}${skipped}${previews}${stopped} No files were changed and no download was started.`
    await load(0)
  } catch (err) {
    importError.value = errorMessage(err)
    if (importDone.value > 0) importError.value += ` The first ${importDone.value} were imported; importing the same file again is safe.`
    if (err instanceof ApiFailure && (err.status === 409 || err.status === 404)) {
      importError.value += ' The job changed; go back, refresh the list and choose the file again.'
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
  importing.value = null
  status.value = ''
  void load(0)
}, { immediate: true })
// Keep a selected page frozen for the owner's review; the server checks every
// original version. Idle pages refresh on normal application change events.
watch(() => data.tick, () => {
  if (!pending.value && !importing.value && selected.value.length === 0 && !busy.value && !refreshing.value) void load(offset.value, true)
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
        <button
          v-if="canWrite"
          type="button"
          :disabled="loading || busy || !page"
          @click="chooseImportFile()"
        >
          Import 2.0 history…
        </button>
        <button
          v-if="canWrite"
          type="button"
          :disabled="loading || busy || !page"
          @click="status = ''; findingOwned = true"
        >
          Find drops I already have…
        </button>
        <input
          ref="fileInput"
          type="file"
          accept=".json,application/json"
          hidden
          @change="importFileChosen"
        >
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
                    <span v-if="item.runId === 'imported-v2'">From 2.0</span>
                    <RouterLink
                      v-else
                      :to="{ name: 'run', params: { id: item.runId } }"
                    >Open run</RouterLink>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </template>
      </template>
    </template>

    <OwnedDropsDialog
      v-if="findingOwned"
      :job-id="String(route.params.id)"
      @cancel="findingOwned = false"
      @done="findingOwned = false; status = $event"
    />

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

    <ConfirmDialog
      v-if="importing"
      title="Import 2.0 history"
      message="These items will be marked as already fetched for this job, so FileBridge won't download them again. Files are not touched and nothing downloads now. Items already marked are left as they are, so importing the same file twice is safe."
      confirm-label="Import"
      cancel-label="Go back"
      confirm-tone="primary"
      :busy="busy"
      @cancel="importing = null"
      @confirm="runImport"
    >
      <p>{{ importing.fileName }}: {{ importing.items.length }} fetched {{ importing.items.length === 1 ? 'item' : 'items' }} for {{ job?.name }}.</p>
      <p
        v-if="importing.collections > 0"
        class="sub"
      >
        The file also lists {{ importing.collections }} finished {{ importing.collections === 1 ? 'collection' : 'collections' }}. 3.0 tracks items only, so those are not imported.
      </p>
      <ul class="mono">
        <li
          v-for="item in importing.items.slice(0, 10)"
          :key="item.itemId"
        >
          {{ item.itemId }}
        </li>
        <li v-if="importing.items.length > 10">
          … and {{ importing.items.length - 10 }} more
        </li>
      </ul>
      <div
        v-if="busy"
        class="actions"
        role="status"
      >
        <span>Importing… {{ importDone }} of {{ importing.items.length }} done</span>
        <button
          type="button"
          :disabled="importStop"
          @click="importStop = true"
        >
          {{ importStop ? 'Stopping…' : 'Stop' }}
        </button>
      </div>
      <div
        v-if="importError"
        class="notice bad"
        role="alert"
      >
        {{ importError }}
      </div>
    </ConfirmDialog>
  </div>
</template>
