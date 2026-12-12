<script setup lang="ts">
// Everything that is waiting for a person: approvals, sign-ins and failed runs.
import { computed, ref } from 'vue'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Account, LoginSession, Proposal, RecoveryIssue } from '../api/types'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import ProposalPanel from '../components/ProposalPanel.vue'
import { formatBytes, formatCount, formatDateTime, runStateText } from '../lib/format'
import { data, scheduleRefresh } from '../stores/data'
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
            <div class="name">
              {{ jobName(proposal) }}
            </div>
            <div class="sub">
              {{ formatCount(proposal.preview.counts.files) }} files · {{ formatBytes(proposal.preview.counts.bytes) }} ·
              proposed by {{ proposal.proposer }} · {{ formatDateTime(proposal.createdAt) }}
            </div>
          </div>
          <button
            type="button"
            :aria-expanded="openId === proposal.id"
            @click="openId = openId === proposal.id ? '' : proposal.id"
          >
            {{ openId === proposal.id ? 'Hide' : 'Review' }}
          </button>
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
          <thead><tr><th>Job</th><th>When</th><th>Result</th><th>Reason</th></tr></thead>
          <tbody>
            <tr
              v-for="run in failures"
              :key="run.id"
            >
              <td><RouterLink :to="{ name: 'run', params: { id: run.id } }">{{ run.jobName }}</RouterLink></td>
              <td>{{ formatDateTime(run.finishedAt ?? run.createdAt) }}</td>
              <td class="tone-bad">
                {{ runStateText(run.state) }}
              </td>
              <td class="wrap">
                {{ run.error ?? '' }}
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
