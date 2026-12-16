<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import PreviewBars from './components/PreviewBars.vue'
import RunBar from './components/RunBar.vue'
import { googleResult } from './lib/googleResult'
import { data, inboxCount, startData, stopData } from './stores/data'
import { errorMessage } from './api/client'
import { restore, session, signOut } from './stores/session'
import GoogleResultView from './views/GoogleResultView.vue'
import SetLoginView from './views/SetLoginView.vue'
import SignInView from './views/SignInView.vue'

// A Google sign-in returns to a new tab that has no access token. Tell the person what
// happened there instead of asking them to sign in first.
const googleCallback = ref(googleResult(window.location.pathname, window.location.search))
const route = useRoute()

watch(
  () => session.status,
  (status, previous) => {
    if (status === 'signed_in') startData()
    else if (previous === 'signed_in') stopData()
  },
)
void restore()

// The page came from the engine that answered first. When another version answers later,
// this page is the old one; it goes on working until the person reloads it.
const pageVersion = ref('')
watch(
  () => data.config?.version,
  (version) => {
    if (version && pageVersion.value === '') pageVersion.value = version
  },
)
const updated = computed(() => data.config !== null && pageVersion.value !== '' && data.config.version !== pageVersion.value)
function reload(): void {
  window.location.reload()
}

/** Every running run has a bar of its own. With none running, the first in line has one. */
const shownRuns = computed(() => {
  const running = data.activeRuns.filter((run) => run.state === 'running')
  return running.length > 0 ? running : data.activeRuns.slice(-1)
})

async function leave(): Promise<void> {
  try {
    await signOut()
  } catch (err) {
    data.error = `You are still signed in: ${errorMessage(err)}`
  }
}
</script>

<template>
  <GoogleResultView
    v-if="session.status === 'signed_out' && googleCallback"
    :result="googleCallback"
    @dismiss="googleCallback = null"
  />
  <div
    v-else-if="session.status === 'starting'"
    class="empty"
    role="status"
  >
    Loading…
  </div>
  <SignInView v-else-if="session.status !== 'signed_in'" />
  <SetLoginView v-else-if="session.offerLogin" />
  <div
    v-else
    class="shell"
  >
    <aside class="rail">
      <div class="brand">
        <svg
          viewBox="0 0 24 24"
          aria-hidden="true"
        >
          <path
            d="M2.5 6.5A2.5 2.5 0 0 1 5 4h4.2l2.2 2.4H19A2.5 2.5 0 0 1 21.5 8.9V10H2.5z"
            fill="#2f6bff"
          />
          <path
            d="M2.5 9.5h19l-1.3 8.4A2.5 2.5 0 0 1 17.7 20H6.3a2.5 2.5 0 0 1-2.5-2.1z"
            fill="#5b8cff"
          />
        </svg>
        <span class="brand-name">FileBridge <span>3.0</span></span>
      </div>
      <nav
        class="nav"
        aria-label="Main"
      >
        <RouterLink
          to="/jobs"
          :class="{ 'router-link-active': route.path.startsWith('/jobs/') }"
          :aria-current="route.path.startsWith('/jobs/') ? 'location' : undefined"
        >
          <svg
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            stroke-linecap="round"
            aria-hidden="true"
          ><path d="M8 6h12M8 12h12M8 18h12M4 6h.01M4 12h.01M4 18h.01" /></svg>
          Jobs
        </RouterLink>
        <RouterLink to="/inbox">
          <svg
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            stroke-linejoin="round"
            aria-hidden="true"
          ><path d="M4 13l2-8h12l2 8v6H4v-6zM4 13h5a3 3 0 006 0h5" /></svg>
          Inbox
          <span
            v-if="inboxCount > 0"
            class="count"
            :aria-label="inboxCount + ' items need attention'"
          >{{ inboxCount }}</span>
        </RouterLink>
        <RouterLink
          to="/history"
          :class="{ 'router-link-active': route.path.startsWith('/runs/') }"
          :aria-current="route.path.startsWith('/runs/') ? 'location' : undefined"
        >
          <svg
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            stroke-linecap="round"
            aria-hidden="true"
          ><circle
            cx="12"
            cy="12"
            r="9"
          /><path d="M12 7v5l3 2" /></svg>
          History
        </RouterLink>
        <RouterLink to="/accounts">
          <svg
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            stroke-linecap="round"
            aria-hidden="true"
          ><circle
            cx="12"
            cy="8"
            r="4"
          /><path d="M4 21c0-4 4-6 8-6s8 2 8 6" /></svg>
          Accounts
        </RouterLink>
        <RouterLink to="/settings">
          <svg
            viewBox="0 0 24 24"
            fill="none"
            stroke="currentColor"
            stroke-width="2"
            stroke-linecap="round"
            aria-hidden="true"
          ><circle
            cx="12"
            cy="12"
            r="3"
          /><path d="M12 3v3M12 18v3M3 12h3M18 12h3M5.6 5.6l2.1 2.1M16.3 16.3l2.1 2.1M5.6 18.4l2.1-2.1M16.3 7.7l2.1-2.1" /></svg>
          Settings
        </RouterLink>
      </nav>
      <div class="rail-foot">
        <strong>{{ session.info?.name }}</strong>
        <div>
          <span
            class="dot"
            :class="data.connected ? 'ok' : 'warn'"
          />{{ data.connected ? 'Connected' : 'Reconnecting' }}
          <template v-if="session.info && session.info.role !== 'admin'">
            · read only
          </template>
        </div>
        <div v-if="data.config">
          Version {{ data.config.version }}
        </div>
        <button
          type="button"
          class="link"
          @click="leave"
        >
          Sign out
        </button>
      </div>
    </aside>
    <div class="main">
      <main class="content">
        <div
          v-if="updated"
          class="notice warn"
          role="status"
        >
          FileBridge was updated to version {{ data.config?.version }}. Reload the page to use it.
          <button
            type="button"
            style="margin-left: 0.75rem"
            @click="reload"
          >
            Reload
          </button>
        </div>
        <div
          v-if="data.error"
          class="notice bad"
          role="alert"
        >
          {{ data.error }}
        </div>
        <div
          v-if="data.config?.schedulesPaused"
          class="notice warn"
        >
          Schedules are paused. Jobs run only when started by hand.
        </div>
        <RouterView />
      </main>
      <PreviewBars />
      <RunBar
        v-for="(run, index) in shownRuns"
        :key="run.id"
        :run="run"
        :waiting="index === shownRuns.length - 1 ? data.activeRuns.length - shownRuns.length : 0"
      />
    </div>
  </div>
</template>
