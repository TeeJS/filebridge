<script setup lang="ts">
import { ref } from 'vue'
import { session, signIn } from '../stores/session'

const token = ref('')

async function submit(): Promise<void> {
  const value = token.value
  token.value = ''
  await signIn(value)
}
</script>

<template>
  <div class="signin">
    <form
      autocomplete="off"
      @submit.prevent="submit"
    >
      <h1>FileBridge</h1>
      <p class="sub">
        Enter the access token for this installation. The management token is in the secret file set up when FileBridge was deployed.
        It is kept only until this page is closed or reloaded.
      </p>
      <div class="field">
        <label for="token">Access token</label>
        <input
          id="token"
          v-model="token"
          type="password"
          autocomplete="off"
          spellcheck="false"
          :disabled="session.status === 'checking'"
        >
      </div>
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
        :disabled="session.status === 'checking'"
      >
        {{ session.status === 'checking' ? 'Checking…' : 'Sign in' }}
      </button>
    </form>
  </div>
</template>
