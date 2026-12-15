<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { errorMessage, newRequestId } from '../api/client'
import { api } from '../api/endpoints'
import type { Job, LoginSession, PreviewActivity } from '../api/types'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import ImportJobsDialog from '../components/ImportJobsDialog.vue'
import PathText from '../components/PathText.vue'
import {
  destinationText,
  formatDate,
  formatDateTime,
  providerText,
  runStateText,
  runStateTone,
  scheduleText,
  toDraft,
} from '../lib/format'
import { allJobs, buildJobFile, parseJobFile, saveJobFile, type JobFile } from '../lib/jobFile'
import { data, pendingApprovals, scheduleRefresh, waitForPreview } from '../stores/data'
import { canWrite } from '../stores/session'

const error = ref('')
const busyId = ref('')
const deleting = ref<Job | null>(null)
const login = ref<{ jobName: string; session: LoginSession } | null>(null)

function closeMenu(event: Event): void {
  const target = event.target
  if (target instanceof Element) target.closest('details')?.removeAttribute('open')
}

function closeAllMenus(except?: Element): void {
  for (const menu of document.querySelectorAll('details.menu[open]')) {
    if (menu !== except) menu.removeAttribute('open')
  }
}

function onOutsidePress(event: Event): void {
  const target = event.target
  closeAllMenus(target instanceof Element ? (target.closest('details.menu') ?? undefined) : undefined)
}

function onViewportChange(): void {
  closeAllMenus()
}

/**
 * The table scrolls sideways, which would clip a menu positioned inside it. When a row
 * menu opens, pin its panel to the viewport next to its button instead, above the button
 * if there is no room below.
 */
function placeMenu(event: Event): void {
  const menu = event.target
  if (!(menu instanceof HTMLDetailsElement) || !menu.open) return
  closeAllMenus(menu)
  const button = menu.querySelector('summary')
  const panel = menu.querySelector<HTMLElement>(':scope > div')
  if (!button || !panel) return
  const at = button.getBoundingClientRect()
  const gap = 4
  panel.style.position = 'fixed'
  panel.style.right = `${Math.max(8, window.innerWidth - at.right)}px`
  panel.style.left = 'auto'
  const height = panel.offsetHeight
  const below = at.bottom + gap
  const fitsBelow = below + height <= window.innerHeight - 8
  panel.style.top = `${fitsBelow ? below : Math.max(8, at.top - gap - height)}px`
}

onMounted(() => {
  document.addEventListener('pointerdown', onOutsidePress)
  window.addEventListener('resize', onViewportChange)
  // Capture, so scrolling inside the page content or the table also closes the menu.
  window.addEventListener('scroll', onViewportChange, true)
})
onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', onOutsidePress)
  window.removeEventListener('resize', onViewportChange)
  window.removeEventListener('scroll', onViewportChange, true)
})

async function act(job: Job, work: () => Promise<unknown>): Promise<void> {
  busyId.value = job.id
  error.value = ''
  try {
    await work()
  } catch (err) {
    error.value = `${job.name}: ${errorMessage(err)}`
  } finally {
    busyId.value = ''
    scheduleRefresh()
  }
}

/** Jobs started here that are still being planned. Other rows stay usable meanwhile. */
const starting = ref<string[]>([])

function activityOf(job: Job): PreviewActivity | undefined {
  return data.previews.find((preview) => preview.jobId === job.id)
}

async function run(job: Job): Promise<void> {
  const requestId = newRequestId()
  starting.value.push(job.id)
  error.value = ''
  try {
    await waitForPreview(job.id, () => api.runJob(job.id, job.revision, requestId))
  } catch (err) {
    error.value = `${job.name}: ${errorMessage(err)}`
  } finally {
    starting.value = starting.value.filter((id) => id !== job.id)
    scheduleRefresh()
  }
}

const fileInput = ref<HTMLInputElement | null>(null)
const importing = ref<{ fileName: string; file: JobFile } | null>(null)
const exporting = ref(false)
const notice = ref('')

