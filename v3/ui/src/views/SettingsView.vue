<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { errorFields, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { AgentCredential, CredentialDraft, SiteRule } from '../api/types'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import FilterGroupsPanel from '../components/FilterGroupsPanel.vue'
import SignInPanel from '../components/SignInPanel.vue'
import { formatDate, formatDateTime } from '../lib/format'
import { data, scheduleRefresh } from '../stores/data'
import { canWrite, session } from '../stores/session'

const error = ref('')
const notice = ref('')
const busy = ref(false)

const route = useRoute()
const TABS = [
  { id: 'general', label: 'General', ownerOnly: false },
  { id: 'sign-in', label: 'Your sign-in', ownerOnly: true },
  { id: 'agents', label: 'Agents', ownerOnly: true },
  { id: 'rules', label: 'Site rules', ownerOnly: false },
  { id: 'patterns', label: 'Pattern groups', ownerOnly: false },
  { id: 'notifications', label: 'Notifications', ownerOnly: true },
]
const tabs = computed(() => TABS.filter((choice) => canWrite.value || !choice.ownerOnly))
/** Kept in the address, so a reload or a bookmark comes back to the same tab. */
const tab = computed(() => tabs.value.find((choice) => choice.id === route.query.tab)?.id ?? 'general')
watch(tab, () => {
  // A message belongs to the tab where it came up.
  error.value = ''
  notice.value = ''
})

const timeZone = ref('')
const webhookUrl = ref('')
/** Zero until the saved values have been read. */
const limits = reactive({ maxScans: 0, maxRuns: 0, previewHours: 0 })

const credentials = ref<AgentCredential[]>([])
const rules = ref<SiteRule[]>([])
const revoking = ref<AgentCredential | null>(null)
const newToken = ref<{ name: string; token: string } | null>(null)
const draft = reactive({ name: '', scopes: [] as string[], jobIds: [] as string[], allJobs: false, expires: '' })
// A token is never given every job by leaving boxes empty; that has to be chosen.
const jobsChosen = computed(() => draft.allJobs || draft.jobIds.length > 0)

async function run(work: () => Promise<void>): Promise<void> {
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    await work()
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    busy.value = false
    scheduleRefresh()
  }
}

const editingRule = ref<SiteRule | null>(null)
const ruleText = ref('')
const ruleError = ref('')

/** True while the form is for a rule that does not exist yet. */
const addingRule = ref(false)
const newRuleId = ref('')
/** Parts of the definition the engine refused, as it names them. */
const ruleFields = ref<string[]>([])
const ruleFormOpen = computed(() => addingRule.value || editingRule.value !== null)

// The engine's own rule for an ID. "google" is the Drive account and can never be a site rule.
const RULE_ID = /^[a-z0-9][a-z0-9-]{1,39}$/

/**
 * The shape of a rule with nothing filled in. It is deliberately not usable as it
 * stands: every address, host and selector is empty, and the engine refuses it until
 * the owner has entered the real ones for the site.
 */
const RULE_TEMPLATE = {
  protocol: 1,
  name: '',
  hosts: [],
  auth: { loginUrl: '', signedInSelector: '', loggedOutUrlIncludes: [] },
  listing: { itemSelector: '' },
  item: { prepare: [], download: { by: 'role', role: 'link', name: '' } },
  pathPattern: '{site}/{yyyy}-{mm}/{item}',
}

function closeRuleForm(): void {
  addingRule.value = false
  editingRule.value = null
  ruleError.value = ''
  ruleFields.value = []
}

function addRule(): void {
  closeRuleForm()
  newRuleId.value = ''
  ruleText.value = JSON.stringify(RULE_TEMPLATE, null, 2)
  addingRule.value = true
}

async function editRule(rule: SiteRule): Promise<void> {
  closeRuleForm()
  await run(async () => {
    const loaded = await api.ruleDefinition(rule.id)
    ruleText.value = JSON.stringify(loaded.definition, null, 2)
    editingRule.value = rule
  })
}

function newRuleIdProblem(id: string): string {
  if (!RULE_ID.test(id)) {
    return 'Use 2 to 40 characters: lower-case letters, digits and hyphens, starting with a letter or digit.'
  }
  if (id === 'google' || id === 'onedrive') return `“${id}” is reserved for that account.`
  if (rules.value.some((rule) => rule.id === id)) return 'A rule with this ID already exists. Edit that rule instead.'
  return ''
}

