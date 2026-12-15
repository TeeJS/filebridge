<script setup lang="ts">
// Everything that is waiting for a person: approvals, sign-ins and failed runs.
import { computed, ref } from 'vue'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Account, InboxItem, LoginSession, Proposal, RecoveryIssue } from '../api/types'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import ProposalPanel from '../components/ProposalPanel.vue'
import { formatBytes, formatCount, formatDateTime, runStateText } from '../lib/format'
import { data, refresh, scheduleRefresh } from '../stores/data'
import { canWrite } from '../stores/session'

const openId = ref('')
const error = ref('')
const login = ref<{ accountId: string; session: LoginSession } | null>(null)
const busy = ref(false)
const reviewing = ref<RecoveryIssue | null>(null)
const reviewConfirmed = ref(false)
const reviewBusy = ref(false)
const reviewError = ref('')
const reviewStatus = ref('')

const proposals = computed(() => data.inbox?.proposals ?? [])
const signIns = computed(() => data.inbox?.signIns ?? [])
const failures = computed(() => data.inbox?.failures ?? [])
const recoveries = computed(() => data.inbox?.recoveries ?? [])
const nothing = computed(
  () =>
    data.inbox !== null &&
    proposals.value.length === 0 &&
    signIns.value.length === 0 &&
    failures.value.length === 0 &&
    recoveries.value.length === 0,
)

const read = computed(() => new Set(data.inbox?.read ?? []))
const markable = computed<InboxItem[]>(() => [
  ...proposals.value.map((proposal): InboxItem => ({ kind: 'proposal', id: proposal.id })),
  ...failures.value.map((run): InboxItem => ({ kind: 'run', id: run.id })),
])
const unread = computed(() => markable.value.filter((item) => !isRead(item.kind, item.id)))
/** What Clear all will remove, fixed when the question is asked. */
const clearing = ref<{ proposalIds: string[]; failures: number; failuresThrough?: string } | null>(null)
const clearError = ref('')

function isRead(kind: InboxItem['kind'], id: string): boolean {
  return read.value.has(`${kind}:${id}`)
}

async function mark(action: 'read' | 'unread' | 'dismiss', items: InboxItem[]): Promise<void> {
  if (items.length === 0) return
  busy.value = true
  error.value = ''
  try {
    await api.markInbox(action, items)
    await refresh()
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    busy.value = false
  }
}

/** Opening an entry reads it. Failing to record that must not get in the way. */
function markOpened(kind: InboxItem['kind'], id: string): void {
  if (!canWrite.value || isRead(kind, id)) return
  api.markInbox('read', [{ kind, id }]).then(scheduleRefresh, () => undefined)
}

function review(proposal: Proposal): void {
  openId.value = openId.value === proposal.id ? '' : proposal.id
  if (openId.value) markOpened('proposal', proposal.id)
}

function askClear(): void {
  const ended = failures.value.map((run) => run.finishedAt ?? run.createdAt).sort((a, b) => Date.parse(b) - Date.parse(a))
  clearError.value = ''
  clearing.value = {
    proposalIds: proposals.value.map((proposal) => proposal.id),
    failures: ended.length,
    ...(ended[0] ? { failuresThrough: ended[0] } : {}),
  }
}

async function clearAll(): Promise<void> {
  const plan = clearing.value
  if (!plan || busy.value) return
  busy.value = true
  clearError.value = ''
  try {
    await api.clearInbox({ proposalIds: plan.proposalIds, ...(plan.failuresThrough ? { failuresThrough: plan.failuresThrough } : {}) })
    clearing.value = null
    await refresh()
  } catch (err) {
    clearError.value = errorMessage(err)
  } finally {
    busy.value = false
  }
}

function rootLabel(rootId: string): string {
  return data.config?.roots.find((root) => root.id === rootId)?.label ?? rootId
}

function jobName(proposal: Proposal): string {
  return data.jobs.find((j) => j.id === proposal.jobId)?.name ?? 'Job'
}

async function startLogin(account: Account): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    login.value = { accountId: account.id, session: await api.startWebLogin(account.id) }
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    busy.value = false
  }
}

function openRecovery(item: RecoveryIssue): void {
  reviewing.value = item
  reviewConfirmed.value = false
  reviewError.value = ''
  reviewStatus.value = ''
}

