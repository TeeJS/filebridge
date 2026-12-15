<script setup lang="ts">
// Sets or changes the owner's username and password.
import { onMounted, ref } from 'vue'
import { errorFields, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import { saveLogin } from '../stores/session'

const emit = defineEmits<{ saved: [] }>()

const username = ref('')
const password = ref('')
const again = ref('')
const fields = ref<Record<string, string>>({})
const error = ref('')
const busy = ref(false)

// When changing a login, start with the username it has now. Without one the field stays empty.
onMounted(async () => {
  try {
    const state = await api.loginState()
    if (username.value === '') username.value = state.username ?? ''
  } catch {
    // Typing it works just as well.
  }
})

async function save(): Promise<void> {
  error.value = ''
  fields.value = {}
  if (password.value !== again.value) {
    fields.value = { again: 'The two passwords are not the same.' }
    return
  }
  busy.value = true
  try {
    await saveLogin(username.value.trim(), password.value)
    // The form goes away now. Emptying the fields first would leave a password manager
    // with nothing to save.
    emit('saved')
  } catch (err) {
    fields.value = errorFields(err)
    if (Object.keys(fields.value).length === 0) error.value = errorMessage(err)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <form
    class="form"
    @submit.prevent="save"
  >
    <div class="field">
      <label for="login-name">Username</label>
      <input
        id="login-name"
        name="username"
        v-model="username"
        type="text"
        required
        maxlength="80"
        autocomplete="username"
        autocapitalize="off"
        spellcheck="false"
        style="max-width: 24rem"
      >
      <span
        v-if="fields.username"
        class="error"
      >{{ fields.username }}</span>
    </div>
    <div class="field">
      <label for="login-password">Password</label>
      <input
        id="login-password"
        name="new-password"
        v-model="password"
        type="password"
        required
        autocomplete="new-password"
        style="max-width: 24rem"
      >
      <span class="hint">At least 8 characters.</span>
      <span
        v-if="fields.password"
        class="error"
      >{{ fields.password }}</span>
    </div>
    <div class="field">
      <label for="login-again">Password again</label>
      <input
        id="login-again"
        name="confirm-password"
        v-model="again"
        type="password"
        required
        autocomplete="new-password"
        style="max-width: 24rem"
      >
      <span
        v-if="fields.again"
        class="error"
      >{{ fields.again }}</span>
    </div>
    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>
    <div class="actions">
      <button
        type="submit"
        class="primary"
        :disabled="busy"
      >
        {{ busy ? 'Saving…' : 'Save' }}
      </button>
      <slot />
    </div>
  </form>
</template>
