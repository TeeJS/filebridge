<script setup lang="ts">
// Choose a folder inside one storage location, or make a new one there.
import { computed, onMounted, ref } from 'vue'
import { ApiFailure, errorFields, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { FolderList } from '../api/types'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{ rootId: string; rootLabel: string; start: string }>()
const emit = defineEmits<{ pick: [path: string]; cancel: [] }>()

// Date folders such as {yyyy}-{mm} are made by the run, so browsing stops before them
// and the chosen folder gets them back.
const parts = props.start.split('/').filter((part) => part !== '')
const firstDate = parts.findIndex((part) => part.includes('{'))
const fixed = firstDate < 0 ? parts : parts.slice(0, firstDate)
const dated = firstDate < 0 ? '' : parts.slice(firstDate).join('/')

const list = ref<FolderList | null>(null)
const loading = ref(false)
const creating = ref(false)
const name = ref('')
const error = ref('')
let latest = 0

const crumbs = computed(() => {
  const steps = (list.value?.path ?? '').split('/').filter((part) => part !== '')
  return steps.map((label, index) => ({ label, path: steps.slice(0, index + 1).join('/') }))
})
const result = computed(() => [list.value?.path ?? '', dated].filter((part) => part !== '').join('/'))

function join(folder: string, child: string): string {
  return folder === '' ? child : `${folder}/${child}`
}

async function open(path: string): Promise<boolean> {
  const mine = ++latest
  loading.value = true
  error.value = ''
  try {
    const found = await api.folders(props.rootId, path)
    if (mine === latest) list.value = found
    return true
  } catch (err) {
    if (err instanceof ApiFailure && err.status === 404) return false
    if (mine === latest) error.value = errorMessage(err)
    return true
  } finally {
    if (mine === latest) loading.value = false
  }
}

async function go(path: string): Promise<void> {
  if (!(await open(path))) error.value = 'This folder no longer exists.'
}

async function create(): Promise<void> {
  const parent = list.value?.path ?? ''
  if (name.value.trim() === '' || creating.value) return
  creating.value = true
  error.value = ''
  try {
    const made = await api.createFolder(props.rootId, parent, name.value.trim())
    name.value = ''
    await go(made.path)
  } catch (err) {
    error.value = Object.values(errorFields(err))[0] ?? errorMessage(err)
  } finally {
    creating.value = false
  }
}

onMounted(async () => {
  // The typed folder may not exist yet: show the deepest part of it that does.
  for (let depth = fixed.length; depth >= 0; depth--) {
    if (await open(fixed.slice(0, depth).join('/'))) return
  }
})
</script>

<template>
  <ConfirmDialog
    title="Choose a folder"
    :message="result === '' ? 'Open the folder where the files should go.' : 'Files will go to: ' + rootLabel + '/' + result"
    confirm-label="Use this folder"
    cancel-label="Cancel"
    confirm-tone="primary"
    :busy="creating"
    :confirm-disabled="result === '' || loading"
    @cancel="emit('cancel')"
    @confirm="emit('pick', result)"
  >
    <div
      class="actions crumbs"
      role="navigation"
      aria-label="Current folder"
    >
      <button
        type="button"
        class="link"
        @click="go('')"
      >
        {{ rootLabel }}
      </button>
      <template
        v-for="crumb in crumbs"
        :key="crumb.path"
      >
        <span aria-hidden="true">/</span>
        <button
          type="button"
          class="link"
          @click="go(crumb.path)"
        >
          {{ crumb.label }}
        </button>
      </template>
    </div>
    <div
      class="folder-list"
      :aria-busy="loading"
    >
      <button
        v-for="folder in list?.folders ?? []"
        :key="folder.name"
        type="button"
        :disabled="!folder.usable || loading"
        :title="folder.usable ? folder.name : 'FileBridge cannot use this name'"
        @click="go(join(list?.path ?? '', folder.name))"
      >
        {{ folder.name }}
      </button>
      <div
        v-if="!list && loading"
        class="sub"
      >
        Loading…
      </div>
      <div
        v-else-if="list && list.folders.length === 0"
        class="sub"
      >
        No folders in here.
      </div>
      <div
        v-if="list?.truncated"
        class="sub"
      >
        Only the first {{ list.folders.length.toLocaleString() }} folders are shown. Type the path in the job instead.
      </div>
    </div>
    <div
      v-if="list"
      class="field"
    >
      <label for="folder-new">New folder here</label>
      <div
        class="actions"
        style="flex-wrap: nowrap; margin: 0; justify-content: flex-start"
      >
        <input
          id="folder-new"
          v-model="name"
          type="text"
          spellcheck="false"
          autocomplete="off"
          :disabled="creating"
          @keydown.enter.prevent="create"
        >
        <button
          type="button"
          :disabled="creating || name.trim() === ''"
          @click="create"
        >
          {{ creating ? 'Creating…' : 'Create' }}
        </button>
      </div>
    </div>
    <div
      v-if="error"
      class="notice bad"
      role="alert"
      style="margin: 1rem 0 0"
    >
      {{ error }}
    </div>
  </ConfirmDialog>
</template>
