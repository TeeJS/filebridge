<script setup lang="ts">
// Finds drops that are already in the job's folder, so that they are not downloaded again.
import { computed, onMounted, ref } from 'vue'
import { errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { OwnedDrops } from '../api/types'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{ jobId: string }>()
const emit = defineEmits<{ cancel: []; done: [message: string] }>()

const found = ref<OwnedDrops | null>(null)
const chosen = ref<string[]>([])
const busy = ref(false)
const error = ref('')

// Several folders can carry one number; it is one drop all the same.
const numbers = computed(() => [...new Set((found.value?.items ?? []).map((item) => item.number))])
const remembered = computed(() => (found.value?.items ?? []).some((item) => item.owned))

onMounted(async () => {
  try {
    const result = await api.ownedDrops(props.jobId)
    found.value = result
    // The first time, every folder with something in it counts. Later the saved choice does.
    const first = !result.items.some((item) => item.owned)
    chosen.value = [...new Set(result.items.filter((item) => (first ? !item.empty && !item.filling : item.owned)).map((item) => item.number))]
  } catch (err) {
    error.value = errorMessage(err)
  }
})

async function save(): Promise<void> {
  if (!found.value) return
  busy.value = true
  error.value = ''
  try {
    const result = await api.saveOwnedDrops(props.jobId, { expectedRevision: found.value.jobRevision, scope: found.value.scope, numbers: chosen.value })
    const stale = result.stalePreviews > 0 ? ' Waiting previews for this job are out of date; make a new one.' : ''
    emit('done', `FileBridge will leave ${result.owned} ${result.owned === 1 ? 'drop' : 'drops'} alone.${stale} No files were changed.`)
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <ConfirmDialog
    title="Drops you already have"
    message="These folders in the job's destination carry a drop number. Ticked drops are never opened or downloaded by this job. Your folders are not changed."
    :confirm-label="`Remember ${chosen.length}`"
    cancel-label="Cancel"
    confirm-tone="primary"
    :busy="busy"
    :confirm-disabled="!found || (chosen.length === 0 && !remembered)"
    @cancel="emit('cancel')"
    @confirm="save"
  >
    <p
      v-if="!found && !error"
      role="status"
    >
      Reading your folders…
    </p>
    <template v-if="found">
      <p v-if="found.items.length === 0">
        No folder with a drop number was found.
      </p>
      <template v-else>
        <div
          class="actions"
          style="justify-content: flex-start; margin: 0 0 0.6rem"
        >
          <button
            type="button"
            :disabled="busy"
            @click="chosen = [...numbers]"
          >
            Select all
          </button>
          <button
            type="button"
            :disabled="busy"
            @click="chosen = []"
          >
            Select none
          </button>
          <span class="sub">{{ chosen.length }} of {{ numbers.length }}</span>
        </div>
        <div class="folder-list">
          <label
            v-for="item in found.items"
            :key="item.number + '/' + (item.folder ?? '')"
            class="check"
          >
            <input
              v-model="chosen"
              type="checkbox"
              :value="item.number"
              :disabled="busy"
            >
            <span>
              {{ item.folder ?? `Drop ${item.number} (folder no longer there)` }}
              <span
                v-if="item.empty"
                class="tone-warn"
              > · empty</span>
              <span
                v-else-if="item.filling"
                class="sub"
              > · FileBridge is filling this one</span>
            </span>
          </label>
        </div>
      </template>
      <details v-if="found.unmatched && found.unmatched.length > 0">
        <summary>{{ found.unmatched.length }} {{ found.unmatched.length === 1 ? 'folder has' : 'folders have' }} no drop number FileBridge can read</summary>
        <ul>
          <li
            v-for="name in found.unmatched"
            :key="name"
          >
            {{ name }}
          </li>
        </ul>
      </details>
    </template>
    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>
  </ConfirmDialog>
</template>
