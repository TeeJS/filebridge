<script setup lang="ts">
import { onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { ApiFailure, errorFields, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Account, WebLoginStatus } from '../api/types'
import ConfirmDialog from '../components/ConfirmDialog.vue'
import { formatDateTime } from '../lib/format'
import { googleFailure } from '../lib/googleResult'
import type { Tone } from '../lib/format'
import { data, refresh, scheduleRefresh } from '../stores/data'
import { canWrite } from '../stores/session'

const route = useRoute()

const accounts = ref<Account[] | null>(null)
const error = ref('')
/** The outcome of a Google sign-in that returned to this tab; cleared by the next action. */
const googleError = ref(googleFailure(route.query.googleError) ?? '')
const notice = ref(googleError.value === '' && route.query.connected === 'google' ? 'Google sign-in returned. Check the connection status below.' : '')
/** A change that was made here but that Google did not confirm on its side. */
const warning = ref('')
const busy = ref(false)
const confirmDisconnect = ref(false)
/** A sign-in page the engine has prepared; shown as a link so the browser does not block it. */
const link = ref<{ accountId: string; url: string; expiresAt: string } | null>(null)
/**
 * A web site sign-in in progress. It ends only when the engine says so or the owner closes
 * it; this page never assumes the sign-in worked.
 */
const webLogin = ref<{ accountId: string; label: string; leaseId: string; url: string; expiresAt: string } | null>(null)
/** Why the last Finish attempt did not complete; shown beside the open sign-in. */
const webWaiting = ref('')

const google = reactive({ clientId: '', clientSecret: '', redirectUrl: '' })
const googleFields = ref<Record<string, string>>({})
const googleSaved = ref(false)

function stateText(account: Account): string {
  switch (account.state) {
    case 'not_configured':
      return 'Not set up'
    case 'disconnected':
      return 'Not connected'
    case 'connected':
      return 'Connected'
    case 'needs_login':
      return 'Sign-in required'
    case 'checking':
      return 'Checking…'
  }
}

function stateTone(account: Account): Tone {
  if (account.state === 'connected') return 'ok'
  if (account.state === 'needs_login') return 'warn'
  return 'muted'
}

/** True while `error` holds a failed reload rather than a failed action. */
let loadFailed = false

async function load(): Promise<void> {
  try {
    accounts.value = await api.accounts()
    // Clear only this function's own message. Every action ends with a reload, which
    // must not wipe the failure that action has just reported.
    if (loadFailed) error.value = ''
    loadFailed = false
  } catch (err) {
    error.value = errorMessage(err)
    loadFailed = true
  }
  await checkWebLogin()
}

const START_AGAIN = 'Choose Start sign-in to try again.'

/**
 * Applies what the engine reports about the open sign-in. Returns true while it is still
 * open. Only "connected" from the engine counts as signed in.
 */
function applyWebStatus(status: WebLoginStatus, asked: boolean): boolean {
  const open = webLogin.value
  if (!open) return false
  switch (status.state) {
    case 'waiting':
      if (asked) {
        webWaiting.value =
          status.message ??
          'The site does not show you as signed in yet. Finish signing in on the sign-in page, then choose Finish sign-in again.'
      }
      return true
    case 'connected':
      webLogin.value = null
      webWaiting.value = ''
      // Announce it only as the answer to Finish sign-in; otherwise the account's state shows it.
      if (asked) notice.value = `${open.label} is signed in.`
      return false
    case 'expired':
      webLogin.value = null
      webWaiting.value = ''
      warning.value = `The sign-in page for ${open.label} expired before the sign-in was finished. ${START_AGAIN}`
      return false
    case 'failed':
      webLogin.value = null
      webWaiting.value = ''
      error.value = `${status.message ?? `The sign-in for ${open.label} could not be finished.`} ${START_AGAIN}`
      return false
  }
}

/** Notices when an open sign-in has ended on the engine's side. It never finishes one. */
async function checkWebLogin(): Promise<void> {
  const open = webLogin.value
  if (!open || busy.value) return
  try {
    const status = await api.webLoginStatus(open.accountId, open.leaseId)
    if (webLogin.value?.leaseId !== open.leaseId || busy.value) return
    // A sign-in finished from elsewhere shows in the account's own state; reload to get it.
    if (!applyWebStatus(status, false) && status.state === 'connected') accounts.value = await api.accounts()
  } catch (err) {
    if (err instanceof ApiFailure && err.code === 'not_found' && webLogin.value?.leaseId === open.leaseId) {
      webLogin.value = null
      webWaiting.value = ''
      warning.value = `The sign-in page for ${open.label} is no longer open. ${START_AGAIN}`
    }
    // Any other failure leaves the sign-in as it is; Finish and Close report their own errors.
  }
}

function fillGoogle(): void {
  const config = data.config?.google
  if (!config) return
  if (google.clientId === '') google.clientId = config.clientId
  if (google.redirectUrl === '') google.redirectUrl = config.redirectUrl
}

async function run(work: () => Promise<void>): Promise<void> {
  busy.value = true
  error.value = ''
  notice.value = ''
  warning.value = ''
  googleError.value = ''
  loadFailed = false
  try {
    await work()
  } catch (err) {
    error.value = errorMessage(err)
    loadFailed = false
    googleFields.value = errorFields(err)
  } finally {
    busy.value = false
    scheduleRefresh()
  }
}

/**
 * The engine answers "unavailable" when it made the change here but Google did not
 * confirm that its side was withdrawn. That is a warning about a finished change, not
 * a failure, but only if a fresh read shows the change really happened.
 */
function unconfirmed(err: unknown): string {
  return err instanceof ApiFailure && err.code === 'unavailable' ? err.message : ''
}

function saveGoogle(): Promise<void> {
  googleFields.value = {}
  googleSaved.value = false
  return run(async () => {
    const clientId = google.clientId.trim()
    try {
      const saved = await api.saveGoogleConfig({
        clientId,
        clientSecret: google.clientSecret,
        redirectUrl: google.redirectUrl.trim(),
      })
      google.clientId = saved.clientId
      google.redirectUrl = saved.redirectUrl
    } catch (err) {
      const message = unconfirmed(err)
      if (message === '') throw err
      await Promise.all([refresh(), load()])
      if (data.config?.google.clientId !== clientId) throw err
      warning.value = message
    }
    google.clientSecret = ''
    googleSaved.value = true
  })
}

function connectGoogle(account: Account): Promise<void> {
  return run(async () => {
    const result = await api.connectGoogle()
    link.value = { accountId: account.id, url: result.url, expiresAt: result.expiresAt }
  })
}

function startWebLogin(account: Account): Promise<void> {
  return run(async () => {
    const result = await api.startWebLogin(account.id)
    link.value = null
    webWaiting.value = ''
    webLogin.value = {
      accountId: account.id,
      label: account.label,
      leaseId: result.id,
      url: result.url,
      expiresAt: result.expiresAt,
    }
  })
}

/** Asks the engine to check the site. Nothing is reported as signed in unless it says so. */
function finishWebLogin(): Promise<void> {
  return run(async () => {
    const open = webLogin.value
    if (!open) return
    webWaiting.value = ''
    const status = await api.completeWebLogin(open.accountId, open.leaseId)
    if (status.state !== 'waiting') await Promise.all([refresh(), load()])
    applyWebStatus(status, true)
  })
}

function closeWebLogin(): Promise<void> {
  return run(async () => {
    const open = webLogin.value
    if (!open) return
    try {
      await api.closeWebLogin(open.accountId, open.leaseId)
    } catch (err) {
      // Already gone on the engine's side is the result that was asked for.
      if (!(err instanceof ApiFailure && err.code === 'not_found')) throw err
    }
    webLogin.value = null
    webWaiting.value = ''
    notice.value = `The sign-in page for ${open.label} is closed.`
    await load()
  })
}

async function disconnectGoogle(): Promise<void> {
  await run(async () => {
    try {
      await api.disconnectGoogle()
    } catch (err) {
      const message = unconfirmed(err)
      if (message === '') throw err
      await load()
      const account = accounts.value?.find((item) => item.id === 'google')
      if (!account || account.state === 'connected' || account.state === 'needs_login') throw err
      warning.value = message
      return
    }
    notice.value = 'Google Drive is disconnected.'
  })
  confirmDisconnect.value = false
}

watch(() => data.tick, () => {
  fillGoogle()
  void load()
})
onMounted(() => {
  fillGoogle()
  void load()
})
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1>Accounts</h1>
        <p>Sign-ins FileBridge uses to reach your sources. Passwords are never typed into this page.</p>
      </div>
    </div>

    <div
      v-if="notice"
      class="notice ok"
      role="status"
    >
      {{ notice }}
    </div>
    <div
      v-if="warning"
      class="notice warn"
      role="alert"
    >
      {{ warning }}
    </div>
    <div
      v-if="googleError"
      class="notice bad"
      role="alert"
    >
      {{ googleError }}
    </div>
    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>
    <div
      v-if="data.config && !data.config.workerAvailable"
      class="notice warn"
    >
      The browser worker is not running, so web site sign-ins and web downloads are unavailable until it is started.
    </div>

    <div
      v-if="!accounts && !error"
      class="empty"
    >
      Loading…
    </div>
    <div
      v-else-if="accounts && accounts.length === 0"
      class="panel empty"
    >
      No accounts yet. They appear when a job needs one.
    </div>

    <div
      v-for="account in accounts ?? []"
      :key="account.id"
      class="panel"
    >
      <div
        class="page-head"
        style="margin-bottom: 0.5rem"
      >
        <div>
          <div class="name">
            {{ account.label }}
          </div>
          <div :class="'tone-' + stateTone(account)">
            {{ stateText(account) }}
          </div>
        </div>
        <div
          v-if="canWrite"
          class="actions"
        >
          <template v-if="account.provider === 'drive'">
            <button
              v-if="account.state !== 'not_configured' && account.state !== 'connected'"
              type="button"
              class="primary"
              :disabled="busy"
              @click="connectGoogle(account)"
            >
              Connect
            </button>
            <button
              v-if="account.state === 'connected'"
              type="button"
              :disabled="busy"
              @click="connectGoogle(account)"
            >
              Reconnect
            </button>
            <button
              v-if="account.state === 'connected' || account.state === 'needs_login'"
              type="button"
              class="danger"
              :disabled="busy"
              @click="confirmDisconnect = true"
            >
              Disconnect…
            </button>
          </template>
          <button
            v-else-if="webLogin?.accountId !== account.id"
            type="button"
            :class="{ primary: account.state !== 'connected' }"
            :disabled="busy || data.config?.workerAvailable === false"
            @click="startWebLogin(account)"
          >
            Start sign-in
          </button>
        </div>
      </div>
      <p v-if="account.message">
        {{ account.message }}
      </p>
      <p v-if="link && link.accountId === account.id">
        <a
          :href="link.url"
          target="_blank"
          rel="noopener noreferrer"
        >Open the sign-in page</a>
        <span class="sub"> · ready until {{ formatDateTime(link.expiresAt) }}. This page updates when the sign-in is complete.</span>
      </p>
      <div
        v-if="webLogin && webLogin.accountId === account.id"
        class="notice"
      >
        <p>
          <a
            :href="webLogin.url"
            target="_blank"
            rel="noopener noreferrer"
          >Open the sign-in page</a>
          <span class="sub"> · open until {{ formatDateTime(webLogin.expiresAt) }}, in this browser only.</span>
        </p>
        <p>
          Sign in to the site on that page, then come back here and choose Finish sign-in. FileBridge checks the
          site itself; the account is not marked as signed in until that check passes.
        </p>
        <p
          v-if="webWaiting"
          class="tone-warn"
          role="status"
        >
          {{ webWaiting }}
        </p>
        <div
          v-if="canWrite"
          class="actions"
        >
          <button
            type="button"
            class="primary"
            :disabled="busy"
            @click="finishWebLogin"
          >
            Finish sign-in
          </button>
          <button
            type="button"
            :disabled="busy"
            @click="closeWebLogin"
          >
            Close sign-in
          </button>
        </div>
      </div>
      <dl class="facts">
        <dt>Last checked</dt>
        <dd>{{ formatDateTime(account.lastCheckedAt) }}</dd>
        <template v-if="account.lastRefreshAt">
          <dt>Last renewed</dt>
          <dd>{{ formatDateTime(account.lastRefreshAt) }}</dd>
        </template>
        <template v-if="account.reconsentAt">
          <dt>Sign in again by</dt>
          <dd>{{ formatDateTime(account.reconsentAt) }}</dd>
        </template>
      </dl>
    </div>

    <form
      v-if="canWrite && data.config"
      class="form panel"
      autocomplete="off"
      @submit.prevent="saveGoogle"
    >
      <h2>Google sign-in application</h2>
      <p class="sub">
        The OAuth client from your own Google Cloud project. FileBridge asks Google for read-only Drive access.
      </p>
      <div class="field">
        <label for="g-id">Client ID</label>
        <input
          id="g-id"
          v-model="google.clientId"
          type="text"
          required
          spellcheck="false"
          autocomplete="off"
        >
        <span
          v-if="googleFields.clientId"
          class="error"
        >{{ googleFields.clientId }}</span>
      </div>
      <div class="field">
        <label for="g-secret">Client secret</label>
        <input
          id="g-secret"
          v-model="google.clientSecret"
          type="password"
          :required="!data.config.google.clientSecretSet"
          autocomplete="off"
        >
        <span class="hint">{{ data.config.google.clientSecretSet ? 'A secret is saved and never shown. Leave this empty to keep it; a new client ID needs its secret entered again.' : 'No secret is saved yet.' }}</span>
        <span
          v-if="googleFields.clientSecret"
          class="error"
        >{{ googleFields.clientSecret }}</span>
      </div>
      <div class="field">
        <label for="g-redirect">Redirect address</label>
        <input
          id="g-redirect"
          v-model="google.redirectUrl"
          type="url"
          required
          spellcheck="false"
        >
        <span class="hint">Must match the address registered with Google and end in /api/v1/oauth/google/callback.</span>
        <span
          v-if="googleFields.redirectUrl"
          class="error"
        >{{ googleFields.redirectUrl }}</span>
      </div>
      <div class="actions">
        <button
          type="submit"
          class="primary"
          :disabled="busy"
        >
          Save
        </button>
        <span
          v-if="googleSaved"
          class="tone-ok"
          role="status"
        >Saved</span>
      </div>
    </form>

    <ConfirmDialog
      v-if="confirmDisconnect"
      title="Disconnect Google Drive?"
      message="The saved Google sign-in will be removed. Drive jobs stop working until you connect again."
      confirm-label="Disconnect"
      :busy="busy"
      @confirm="disconnectGoogle"
      @cancel="confirmDisconnect = false"
    />
  </div>
</template>