async function saveRule(): Promise<void> {
  const rule = editingRule.value
  const adding = addingRule.value
  if (!rule && !adding) return
  ruleError.value = ''
  ruleFields.value = []
  const ruleId = rule ? rule.id : newRuleId.value.trim()
  if (!rule) {
    const problem = newRuleIdProblem(ruleId)
    if (problem !== '') {
      ruleError.value = `${problem} Nothing was saved.`
      return
    }
  }
  let parsed: unknown
  try {
    parsed = JSON.parse(ruleText.value)
  } catch {
    ruleError.value = 'This is not valid JSON. Nothing was saved.'
    return
  }
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    ruleError.value = 'A rule must be a JSON object. Nothing was saved.'
    return
  }
  // The ID is fixed by the field above (or by the rule being edited), never by the text.
  const written = (parsed as { id?: unknown }).id
  if (written !== undefined && written !== '' && written !== ruleId) {
    ruleError.value = `The definition's "id" must be "${ruleId}" or left out. Nothing was saved.`
    return
  }
  const definition: object = { ...parsed, id: ruleId }
  await run(async () => {
    let saved: SiteRule
    try {
      saved = await api.saveRule(ruleId, definition)
    } catch (err) {
      // Shown beside the editor, with the parts the engine refused; nothing was saved.
      ruleError.value = `${errorMessage(err)} Nothing was saved.`
      ruleFields.value = Object.keys(errorFields(err))
        .map((field) => field.replace(/^definition\.?/, ''))
        .filter((field) => field !== '')
        .sort()
      return
    }
    await loadLists()
    if (saved.valid) {
      closeRuleForm()
      notice.value = adding
        ? `Rule “${saved.name}” added. Sign in to the site from Accounts before using it in a job.`
        : `Rule “${saved.name}” saved.`
    } else {
      // It exists now, so further changes are edits of that rule.
      addingRule.value = false
      editingRule.value = saved
      ruleError.value = saved.message ?? 'The rule was saved but is not valid.'
    }
  })
}

async function loadLists(): Promise<void> {
  try {
    rules.value = await api.rules()
    if (canWrite.value) credentials.value = await api.credentials()
  } catch (err) {
    error.value = errorMessage(err)
  }
}

function saveTimeZone(): Promise<void> {
  return run(async () => {
    await api.patchConfig({ timeZone: timeZone.value.trim() })
    notice.value = 'Time zone saved.'
  })
}

function saveLimits(): Promise<void> {
  return run(async () => {
    await api.patchConfig({ ...limits })
    notice.value = 'Limits saved.'
  })
}

function togglePaused(): Promise<void> {
  const paused = data.config?.schedulesPaused === true
  return run(async () => {
    await api.patchConfig({ schedulesPaused: !paused })
  })
}

function saveWebhook(): Promise<void> {
  return run(async () => {
    await api.patchConfig({ webhookUrl: webhookUrl.value.trim() })
    webhookUrl.value = ''
    notice.value = 'Notification address saved.'
  })
}

function testNotification(): Promise<void> {
  return run(async () => {
    await api.testNotification()
    notice.value = 'Test notification sent.'
  })
}

function disableWebhook(): Promise<void> {
  return run(async () => {
    await api.patchConfig({ webhookUrl: '' })
    webhookUrl.value = ''
    notice.value = 'Notifications disabled.'
  })
}

function createCredential(): Promise<void> {
  return run(async () => {
    if (!jobsChosen.value) throw new Error('Choose the jobs this token may use, or tick All jobs.')
    const body: CredentialDraft = {
      name: draft.name.trim(),
      scopes: [...draft.scopes],
      jobIds: draft.allJobs ? [] : [...draft.jobIds],
      allJobs: draft.allJobs,
    }
    if (draft.expires !== '') body.expiresAt = new Date(`${draft.expires}T23:59:59`).toISOString()
    const created = await api.createCredential(body)
    newToken.value = { name: created.credential.name, token: created.token }
    draft.name = ''
    draft.scopes = []
    draft.jobIds = []
    draft.allJobs = false
    draft.expires = ''
    await loadLists()
  })
}

async function revoke(): Promise<void> {
  const target = revoking.value
  if (!target) return
  await run(async () => {
    await api.revokeCredential(target.id)
    await loadLists()
  })
  revoking.value = null
}

function syncConfig(): void {
  const config = data.config
  if (!config) return
  if (timeZone.value === '') timeZone.value = config.timeZone
  if (limits.maxRuns === 0) {
    limits.maxScans = config.maxScans
    limits.maxRuns = config.maxRuns
    limits.previewHours = config.previewHours
  }
}

