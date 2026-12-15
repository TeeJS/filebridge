<script setup lang="ts">
// Saved sets of file patterns. Jobs refer to them, so an edit here reaches every job.
import { onMounted, reactive, ref } from 'vue'
import { errorFields, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { FilterGroup } from '../api/types'
import { splitLines } from '../lib/format'
import { canWrite } from '../stores/session'
import ConfirmDialog from './ConfirmDialog.vue'

const groups = ref<FilterGroup[]>([])
const editing = ref(false)
const form = reactive({ id: '', name: '', patterns: '' })
const removing = ref<FilterGroup | null>(null)
const fields = ref<Record<string, string>>({})
const error = ref('')
const busy = ref(false)

async function load(): Promise<void> {
  try {
    groups.value = await api.filters()
  } catch (err) {
    error.value = errorMessage(err)
  }
}

function edit(group: FilterGroup | null): void {
  form.id = group?.id ?? ''
  form.name = group?.name ?? ''
  form.patterns = group?.patterns.join('\n') ?? ''
  fields.value = {}
  error.value = ''
  editing.value = true
}

async function save(): Promise<void> {
  busy.value = true
  error.value = ''
  fields.value = {}
  try {
    await api.saveFilter({ id: form.id, name: form.name.trim(), patterns: splitLines(form.patterns) })
    editing.value = false
    await load()
  } catch (err) {
    fields.value = errorFields(err)
    error.value = errorMessage(err)
  } finally {
    busy.value = false
  }
}

async function remove(): Promise<void> {
  const group = removing.value
  if (!group) return
  busy.value = true
  error.value = ''
  try {
    await api.deleteFilter(group.id)
    if (form.id === group.id) editing.value = false
    await load()
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    removing.value = null
    busy.value = false
  }
}

onMounted(load)
</script>

<template>
  <section class="panel">
    <h2>File pattern groups</h2>
    <p class="sub">
      Named sets of patterns to choose in a job, to download only those files or to leave them out.
      Changing a group changes every job that uses it.
    </p>
    <div
      v-if="error"
      class="notice bad"
      role="alert"
    >
      {{ error }}
    </div>
    <dl class="facts">
      <template
        v-for="group in groups"
        :key="group.id"
      >
        <dt>{{ group.name }}</dt>
        <dd>
          <span class="mono">{{ group.patterns.join(' ') }}</span>
          <template v-if="canWrite">
            <button
              type="button"
              class="link"
              style="margin-left: 0.75rem"
              :disabled="busy"
              @click="edit(group)"
            >
              Edit
            </button>
            <button
              type="button"
              class="link"
              style="margin-left: 0.75rem"
              :disabled="busy"
              @click="removing = group"
            >
              Remove…
            </button>
          </template>
        </dd>
      </template>
    </dl>
    <div
      v-if="canWrite && !editing"
      class="actions"
      style="margin-top: 1rem"
    >
      <button
        type="button"
        :disabled="busy"
        @click="edit(null)"
      >
        Add group
      </button>
    </div>
    <form
      v-if="canWrite && editing"
      class="form"
      style="margin-top: 1rem"
      @submit.prevent="save"
    >
      <div class="field">
        <label for="filter-name">Group name</label>
        <input
          id="filter-name"
          v-model="form.name"
          type="text"
          required
          maxlength="80"
        >
        <span
          v-if="fields.name"
          class="error"
        >{{ fields.name }}</span>
      </div>
      <div class="field">
        <label for="filter-patterns">Patterns</label>
        <textarea
          id="filter-patterns"
          v-model="form.patterns"
          class="mono"
          required
          spellcheck="false"
          style="min-height: 9rem"
        />
        <span class="hint">One per line, for example *.zip. A * stands for any text, ? for one character and # for one digit.</span>
        <span
          v-if="fields.patterns"
          class="error"
        >{{ fields.patterns }}</span>
      </div>
      <div class="actions">
        <button
          type="submit"
          class="primary"
          :disabled="busy"
        >
          {{ form.id === '' ? 'Add group' : 'Save group' }}
        </button>
        <button
          type="button"
          :disabled="busy"
          @click="editing = false"
        >
          Close without saving
        </button>
      </div>
    </form>
    <ConfirmDialog
      v-if="removing"
      title="Remove this group?"
      :message="`“${removing.name}” will be removed. A group that a job still uses is kept.`"
      confirm-label="Remove group"
      :busy="busy"
      @cancel="removing = null"
      @confirm="remove"
    />
  </section>
</template>
