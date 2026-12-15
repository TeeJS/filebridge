<script setup lang="ts">
// Shows what a job file contains, then adds the chosen jobs one by one.
import { computed, ref } from 'vue'
import { errorFields, errorMessage } from '../api/client'
import { JobImporter, type JobFile } from '../lib/jobFile'
import { data } from '../stores/data'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{ fileName: string; file: JobFile }>()
const emit = defineEmits<{ done: [summary: string]; cancel: [] }>()

const roots = computed(() => data.config?.roots ?? [])
const existing = computed(() => new Set(data.jobs.map((job) => job.name.trim().toLowerCase())))
// A job with the same name is probably the same job, so it starts unticked.
const chosen = ref<number[]>(props.file.jobs.flatMap((job, index) => (existing.value.has(job.name.trim().toLowerCase()) ? [] : [index])))
const otherRoot = ref(roots.value.find((root) => root.available !== false)?.id ?? '')
const needsRoot = computed(() => chosen.value.some((index) => !roots.value.some((root) => root.id === props.file.jobs[index]?.destinationRootId)))

const busy = ref(false)
const stop = ref(false)
const current = ref('')
const finished = ref(0)
const added = ref<string[]>([])
const failed = ref<{ name: string; message: string }[]>([])

async function run(): Promise<void> {
  const wanted = [...chosen.value].sort((a, b) => a - b)
  if (wanted.length === 0 || busy.value) return
  busy.value = true
  stop.value = false
  finished.value = 0
  failed.value = []
  const importer = new JobImporter(props.file, roots.value.map((root) => root.id), otherRoot.value)
  for (const index of wanted) {
    if (stop.value) break
    const job = props.file.jobs[index]
    if (!job) continue
    current.value = job.name
    try {
      await importer.add(job)
      added.value.push(job.name)
      // Trying again after a problem must not add this one twice.
      chosen.value = chosen.value.filter((item) => item !== index)
    } catch (err) {
      const details = Object.values(errorFields(err)).join(' ')
      failed.value.push({ name: job.name, message: details || errorMessage(err) })
    }
    finished.value += 1
  }
  busy.value = false
  current.value = ''
  if (failed.value.length === 0 && !stop.value) close()
}

/** Leaving after some jobs were added still says so on the Jobs page. */
function close(): void {
  const count = added.value.length
  if (count === 0) emit('cancel')
  else emit('done', `${count} ${count === 1 ? 'job was' : 'jobs were'} added, switched off: ${added.value.join(', ')}. Check each one, then use ••• > Enable.`)
}
</script>

<template>
  <ConfirmDialog
    title="Import jobs"
    :message="`${fileName} contains ${file.jobs.length} ${file.jobs.length === 1 ? 'job' : 'jobs'}. Imported jobs are added switched off. Jobs you already have are not changed, and nothing downloads now.`"
    :confirm-label="chosen.length === 1 ? 'Import 1 job' : `Import ${chosen.length} jobs`"
    :cancel-label="added.length > 0 ? 'Close' : 'Cancel'"
    confirm-tone="primary"
    :busy="busy"
    :confirm-disabled="chosen.length === 0 || (needsRoot && otherRoot === '')"
    @cancel="close"
    @confirm="run"
  >
    <div class="field">
      <label
        v-for="(job, index) in file.jobs"
        :key="index"
        class="check"
      ><input
        v-model="chosen"
        type="checkbox"
        :value="index"
        :disabled="busy"
      > <span>{{ job.name }}<span
        v-if="existing.has(job.name.trim().toLowerCase())"
        class="tone-warn"
      > · you already have a job with this name</span></span></label>
    </div>
    <div
      v-if="needsRoot"
      class="field"
      style="margin-top: 1rem"
    >
      <label for="import-root">Storage location</label>
      <select
        id="import-root"
        v-model="otherRoot"
        :disabled="busy"
      >
        <option
          v-for="root in roots"
          :key="root.id"
          :value="root.id"
          :disabled="root.available === false"
        >
          {{ root.label }} ({{ root.path }})
        </option>
      </select>
      <span class="hint">Used for jobs whose own storage location does not exist here.</span>
    </div>
    <p
      class="sub"
      style="margin-top: 1rem"
    >
      Sign-ins and download history are not part of a job file. A web job starts with an empty history.
    </p>
    <div
      v-if="busy"
      class="actions"
      role="status"
      style="justify-content: space-between"
    >
      <span>Importing {{ current }} ({{ finished + 1 }})</span>
      <button
        type="button"
        :disabled="stop"
        @click="stop = true"
      >
        {{ stop ? 'Stopping…' : 'Stop' }}
      </button>
    </div>
    <div
      v-if="failed.length > 0"
      class="notice bad"
      role="alert"
    >
      <strong>Not imported</strong>
      <ul>
        <li
          v-for="item in failed"
          :key="item.name"
        >
          {{ item.name }}: {{ item.message }}
        </li>
      </ul>
    </div>
  </ConfirmDialog>
</template>