async function recordReview(): Promise<void> {
  const item = reviewing.value
  if (!item || !reviewConfirmed.value || reviewBusy.value) return
  reviewBusy.value = true
  reviewError.value = ''
  try {
    await api.reviewRecovery(item.id, item.version)
    reviewing.value = null
    reviewStatus.value = 'Review recorded. Files were left in place. Storage availability has not changed.'
  } catch (err) {
    reviewError.value = errorMessage(err)
  } finally {
    reviewBusy.value = false
    scheduleRefresh()
  }
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1>Inbox</h1>
        <p>Items that are waiting for you.</p>
      </div>
      <div
        v-if="canWrite && markable.length > 0"
        class="actions"
      >
        <button
          type="button"
          :disabled="busy || unread.length === 0"
          @click="mark('read', unread)"
        >
          Mark all read
        </button>
        <button
          type="button"
          :disabled="busy"
          @click="askClear"
        >
          Clear all…
        </button>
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
      v-if="reviewStatus"
      class="notice"
      role="status"
    >
      {{ reviewStatus }}
    </div>
    <div
      v-if="!data.inbox"
      class="empty"
    >
      Loading…
    </div>
    <div
      v-else-if="nothing"
      class="panel empty"
    >
      Nothing needs your attention.
    </div>

    <section v-if="proposals.length > 0">
      <h2>Approvals</h2>
      <div
        v-for="proposal in proposals"
        :key="proposal.id"
        class="panel"
      >
        <div
          class="page-head"
          style="margin-bottom: 0"
        >
          <div>
            <div :class="{ name: !isRead('proposal', proposal.id) }">
              <span
                v-if="!isRead('proposal', proposal.id)"
                class="dot warn"
                role="img"
                aria-label="Unread"
              />{{ jobName(proposal) }}
            </div>
            <div class="sub">
              {{ formatCount(proposal.preview.counts.files) }} files · {{ formatBytes(proposal.preview.counts.bytes) }} ·
              proposed by {{ proposal.proposer }} · {{ formatDateTime(proposal.createdAt) }}
            </div>
          </div>
          <div class="actions">
            <button
              type="button"
              :aria-expanded="openId === proposal.id"
              @click="review(proposal)"
            >
              {{ openId === proposal.id ? 'Hide' : 'Review' }}
            </button>
            <template v-if="canWrite">
              <button
                type="button"
                :disabled="busy"
                @click="mark(isRead('proposal', proposal.id) ? 'unread' : 'read', [{ kind: 'proposal', id: proposal.id }])"
              >
                {{ isRead('proposal', proposal.id) ? 'Mark unread' : 'Mark read' }}
              </button>
              <button
                type="button"
                title="Rejects this preview and removes it from the Inbox"
                :disabled="busy"
                @click="mark('dismiss', [{ kind: 'proposal', id: proposal.id }])"
              >
                Reject
              </button>
            </template>
          </div>
        </div>
        <div
          v-if="openId === proposal.id"
          style="margin-top: 1rem"
        >
          <ProposalPanel
            :proposal="proposal"
            @updated="scheduleRefresh()"
          />
        </div>
      </div>
    </section>

    <section v-if="signIns.length > 0">
      <h2>Sign-ins needed</h2>
      <div
        v-for="account in signIns"
        :key="account.id"
        class="panel"
      >
        <div
          class="page-head"
          style="margin-bottom: 0"
        >
          <div>
            <div class="name">
              {{ account.label }}
            </div>
            <div class="sub">
              {{ account.message ?? 'The site sign-in has ended.' }}
            </div>
          </div>
          <template v-if="canWrite">
            <button
              v-if="account.provider === 'web'"
              type="button"
              class="primary"
              :disabled="busy"
              @click="startLogin(account)"
            >
              Start sign-in
            </button>
            <RouterLink
              v-else
              class="button primary"
              to="/accounts"
            >Open accounts</RouterLink>
          </template>
        </div>
        <p
          v-if="login && login.accountId === account.id"
          style="margin: 0.75rem 0 0"
        >
          <a
            :href="login.session.url"
            target="_blank"
            rel="noopener noreferrer"
          >Open the sign-in page</a>
          <span class="sub"> · ready until {{ formatDateTime(login.session.expiresAt) }}</span>
        </p>
      </div>
    </section>

    <section v-if="failures.length > 0">
      <h2>Failed runs</h2>
      <div class="table-wrap">
        <table class="stack">
          <thead>
            <tr>
              <th>Job</th><th>When</th><th>Result</th><th>Reason</th><th v-if="canWrite">
                Actions
              </th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="run in failures"
              :key="run.id"
            >
              <td>
                <span
                  v-if="!isRead('run', run.id)"
                  class="dot warn"
                  role="img"
                  aria-label="Unread"
                /><RouterLink
                  :to="{ name: 'run', params: { id: run.id } }"
                  @click="markOpened('run', run.id)"
                >{{ run.jobName }}</RouterLink>
              </td>
              <td>{{ formatDateTime(run.finishedAt ?? run.createdAt) }}</td>
              <td class="tone-bad">
                {{ runStateText(run.state) }}
              </td>
              <td class="wrap">
                {{ run.error ?? '' }}
              </td>
              <td v-if="canWrite">
                <div class="actions">
                  <button
                    type="button"
                    :disabled="busy"
                    @click="mark(isRead('run', run.id) ? 'unread' : 'read', [{ kind: 'run', id: run.id }])"
                  >
                    {{ isRead('run', run.id) ? 'Mark unread' : 'Mark read' }}
                  </button>
                  <button
                    type="button"
                    :disabled="busy"
                    @click="mark('dismiss', [{ kind: 'run', id: run.id }])"
                  >
                    Dismiss
                  </button>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <section v-if="recoveries.length > 0">
      <h2>Files kept for review</h2>
      <p class="sub">
        These journal records need your review after an interruption, a storage change or a restore.
        Stop active work and inspect the named files outside FileBridge. Their names do not prove they still exist.
      </p>
      <div class="table-wrap">
        <table class="stack">
          <thead>
            <tr>
              <th>File</th><th>What happened</th><th>When</th><th>Run</th><th v-if="canWrite">
                Review
              </th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="item in recoveries"
              :key="item.id"
            >
              <td class="wrap mono">
                {{ rootLabel(item.rootId) }}/{{ item.relativePath }}
              </td>
              <td class="wrap">
                {{ item.message }}
              </td>
              <td>{{ formatDateTime(item.updatedAt) }}</td>
              <td><RouterLink :to="{ name: 'run', params: { id: item.runId } }">Open run</RouterLink></td>
              <td v-if="canWrite">
                <button
                  type="button"
                  @click="openRecovery(item)"
                >
                  Review files
                </button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
    <ConfirmDialog
      v-if="clearing"
      title="Clear the Inbox?"
      message="Failed runs stay in History and no files are changed. Sign-ins and files kept for review stay here until they are done."
      confirm-label="Clear all"
      cancel-label="Go back"
      :busy="busy"
      @cancel="clearing = null"
      @confirm="clearAll"
    >
      <ul>
        <li v-if="clearing.proposalIds.length > 0">
          {{ clearing.proposalIds.length }} waiting {{ clearing.proposalIds.length === 1 ? 'preview' : 'previews' }} will be <strong>rejected</strong>. Nothing from them is downloaded; run the job again for a new one.
        </li>
        <li v-if="clearing.failures > 0">
          {{ clearing.failures }} failed {{ clearing.failures === 1 ? 'run' : 'runs' }} will be removed from the Inbox.
        </li>
      </ul>
      <div
        v-if="clearError"
        class="notice bad"
        role="alert"
      >
        {{ clearError }}
      </div>
    </ConfirmDialog>
    <ConfirmDialog
      v-if="reviewing"
      title="Record recovery review"
      message="This removes the Inbox entry and keeps its audit history. It changes no files and does not make an unavailable storage location available."
      confirm-label="Record review"
      cancel-label="Go back"
      confirm-tone="primary"
      :confirm-disabled="!reviewConfirmed"
      :busy="reviewBusy"
      @cancel="reviewing = null"
      @confirm="recordReview"
    >
      <dl class="facts">
        <dt>Storage</dt><dd>{{ rootLabel(reviewing.rootId) }}</dd>
        <dt>Final path</dt><dd class="mono">
          {{ reviewing.relativePath }}
        </dd>
      </dl>
      <p>{{ reviewing.message }}</p>
      <p class="sub">
        Journal-owned candidate names; presence and contents have not been checked:
      </p>
      <ul class="mono">
        <li
          v-for="path in reviewing.artifactPaths"
          :key="path"
        >
          {{ path }}
        </li>
      </ul>
      <p class="sub">
        Preserve current and prior bytes until you decide what belongs where. Never delete files by matching a name prefix. Storage that is unavailable still needs deliberate offline review and restart.
      </p>
      <label class="check">
        <input
          v-model="reviewConfirmed"
          type="checkbox"
          :disabled="reviewBusy"
        >
        I have reviewed these files outside FileBridge.
      </label>
      <div
        v-if="reviewError"
        class="notice bad"
        role="alert"
      >
        {{ reviewError }}
      </div>
    </ConfirmDialog>
  </div>
</template>
