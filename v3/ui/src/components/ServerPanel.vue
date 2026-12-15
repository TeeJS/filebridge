<script setup lang="ts">
// The sign-in for one file server that network folder jobs read from.
import { computed, reactive, ref } from 'vue'
import { errorFields, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Account } from '../api/types'
import { formatDateTime } from '../lib/format'
import { canWrite } from '../stores/session'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{ account: Account }>()
const emit = defineEmits<{ changed: [] }>()

const form = reactive({ user: '', password: '', guest: false })
const fields = ref<Record<string, string>>({})
const error = ref('')
const notice = ref('')
const busy = ref(false)
const asking = ref(false)
const opened = ref(false)
// Without a working sign-in there is nothing to show but the form.
const editing = computed(() => canWrite.value && (opened.value || props.account.state !== 'connected'))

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

function save(): Promise<void> {
  return run(async () => {
    await api.saveServerLogin(props.account.label, { ...form })
    form.password = ''
    opened.value = false
    notice.value = 'The server accepted this sign-in.'
    emit('changed')
  })
}

async function forget(): Promise<void> {
  await run(async () => {
    await api.forgetServerLogin(props.account.label)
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
          \\{{ account.label }}
        </div>
        <div :class="account.state === 'connected' ? 'tone-ok' : 'tone-warn'">
          {{ account.state === 'connected' ? 'Connected' : 'Sign-in required' }}
        </div>
      </div>
      <div
        v-if="canWrite"
        class="actions"
      >
        <button
          v-if="!editing"
          type="button"
          :disabled="busy"
          @click="opened = true"
        >
          Change sign-in
        </button>
        <button
          v-if="account.state !== 'disconnected'"
          type="button"
          class="danger"
          :disabled="busy"
          @click="asking = true"
        >
          Forget…
        </button>
      </div>
    </div>
    <p v-if="account.message">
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
    <dl
      v-if="account.lastCheckedAt"
      class="facts"
    >
      <dt>Last checked</dt>
      <dd>{{ formatDateTime(account.lastCheckedAt) }}</dd>
    </dl>
    <form
      v-if="editing"
      class="form"
      autocomplete="off"
      @submit.prevent="save"
    >
      <label class="check"><input
        v-model="form.guest"
        type="checkbox"
      > Sign in as a guest, without a password</label>
      <template v-if="!form.guest">
        <div class="field">
          <label :for="account.id + '-user'">User name on this server</label>
          <input
            :id="account.id + '-user'"
            v-model="form.user"
            type="text"
            required
            autocomplete="off"
            spellcheck="false"
          >
          <span class="hint">In a domain, use DOMAIN\name. FileBridge only reads, so an account that can only read is enough.</span>
          <span
            v-if="fields.user"
            class="error"
          >{{ fields.user }}</span>
        </div>
        <div class="field">
          <label :for="account.id + '-password'">Password</label>
          <input
            :id="account.id + '-password'"
            v-model="form.password"
            type="password"
            required
            autocomplete="new-password"
          >
          <span
            v-if="fields.password"
            class="error"
          >{{ fields.password }}</span>
        </div>
      </template>
      <div class="actions">
        <button
          type="submit"
          class="primary"
          :disabled="busy"
        >
          {{ busy ? 'Signing in…' : 'Sign in and save' }}
        </button>
        <button
          v-if="opened"
          type="button"
          :disabled="busy"
          @click="opened = false"
        >
          Cancel
        </button>
      </div>
    </form>
    <ConfirmDialog
      v-if="asking"
      title="Forget this sign-in?"
      :message="`FileBridge deletes the user name and password for ${account.label}. Jobs that read from it stop working until you enter them again.`"
      confirm-label="Forget"
      :busy="busy"
      @cancel="asking = false"
      @confirm="forget"
    />
  </section>
</template>
