<script setup lang="ts">
// One proposal: what would change, any problems, and the approve / run / reject actions.
import { computed, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Page, PreviewAction, Proposal } from '../api/types'
import { formatBytes, formatCount, formatDateTime } from '../lib/format'
import { scheduleRefresh } from '../stores/data'
import { canWrite } from '../stores/session'
import PagerBar from './PagerBar.vue'
import PathText from './PathText.vue'

const props = defineProps<{ proposal: Proposal }>()
const emit = defineEmits<{ updated: [proposal: Proposal] }>()

const router = useRouter()
const actions = ref<Page<PreviewAction>>(props.proposal.preview.actions)
const busy = ref(false)
const error = ref('')

watch(
  () => props.proposal.preview.id,
  () => {
    actions.value = props.proposal.preview.actions
  },
)

const counts = computed(() => props.proposal.preview.counts)
/** Online-only documents are left out on purpose, so they are not problems. */
const skipped = computed(() => props.proposal.preview.issues.filter((issue) => issue.code === 'native'))
const problems = computed(() => props.proposal.preview.issues.filter((issue) => issue.code !== 'native'))
const blocked = computed(() => props.proposal.preview.issues.some((issue) => issue.blocking))
const sourceChanged = computed(
  () => props.proposal.previousSourceUrl !== '' && props.proposal.previousSourceUrl !== props.proposal.sourceUrl,
)

const statusText = computed(() => {
  switch (props.proposal.status) {
    case 'pending':
      return 'Waiting for approval'
    case 'approved':
      return 'Approved, not yet run'
    case 'applied':
      return 'Already run'
    case 'rejected':
      return 'Rejected'
    default:
      return 'Out of date'
  }
})

function actionText(action: PreviewAction): string {
  if (action.action === 'download') return action.overwrites ? 'Replace' : 'Download'
  if (action.action === 'unchanged') return 'Unchanged'
  return 'Skip'
}

async function loadPage(offset: number): Promise<void> {
  error.value = ''
  try {
    actions.value = await api.previewActions(props.proposal.preview.id, { offset, limit: actions.value.limit })
  } catch (err) {
    error.value = errorMessage(err)
  }
}

async function approveAndRun(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    let current = props.proposal
    if (current.status === 'pending') {
      current = await api.approveProposal(current.id)
      emit('updated', current)
    }
    const run = await api.applyProposal(current.id)
    scheduleRefresh()
    await router.push({ name: 'run', params: { id: run.id } })
  } catch (err) {
    error.value = errorMessage(err)
    scheduleRefresh()
  } finally {
    busy.value = false
  }
}

async function reject(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    emit('updated', await api.rejectProposal(props.proposal.id))
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    busy.value = false
    scheduleRefresh()
  }
}
</script>

<template>
  <div>
    <dl class="facts panel">
      <dt>Status</dt>
      <dd>
        {{ statusText }}
        <template v-if="proposal.status === 'stale' && proposal.staleReason">
          · {{ proposal.staleReason }}
        </template>
      </dd>
      <dt>Proposed by</dt>
      <dd>{{ proposal.proposer }} · {{ formatDateTime(proposal.createdAt) }}</dd>
      <dt>Source</dt>
      <dd class="mono">
        {{ proposal.sourceUrl }}
      </dd>
      <template v-if="sourceChanged">
        <dt>Previous source</dt>
        <dd class="mono">
          {{ proposal.previousSourceUrl }}
        </dd>
      </template>
      <template v-if="proposal.issueMonth">
        <dt>Issue month</dt>
        <dd>{{ proposal.issueMonth }}</dd>
      </template>
      <dt>Destination</dt>
      <dd class="mono">
        {{ proposal.resolvedDestination }}
      </dd>
      <dt>Expires</dt>
      <dd>{{ formatDateTime(proposal.expiresAt) }}</dd>
    </dl>

    <div class="stats">
      <div class="stat">
        <b>{{ formatCount(counts.files) }}</b><span>Files to download</span>
      </div>
      <div class="stat">
        <b>{{ formatBytes(counts.bytes) }}</b><span>To download</span>
      </div>
      <div class="stat">
        <b>{{ formatCount(counts.overwrites) }}</b><span>Existing files replaced</span>
      </div>
      <div class="stat">
        <b>{{ formatCount(counts.unchanged) }}</b><span>Unchanged</span>
      </div>
      <div class="stat">
        <b>{{ counts.deletions }}</b><span>Deleted (copy only)</span>
      </div>
    </div>

    <div
      v-if="problems.length > 0"
      class="notice"
      :class="blocked ? 'bad' : 'warn'"
    >
      <strong>{{ problems.length }} {{ problems.length === 1 ? 'problem' : 'problems' }} found</strong>
      <p v-if="blocked">
        This preview cannot be approved until the problems marked “Must fix” are resolved at the source or destination. Then preview again.
      </p>
      <ul>
        <li
          v-for="(issue, index) in problems"
          :key="index"
        >
          <strong v-if="issue.blocking">Must fix: </strong>
          <span
            v-if="issue.path"
            class="mono"
          >{{ issue.path }}: </span>{{ issue.message }}
        </li>
      </ul>
    </div>
    <details
      v-if="skipped.length > 0"
      class="notice"
    >
      <summary>{{ skipped.length }} online-only {{ skipped.length === 1 ? 'document' : 'documents' }} skipped</summary>
      <ul>
        <li
          v-for="(issue, index) in skipped"
          :key="index"
        >
          <span class="mono">{{ issue.path }}: </span>{{ issue.message }}
        </li>
      </ul>
    </details>

    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>

    <div
      v-if="canWrite && (proposal.status === 'pending' || proposal.status === 'approved')"
      class="actions"
      style="margin-bottom: 1rem"
    >
      <button
        type="button"
        class="primary large"
        :disabled="busy || blocked"
        @click="approveAndRun"
      >
        {{ proposal.status === 'pending' ? 'Approve and run' : 'Run now' }}
      </button>
      <button
        v-if="proposal.status === 'pending'"
        type="button"
        :disabled="busy"
        @click="reject"
      >
        Reject
      </button>
    </div>
    <p v-else-if="proposal.runId">
      <RouterLink :to="{ name: 'run', params: { id: proposal.runId } }">Open the run</RouterLink>
    </p>

    <div class="table-wrap">
      <table class="stack">
        <thead>
          <tr>
            <th>File</th><th>Action</th><th>Reason</th><th class="num">
              Size
            </th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="item in actions.items"
            :key="item.relativePath"
          >
            <td class="path-cell mono">
              <PathText :path="item.relativePath" />
            </td>
            <td :class="item.overwrites ? 'tone-warn' : item.action === 'download' ? 'tone-info' : 'tone-muted'">
              {{ actionText(item) }}
            </td>
            <td class="wrap">
              {{ item.reason }}
            </td>
            <td class="num">
              {{ formatBytes(item.bytes) }}
            </td>
          </tr>
          <tr v-if="actions.items.length === 0">
            <td
              colspan="4"
              class="empty"
            >
              No files are listed for this preview.
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <PagerBar
      :offset="actions.offset"
      :limit="actions.limit"
      :total="actions.total"
      @change="loadPage"
    />
  </div>
</template>
