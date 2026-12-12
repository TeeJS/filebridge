<script setup lang="ts">
import { onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { ApiFailure, errorFields, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Account } from '../api/types'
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
const notice = ref(googleError.value === '' && route.query.connected === 'google' ? 'Google Drive is connected.' : '')
/** A change that was made here but that Google did not confirm on its side. */
const warning = ref('')
const busy = ref(false)
const confirmDisconnect = ref(false)
/** A sign-in page the engine has prepared; shown as a link so the browser does not block it. */
const link = ref<{ accountId: string; url: string; expiresAt: string } | null>(null)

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

async function load(): Promise<void> {
  try {
    accounts.value = await api.accounts()
    error.value = ''
  } catch (err) {
    error.value = errorMessage(err)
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
  try {
    await work()
  } catch (err) {
    error.value = errorMessage(err)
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
    link.value = { accountId: account.id, url: result.url, expiresAt: result.expiresAt }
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
            v-else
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
