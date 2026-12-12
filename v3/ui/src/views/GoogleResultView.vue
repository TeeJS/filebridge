<script setup lang="ts">
// Shown instead of the sign-in form when Google returns to a tab that is not signed in.
import type { GoogleResult } from '../lib/googleResult'

defineProps<{ result: GoogleResult }>()
defineEmits<{ dismiss: [] }>()
</script>

<template>
  <div class="signin">
    <section class="signin-panel">
      <h1>{{ result.title }}</h1>
      <div
        class="notice"
        :class="result.ok ? 'ok' : 'bad'"
        :role="result.ok ? 'status' : 'alert'"
      >
        {{ result.message }}
      </div>
      <p class="sub">
        <template v-if="result.ok">
          Go back to the FileBridge tab you started from. It has already updated, and you can close this tab.
        </template>
        <template v-else>
          Go back to the FileBridge tab you started from and choose Connect again in Accounts. You can close this tab.
        </template>
      </p>
      <button
        type="button"
        class="link"
        @click="$emit('dismiss')"
      >
        Sign in to FileBridge on this tab instead
      </button>
    </section>
  </div>
</template>
