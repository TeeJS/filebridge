<script setup lang="ts">
// The personal OneDrive account and the Microsoft app FileBridge signs in with.
import { computed, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { errorFields, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Account } from '../api/types'
import { formatDateTime } from '../lib/format'
import { microsoftFailure } from '../lib/googleResult'
import { data, refresh } from '../stores/data'
import { canWrite } from '../stores/session'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{ account: Account | null }>()
const emit = defineEmits<{ changed: [] }>()
const route = useRoute()

const CALLBACK = '/api/v1/oauth/onedrive/callback'
const form = reactive({ clientId: '', clientSecret: '', redirectUrl: '' })
const fields = ref<Record<string, string>>({})
const error = ref(microsoftFailure(route.query.oneDriveError) ?? '')
const notice = ref('')
const busy = ref(false)
const editing = ref(false)
const asking = ref(false)
const link = ref<{ url: string; expiresAt: string; wasConnected: boolean } | null>(null)

const config = computed(() => data.config?.oneDrive ?? null)
const ready = computed(() => config.value?.clientSecretSet === true)
const state = computed(() => props.account?.state ?? 'disconnected')
const stateText = computed(() => ({ connected: 'Connected', needs_login: 'Sign-in required' })[state.value as string] ?? 'Not connected')

// The sign-in page is used up once the account connects.
watch(state, (now) => {
  if (now === 'connected' && link.value && !link.value.wasConnected) link.value = null
})

async function run(work: () => Promise<void>): Promise<void> {
  busy.value = true
  error.value = ''
  notice.value = ''
  fields.value = {}
  try {
    await work()
  } catch (err) {
    fields.value = errorFields(err)
    error.value = errorMessage(err)
  } finally {
    busy.value = false
  }
}

function edit(): void {
  form.clientId = config.value?.clientId ?? ''
  form.clientSecret = ''
  form.redirectUrl = config.value?.redirectUrl || window.location.origin + CALLBACK
  fields.value = {}
  error.value = ''
  editing.value = true
}

function save(): Promise<void> {
  return run(async () => {
    await api.saveOneDriveConfig({ ...form })
    form.clientSecret = ''
    editing.value = false
    notice.value = 'Saved. Now choose Connect.'
    await refresh()
    emit('changed')
  })
}

function connect(): Promise<void> {
  return run(async () => {
    const result = await api.connectOneDrive()
    link.value = { ...result, wasConnected: state.value === 'connected' }
  })
}

async function disconnect(): Promise<void> {
  await run(async () => {
    await api.disconnectOneDrive()
    link.value = null
    notice.value = 'OneDrive is disconnected here. To withdraw the permission at Microsoft too, open account.microsoft.com, Privacy, App access.'
    emit('changed')
  })
  asking.value = false
}
</script>

<template>
  <section class="panel">
    <div
      class="page-head"
      style="margin-bottom: 0.5rem"
    >
      <div>
        <div class="name">
          {{ account?.label ?? 'OneDrive' }}
        </div>
        <div :class="state === 'connected' ? 'tone-ok' : state === 'needs_login' ? 'tone-warn' : 'tone-muted'">
          {{ stateText }}
        </div>
      </div>
      <div
        v-if="canWrite && !editing"
        class="actions"
      >
        <button
          v-if="ready"
          type="button"
          :class="{ primary: state !== 'connected' }"
          :disabled="busy"
          @click="connect"
        >
          {{ state === 'connected' ? 'Reconnect' : 'Connect' }}
        </button>
        <button
          type="button"
          :class="{ primary: !ready }"
          :disabled="busy"
          @click="edit"
        >
          {{ ready ? 'Microsoft app…' : 'Set up' }}
        </button>
        <button
          v-if="state === 'connected' || state === 'needs_login'"
          type="button"
          class="danger"
          :disabled="busy"
          @click="asking = true"
        >
          Disconnect…
        </button>
      </div>
    </div>
    <p v-if="account?.message">
      {{ account.message }}
    </p>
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
    <p v-if="link">
      <a
        :href="link.url"
        target="_blank"
        rel="noopener noreferrer"
      >Open the sign-in page</a>
      <span class="sub"> · ready until {{ formatDateTime(link.expiresAt) }}. This page updates when the sign-in is complete.</span>
      <button
        type="button"
        class="link"
        style="margin-left: 1rem"
        @click="link = null"
      >
        Cancel sign-in
      </button>
    </p>
    <dl
      v-if="account && state !== 'disconnected'"
      class="facts"
    >
      <dt>Last checked</dt>
      <dd>{{ formatDateTime(account.lastCheckedAt) }}</dd>
      <dt>Last renewed</dt>
      <dd>{{ formatDateTime(account.lastRefreshAt) }}</dd>
    </dl>

    <form
      v-if="editing"
      class="form"
      autocomplete="off"
      @submit.prevent="save"
    >
      <p class="sub">
        For a personal Microsoft account. Register an app once at entra.microsoft.com (Entra ID, App registrations, New registration):
        choose <strong>Personal accounts only</strong>. Then, under Authentication, add the address below as a <strong>Web</strong> redirect.
        Then make a client secret and copy its <strong>Value</strong>. FileBridge only asks to read files.
      </p>
      <div class="field">
        <label for="od-redirect">Redirect address</label>
        <input
          id="od-redirect"
          v-model="form.redirectUrl"
          type="url"
          required
          spellcheck="false"
        >
        <span
          v-if="fields.redirectUrl"
          class="error"
        >{{ fields.redirectUrl }}</span>
      </div>
      <div class="field">
        <label for="od-id">Application (client) ID</label>
        <input
          id="od-id"
          v-model="form.clientId"
          type="text"
          required
          spellcheck="false"
        >
        <span
          v-if="fields.clientId"
          class="error"
        >{{ fields.clientId }}</span>
      </div>
      <div class="field">
        <label for="od-secret">Client secret value</label>
        <input
          id="od-secret"
          v-model="form.clientSecret"
          type="password"
          :required="!ready"
          autocomplete="off"
        >
        <span class="hint">{{ ready ? 'A secret is saved and never shown. Leave this empty to keep it.' : 'Microsoft shows it only once, right after you make it.' }} It expires on the date you chose there; make a new one before then.</span>
        <span
          v-if="fields.clientSecret"
          class="error"
        >{{ fields.clientSecret }}</span>
      </div>
      <div class="actions">
        <button
          type="submit"
          class="primary"
          :disabled="busy"
        >
          Save
        </button>
        <button
          type="button"
          :disabled="busy"
          @click="editing = false"
        >
          Cancel
        </button>
      </div>
    </form>
    <ConfirmDialog
      v-if="asking"
      title="Disconnect OneDrive?"
      message="The saved Microsoft sign-in will be removed. OneDrive jobs stop working until you connect again."
      confirm-label="Disconnect"
      :busy="busy"
      @cancel="asking = false"
      @confirm="disconnect"
    />
  </section>
</template>