async function exportJobs(only: Job | null, event?: Event): Promise<void> {
  if (event) closeMenu(event)
  exporting.value = true
  error.value = ''
  notice.value = ''
  try {
    saveJobFile(await buildJobFile(only ? [only] : await allJobs()))
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    exporting.value = false
  }
}

async function fileChosen(event: Event): Promise<void> {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  error.value = ''
  notice.value = ''
  try {
    importing.value = { fileName: file.name, file: parseJobFile(await file.text()) }
  } catch (err) {
    error.value = errorMessage(err)
  }
}

function imported(summary: string): void {
  importing.value = null
  notice.value = summary
  scheduleRefresh()
}

function setEnabled(job: Job, enabled: boolean, event: Event): Promise<void> {
  closeMenu(event)
  return act(job, () => api.updateJob(job.id, job.revision, { ...toDraft(job), enabled }))
}

function startLogin(job: Job): Promise<void> {
  const ruleId = job.web?.ruleId
  if (!ruleId) return Promise.resolve()
  return act(job, async () => {
    login.value = { jobName: job.name, session: await api.startWebLogin(ruleId) }
  })
}

function askDelete(job: Job, event: Event): void {
  closeMenu(event)
  deleting.value = job
}

async function confirmDelete(): Promise<void> {
  const job = deleting.value
  if (!job) return
  await act(job, () => api.deleteJob(job.id, job.revision))
  deleting.value = null
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1>Jobs</h1>
        <p>Downloads continue when this window is closed.</p>
      </div>
      <div
        v-if="canWrite"
        class="actions"
      >
        <button
          type="button"
          class="large"
          @click="fileInput?.click()"
        >
          Import…
        </button>
        <input
          ref="fileInput"
          type="file"
          accept=".json,application/json"
          hidden
          @change="fileChosen"
        >
        <button
          v-if="data.jobs.length > 0"
          type="button"
          class="large"
          :disabled="exporting"
          @click="exportJobs(null)"
        >
          {{ exporting ? 'Exporting…' : 'Export all' }}
        </button>
        <RouterLink
          class="button primary large"
          to="/jobs/new"
        >+ Add job</RouterLink>
      </div>
    </div>

    <div
      v-if="pendingApprovals > 0"
      class="band"
    >
      <span>{{ pendingApprovals }} {{ pendingApprovals === 1 ? 'approval needs' : 'approvals need' }} your review</span>
      <RouterLink
        class="button amber"
        to="/inbox"
      >Open inbox</RouterLink>
    </div>

    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>
    <div
      v-if="notice"
      class="notice ok"
      role="status"
    >
      {{ notice }}
    </div>

    <div
      v-if="login"
      class="notice warn"
    >
      Sign-in page for {{ login.jobName }} is ready until {{ formatDateTime(login.session.expiresAt) }}.
      <a
        :href="login.session.url"
        target="_blank"
        rel="noopener noreferrer"
      >Open the sign-in page</a>
      <button
        type="button"
        class="link"
        style="margin-left: 1rem"
        @click="login = null"
      >
        Dismiss
      </button>
    </div>

    <div class="table-wrap">
      <table class="stack jobs">
        <thead>
          <tr><th>Job</th><th>Destination</th><th>Schedule</th><th>Last run</th><th>Actions</th></tr>
        </thead>
        <tbody>
          <tr
            v-for="job in data.jobs"
            :key="job.id"
          >
            <td>
              <div class="name">
                {{ job.name }}
              </div>
              <div class="sub">
                {{ providerText(job) }}<template v-if="!job.enabled">
                  · Disabled
                </template>
              </div>
            </td>
            <td class="path-cell">
              <PathText :path="destinationText(job, data.config)" />
            </td>
            <td class="nowrap">
              {{ scheduleText(job.schedule) }}
              <div
                v-if="job.enabled && job.nextRunAt"
                class="sub"
              >
                Next {{ formatDateTime(job.nextRunAt) }}
              </div>
            </td>
            <td>
              <span
                v-if="activityOf(job)"
                role="status"
              >{{ activityOf(job)?.phase }}…</span>
              <span
                v-else-if="job.needsLogin"
                class="tone-warn"
              >Sign-in required</span>
              <RouterLink
                v-else-if="job.lastRun"
                class="nowrap"
                :class="'tone-' + runStateTone(job.lastRun.state)"
                :to="{ name: 'run', params: { id: job.lastRun.id } }"
              >
                {{ runStateText(job.lastRun.state) }} · {{ formatDate(job.lastRun.finishedAt ?? job.lastRun.createdAt) }}
              </RouterLink>
              <span
                v-else
                class="tone-muted"
              >Never run</span>
            </td>
            <td>
              <div class="actions">
                <RouterLink
                  class="button"
                  :to="{ name: 'job-preview', params: { id: job.id } }"
                >Preview</RouterLink>
                <template v-if="canWrite">
                  <button
                    v-if="job.needsLogin && job.web"
                    type="button"
                    class="primary"
                    :disabled="busyId === job.id"
                    @click="startLogin(job)"
                  >
                    Sign in
                  </button>
                  <button
                    v-else
                    type="button"
                    class="primary"
                    :disabled="busyId === job.id || starting.includes(job.id) || !!activityOf(job)"
                    @click="run(job)"
                  >
                    {{ starting.includes(job.id) ? 'Starting…' : 'Run' }}
                  </button>
                  <details
                    class="menu"
                    @toggle="placeMenu"
                  >
                    <summary :aria-label="'More actions for ' + job.name">
                      •••
                    </summary>
                    <div>
                      <RouterLink :to="{ name: 'job-edit', params: { id: job.id } }">
                        Edit
                      </RouterLink>
                      <RouterLink :to="{ name: 'history', query: { job: job.id } }">
                        Run history
                      </RouterLink>
                      <RouterLink
                        v-if="job.provider === 'web'"
                        :to="{ name: 'job-fetched', params: { id: job.id } }"
                      >
                        Fetched items
                      </RouterLink>
                      <button
                        type="button"
                        :disabled="job.sourceUrlRedacted"
                        @click="setEnabled(job, !job.enabled, $event)"
                      >
                        {{ job.enabled ? 'Disable' : 'Enable' }}
                      </button>
                      <button
                        type="button"
                        :disabled="exporting"
                        @click="exportJobs(job, $event)"
                      >
                        Export to a file
                      </button>
                      <button
                        type="button"
                        @click="askDelete(job, $event)"
                      >
                        Delete…
                      </button>
                    </div>
                  </details>
                </template>
              </div>
            </td>
          </tr>
          <tr v-if="data.loaded && data.jobs.length === 0">
            <td
              colspan="5"
              class="empty"
            >
              No jobs yet.
              <template v-if="canWrite">
                Use Add job to set up the first download.
              </template>
            </td>
          </tr>
          <tr v-if="!data.loaded">
            <td
              colspan="5"
              class="empty"
            >
              Loading…
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <p
      v-if="data.jobsTotal > data.jobs.length"
      class="footnote"
    >
      Showing {{ data.jobs.length }} of {{ data.jobsTotal }} jobs.
    </p>
    <p class="footnote">
      Copy only · Files are verified before replacement
    </p>

    <ImportJobsDialog
      v-if="importing"
      :file-name="importing.fileName"
      :file="importing.file"
      @cancel="importing = null"
      @done="imported"
    />
    <ConfirmDialog
      v-if="deleting"
      title="Delete this job?"
      :message="`“${deleting.name}” and its schedule will be removed. Files already downloaded stay where they are.`"
      confirm-label="Delete job"
      :busy="busyId === deleting.id"
      @confirm="confirmDelete"
      @cancel="deleting = null"
    />
  </div>
</template>
