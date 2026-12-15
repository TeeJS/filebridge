<script setup lang="ts">
import { computed, ref } from 'vue'
import { session, signIn, signInWithToken } from '../stores/session'

const username = ref('')
const password = ref('')
const token = ref('')
/** Set when the owner chooses the token although a password exists, as after forgetting it. */
const wantToken = ref(false)
const useToken = computed(() => !session.configured || wantToken.value)
const checking = computed(() => session.status === 'checking')

async function submit(): Promise<void> {
  if (useToken.value) {
    const value = token.value
    token.value = ''
    await signInWithToken(value)
    return
  }
  // The password stays in its field until the answer, so that a password manager can save it.
  await signIn(username.value, password.value)
  if (session.status !== 'signed_in') password.value = ''
}

function change(toToken: boolean): void {
  wantToken.value = toToken
  session.message = ''
}
</script>

<template>
  <div class="signin">
    <form @submit.prevent="submit">
      <h1>FileBridge</h1>
      <template v-if="useToken">
        <p class="sub">
          {{ session.configured ? 'Sign in with the admin token to set a new password.' : 'Sign in with the admin token once. You can then choose a username and password.' }}
          The token is in the file <span class="mono">keys/admin.token</span> in FileBridge's app data folder.
        </p>
        <div class="field">
          <label for="token">Access token</label>
          <input
            id="token"
            v-model="token"
            type="password"
            autocomplete="off"
            spellcheck="false"
            :disabled="checking"
          >
        </div>
      </template>
      <template v-else>
        <div class="field">
          <label for="username">Username</label>
          <input
            id="username"
            v-model="username"
            type="text"
            name="username"
            required
            autocomplete="username"
            autocapitalize="off"
            spellcheck="false"
            :readonly="checking"
          >
        </div>
        <div class="field">
          <label for="password">Password</label>
          <input
            id="password"
            v-model="password"
            type="password"
            name="password"
            required
            autocomplete="current-password"
            :readonly="checking"
          >
        </div>
      </template>
      <div
        v-if="session.message"
        class="notice bad"
        role="alert"
      >
        {{ session.message }}
      </div>
      <button
        type="submit"
        class="primary large"
        :disabled="checking"
      >
        {{ checking ? 'Checking…' : 'Sign in' }}
      </button>
      <button
        v-if="session.configured"
        type="button"
        class="link"
        @click="change(!useToken)"
      >
        {{ useToken ? 'Use username and password' : 'Forgot the password? Use the admin token' }}
      </button>
    </form>
  </div>
</template>