watch(() => data.tick, syncConfig)
onMounted(() => {
  syncConfig()
  void loadLists()
})
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>Settings</h1>
    </div>

    <div
      v-if="notice"
      class="notice ok"
      role="status"
    >
      {{ notice }}
    </div>
    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>
    <div
      v-if="!data.config"
      class="empty"
    >
      Loading…
    </div>

    <template v-if="data.config">
      <nav
        class="tabs"
        aria-label="Settings sections"
      >
        <RouterLink
          v-for="choice in tabs"
          :key="choice.id"
          :to="{ name: 'settings', query: { tab: choice.id } }"
          replace
          :class="{ current: tab === choice.id }"
          :aria-current="tab === choice.id ? 'page' : undefined"
        >
          {{ choice.label }}
        </RouterLink>
      </nav>

      <section
        v-show="tab === 'general'"
        class="panel"
      >
        <h2>This installation</h2>
        <dl class="facts">
          <dt>Version</dt>
          <dd>{{ data.config.version }}</dd>
          <dt>Instance</dt>
          <dd class="mono">
            {{ data.config.instanceId }}
          </dd>
          <dt>Signed in as</dt>
          <dd>{{ session.info?.name }} ({{ session.info?.role }})</dd>
          <dt>Deleting files</dt>
          <dd>Off. FileBridge only copies; it never deletes at the destination.</dd>
          <dt>Browser worker</dt>
          <dd>{{ data.config.workerAvailable ? 'Running' : 'Not running' }}</dd>
        </dl>
      </section>

      <section
        v-show="tab === 'general'"
        class="panel"
      >
        <h2>Storage locations</h2>
        <p class="sub">
          Set when FileBridge is deployed. Jobs can only write inside these.
        </p>
        <dl
          v-if="data.config.roots.length > 0"
          class="facts"
        >
          <template
            v-for="root in data.config.roots"
            :key="root.id"
          >
            <dt>{{ root.label }}</dt>
            <dd>
              <span class="mono">{{ root.path }}</span>
              <div
                v-if="root.available === false"
                class="tone-bad"
              >
                Cannot be used: {{ root.reason ?? 'the engine reported this location as unavailable.' }}
              </div>
            </dd>
          </template>
        </dl>
        <p
          v-else
          class="tone-warn"
        >
          No storage locations are configured.
        </p>
      </section>

      <section
        v-show="tab === 'general'"
        class="panel"
      >
        <h2>Schedules</h2>
        <p>{{ data.config.schedulesPaused ? 'Schedules are paused. Jobs run only when started by hand.' : 'Schedules are running.' }}</p>
        <div
          v-if="canWrite"
          class="actions"
          style="margin-bottom: 1rem"
        >
          <button
            type="button"
            :disabled="busy"
            @click="togglePaused"
          >
            {{ data.config.schedulesPaused ? 'Resume schedules' : 'Pause all schedules' }}
          </button>
        </div>
        <form
          class="form"
          @submit.prevent="saveTimeZone"
        >
          <div class="field">
            <label for="set-tz">Default time zone</label>
            <input
              id="set-tz"
              v-model="timeZone"
              type="text"
              spellcheck="false"
              :disabled="!canWrite"
              style="max-width: 20rem"
            >
            <span class="hint">An IANA name such as America/Denver.</span>
          </div>
          <div
            v-if="canWrite"
            class="actions"
          >
            <button
              type="submit"
              :disabled="busy"
            >
              Save time zone
            </button>
          </div>
        </form>
      </section>

      <section
        v-show="tab === 'general'"
        class="panel"
      >
        <h2>Work at once</h2>
        <form
          class="form"
          @submit.prevent="saveLimits"
        >
          <div class="field">
            <label for="set-scans">Max scans</label>
            <input
              id="set-scans"
              v-model.number="limits.maxScans"
              type="number"
              required
              min="1"
              max="10"
              step="1"
              :disabled="!canWrite"
              style="max-width: 8rem"
            >
            <span class="hint">Previews and the scans that Run starts with. Further ones wait for their turn. A scheduled scan has a place of its own.</span>
          </div>
          <div class="field">
            <label for="set-runs">Max runs</label>
            <input
              id="set-runs"
              v-model.number="limits.maxRuns"
              type="number"
              required
              min="1"
              max="10"
              step="1"
              :disabled="!canWrite"
              style="max-width: 8rem"
            >
            <span class="hint">Jobs that download at the same time. Jobs on the same web site still take turns, because they share one sign-in.</span>
          </div>
          <div class="field">
            <label for="set-hours">Preview time limit (hours)</label>
            <input
              id="set-hours"
              v-model.number="limits.previewHours"
              type="number"
              required
              min="1"
              max="24"
              step="1"
              :disabled="!canWrite"
              style="max-width: 8rem"
            >
            <span class="hint">A scan that takes longer is stopped. Raise this for very large folders. It applies to scans that start after you save.</span>
          </div>
          <div
            v-if="canWrite"
            class="actions"
          >
            <button
              type="submit"
              :disabled="busy"
            >
              Save limits
            </button>
          </div>
        </form>
      </section>

      <section
        v-if="canWrite"
        v-show="tab === 'notifications'"
        class="panel"
      >
        <h2>Notifications</h2>
        <p>{{ data.config.webhookConfigured ? 'A notification address is saved. It is never shown.' : 'No notification address is saved.' }}</p>
        <p>Send JSON alerts to a public HTTPS webhook for approval, sign-in and failed or interrupted runs. Alerts contain identifiers and a short message. Check Inbox for the details.</p>
        <form
          class="form"
          autocomplete="off"
          @submit.prevent="saveWebhook"
        >
          <div class="field">
            <label for="set-hook">{{ data.config.webhookConfigured ? 'Replace the address' : 'Webhook address' }}</label>
            <input
              id="set-hook"
              v-model="webhookUrl"
              type="url"
              required
              autocomplete="off"
              spellcheck="false"
            >
          </div>
          <div class="actions">
            <button
              type="submit"
              :disabled="busy"
            >
              Save address
            </button>
            <button
              type="button"
              :disabled="busy || !data.config.webhookConfigured"
              @click="testNotification"
            >
              Send a test
            </button>
            <button
              v-if="data.config.webhookConfigured"
              type="button"
              :disabled="busy"
              @click="disableWebhook"
            >
              Disable notifications
            </button>
          </div>
        </form>
      </section>

      <FilterGroupsPanel v-show="tab === 'patterns'" />

      <section
        v-show="tab === 'rules'"
        class="panel"
      >
        <h2>Site rules</h2>
        <div
          v-if="rules.length === 0"
          class="sub"
        >
          No site rules yet. A site rule tells FileBridge how to find and download items on one web site; web
          jobs need one.
        </div>
        <dl
          v-else
          class="facts"
        >
          <template
            v-for="rule in rules"
            :key="rule.id"
          >
            <dt>{{ rule.name }}</dt>
            <dd>
              {{ rule.hosts.join(', ') }}
              <span
                v-if="!rule.valid"
                class="tone-bad"
              > · Not valid{{ rule.message ? ': ' + rule.message : '' }}</span>
              <button
                v-if="canWrite"
                type="button"
                class="link"
                style="margin-left: 0.75rem"
                :disabled="busy"
                @click="editRule(rule)"
              >
                Edit
              </button>
            </dd>
          </template>
        </dl>
        <div
          v-if="canWrite && !ruleFormOpen"
          class="actions"
          style="margin-top: 1rem"
        >
          <button
            type="button"
            :disabled="busy"
            @click="addRule"
          >
            Add site rule
          </button>
        </div>
        <form
          v-if="canWrite && ruleFormOpen"
          class="form"
          style="margin-top: 1rem; max-width: none"
          autocomplete="off"
          @submit.prevent="saveRule"
        >
          <div
            v-if="addingRule"
            class="field"
          >
            <label for="rule-id">Rule ID</label>
            <input
              id="rule-id"
              v-model="newRuleId"
              type="text"
              required
              maxlength="40"
              spellcheck="false"
              autocapitalize="off"
              autocomplete="off"
              style="max-width: 24rem"
            >
            <span class="hint">2 to 40 lower-case letters, digits and hyphens, for example the site's short name. It cannot be changed later and is also the ID of the site's account.</span>
          </div>
          <div class="field">
            <label for="rule-text">{{ editingRule ? `Definition of ${editingRule.name} (JSON)` : 'Definition (JSON)' }}</label>
            <textarea
              id="rule-text"
              v-model="ruleText"
              class="mono"
              spellcheck="false"
              style="min-height: 22rem"
            />
            <span
              v-if="addingRule"
              class="hint"
            >This is an empty outline, not a working rule: fill in the site's own name, hosts, sign-in page and selectors. Leave out "id"; the Rule ID above is used.</span>
            <span class="hint">The engine checks the rule before saving. A rule describes pages and links only; it cannot contain code.</span>
            <span
              v-if="ruleError"
              class="error"
              role="alert"
            >{{ ruleError }}</span>
            <span
              v-if="ruleFields.length > 0"
              class="error"
            >Check: {{ ruleFields.join(', ') }}</span>
          </div>
          <div class="actions">
            <button
              type="submit"
              class="primary"
              :disabled="busy"
            >
              {{ addingRule ? 'Add rule' : 'Save rule' }}
            </button>
            <button
              type="button"
              :disabled="busy"
              @click="closeRuleForm"
            >
              Close without saving
            </button>
          </div>
        </form>
      </section>

      <SignInPanel
        v-if="canWrite"
        v-show="tab === 'sign-in'"
      />

      <section
        v-if="canWrite"
        v-show="tab === 'agents'"
        class="panel"
      >
        <h2>Agent and viewer access</h2>
        <p class="sub">
          Tokens for other programs or read-only viewers. Each can be limited to certain actions and jobs.
        </p>

        <div
          v-if="newToken"
          class="notice ok"
        >
          <strong>Token for {{ newToken.name }}</strong>
          <p>Copy it now. It is shown once and cannot be read again.</p>
          <code class="token-once">{{ newToken.token }}</code>
          <button
            type="button"
            style="margin-top: 0.75rem"
            @click="newToken = null"
          >
            I have copied it
          </button>
        </div>

        <div class="table-wrap">
          <table class="stack">
            <thead><tr><th>Name</th><th>Allowed</th><th>Jobs</th><th>Expires</th><th>Actions</th></tr></thead>
            <tbody>
              <tr
                v-for="credential in credentials"
                :key="credential.id"
              >
                <td>
                  {{ credential.name }}
                  <div class="sub">
                    Created {{ formatDate(credential.createdAt) }}
                  </div>
                </td>
                <td class="wrap">
                  {{ credential.scopes.join(', ') }}
                </td>
                <td>{{ credential.jobIds.length === 0 ? 'All jobs' : credential.jobIds.length + ' selected' }}</td>
                <td>{{ credential.expiresAt ? formatDateTime(credential.expiresAt) : 'Never' }}</td>
                <td>
                  <span
                    v-if="credential.revoked"
                    class="tone-muted"
                  >Revoked</span>
                  <button
                    v-else
                    type="button"
                    class="danger"
                    :disabled="busy"
                    @click="revoking = credential"
                  >
                    Revoke…
                  </button>
                </td>
              </tr>
              <tr v-if="credentials.length === 0">
                <td
                  colspan="5"
                  class="empty"
                >
                  No tokens have been created.
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <form
          class="form"
          @submit.prevent="createCredential"
        >
          <h3>Create a token</h3>
          <div class="field">
            <label for="cred-name">Name</label>
            <input
              id="cred-name"
              v-model="draft.name"
              type="text"
              required
              style="max-width: 24rem"
            >
          </div>
          <div class="field">
            <span class="label">Allowed actions</span>
            <label
              v-for="scope in data.config.scopes"
              :key="scope"
              class="check"
            >
              <input
                v-model="draft.scopes"
                type="checkbox"
                :value="scope"
              > <span class="mono">{{ scope }}</span>
            </label>
            <span
              v-if="draft.scopes.includes('jobs:propose')"
              class="hint"
            >
              With jobs:propose, this token can bring a new Google Drive or OneDrive link for a job. FileBridge
              reads that folder with your connected account. With jobs:run as well, a job set to run
              without approval takes the new link and downloads on its own; any other job waits for
              your approval for up to seven days.
            </span>
          </div>
          <div class="field">
            <span class="label">Jobs</span>
            <label
              v-for="job in data.jobs"
              :key="job.id"
              class="check"
            >
              <input
                v-model="draft.jobIds"
                type="checkbox"
                :value="job.id"
                :disabled="draft.allJobs"
              > {{ job.name }}
            </label>
            <span
              v-if="data.jobs.length === 0"
              class="hint"
            >There are no jobs yet.</span>
            <label class="check">
              <input
                v-model="draft.allJobs"
                type="checkbox"
              > All jobs, including jobs created later
            </label>
            <span
              v-if="!jobsChosen"
              class="hint"
            >Tick at least one job, or tick All jobs.</span>
          </div>
          <div class="field">
            <label for="cred-exp">Expires on</label>
            <input
              id="cred-exp"
              v-model="draft.expires"
              type="date"
              style="max-width: 14rem"
            >
            <span class="hint">Leave empty for no expiry.</span>
          </div>
          <div class="actions">
            <button
              type="submit"
              class="primary"
              :disabled="busy || draft.scopes.length === 0 || !jobsChosen"
            >
              Create token
            </button>
          </div>
        </form>
      </section>
    </template>

    <ConfirmDialog
      v-if="revoking"
      title="Revoke this token?"
      :message="`“${revoking.name}” stops working at once. This cannot be undone.`"
      confirm-label="Revoke token"
      :busy="busy"
      @confirm="revoke"
      @cancel="revoking = null"
    />
  </div>
</template>
