<script setup lang="ts">
// Everything that is waiting for a person: approvals, sign-ins and failed runs.
import { computed, ref } from 'vue'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Account, LoginSession, Proposal } from '../api/types'
import ProposalPanel from '../components/ProposalPanel.vue'
import { formatBytes, formatCount, formatDateTime, runStateText } from '../lib/format'
import { data, scheduleRefresh } from '../stores/data'
import { canWrite } from '../stores/session'

const openId = ref('')
const error = ref('')
const login = ref<{ accountId: string; session: LoginSession } | null>(null)
const busy = ref(false)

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
        An interrupted download left these in a state FileBridge will not settle by itself. Nothing was deleted: the earlier file and
        the new one are both still on disk. They stay listed here until they are resolved.
      </p>
      <div class="table-wrap">
        <table class="stack">
          <thead><tr><th>File</th><th>What happened</th><th>When</th><th>Run</th></tr></thead>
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
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </div>
</template>
