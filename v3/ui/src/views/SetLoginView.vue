<script setup lang="ts">
// Shown once after signing in with the admin token.
import LoginForm from '../components/LoginForm.vue'
import { session } from '../stores/session'
</script>

<template>
  <div class="signin">
    <div class="signin-panel">
      <h1>{{ session.configured ? 'Set a new password' : 'Choose a username and password' }}</h1>
      <p class="sub">
        Use them to sign in from now on. You then stay signed in on this browser, also after a reload.
      </p>
      <LoginForm>
        <button
          type="button"
          @click="session.offerLogin = false"
        >
          Not now
        </button>
      </LoginForm>
    </div>
  </div>
</template>
