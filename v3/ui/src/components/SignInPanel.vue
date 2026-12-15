<script setup lang="ts">
// Settings: the owner's username and password, and signing out other browsers.
import { ref } from 'vue'
import { errorMessage } from '../api/client'
import { session, signOut } from '../stores/session'
import ConfirmDialog from './ConfirmDialog.vue'
import LoginForm from './LoginForm.vue'

const editing = ref(false)
const asking = ref(false)
const busy = ref(false)
const notice = ref('')
const error = ref('')

function saved(): void {
  editing.value = false
  notice.value = 'Saved. You are signed in here; every other browser has to sign in again.'
}

async function everywhere(): Promise<void> {
  busy.value = true
  error.value = ''
  try {
    await signOut(true)
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    asking.value = false
    busy.value = false
  }
}
</script>

<template>
  <section class="panel">
    <h2>Your sign-in</h2>
    <p class="sub">
      {{ session.configured ? 'You sign in with a username and password. A sign-in lasts 30 days after you last used it.' : 'No username and password are set yet, so you sign in with the admin token and are signed out by every reload.' }}
      The admin token always works, also when the password is forgotten.
    </p>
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
    <LoginForm
      v-if="editing"
      @saved="saved"
    >
      <button
        type="button"
        @click="editing = false"
      >
        Cancel
      </button>
    </LoginForm>
    <div
      v-else
      class="actions"
    >
      <button
        type="button"
        @click="editing = true; notice = ''"
      >
        {{ session.configured ? 'Change username or password' : 'Set a username and password' }}
      </button>
      <button
        v-if="session.configured"
        type="button"
        @click="asking = true"
      >
        Sign out everywhere…
      </button>
    </div>
    <ConfirmDialog
      v-if="asking"
      title="Sign out everywhere?"
      message="Every browser, this one included, has to sign in again. Jobs, downloads and agents keep working."
      confirm-label="Sign out everywhere"
      cancel-label="Cancel"
      :busy="busy"
      @cancel="asking = false"
      @confirm="everywhere"
    />
  </section>
</template>
