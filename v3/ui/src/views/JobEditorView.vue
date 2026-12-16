<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { errorFields, errorMessage } from '../api/client'
import { api } from '../api/endpoints'
import type { Authority, Compare, FilterGroup, Job, JobDraft, Provider, Schedule, SiteRule } from '../api/types'
import FolderPicker from '../components/FolderPicker.vue'
import { cleanFolder, splitLines } from '../lib/format'
import { data, scheduleRefresh } from '../stores/data'
import { canWrite } from '../stores/session'

const route = useRoute()
const router = useRouter()
const jobId = typeof route.params.id === 'string' ? route.params.id : ''
const isNew = jobId === ''

interface FormState {
  name: string
  provider: Provider
  sourceUrl: string
  destinationRootId: string
  relativeDestination: string
  issueMonth: string
  enabled: boolean
  authority: Authority
  allowedHosts: string
  scheduleKind: Schedule['kind']
  everyMinutes: number
  cron: string
  timeZone: string
  missedPolicy: Schedule['missedPolicy']
  compare: Compare
  subfolderFromSource: boolean
  exportGoogle: boolean
  include: string
  exclude: string
  includeGroups: string[]
  excludeGroups: string[]
  ruleId: string
  /** Empty means every new item. */
  maxItems: number | ''
  /** Empty means all of them. */
  maxCollections: number | ''
  /** Empty means the standard short pause. */
  delaySeconds: number | ''
  /** Each pause is a random length, up to delaySeconds. */
  randomDelay: boolean
}

const form = reactive<FormState>({
  name: '',
  provider: 'drive',
  sourceUrl: '',
  destinationRootId: '',
  relativeDestination: '',
  issueMonth: '',
  enabled: true,
  authority: 'approval',
  allowedHosts: '',
  scheduleKind: 'manual',
  everyMinutes: 1440,
  cron: '0 3 * * *',
  timeZone: '',
  missedPolicy: 'once',
  compare: { mode: 'changed', time: true, size: true, content: false, newerOnly: false },
  subfolderFromSource: false,
  exportGoogle: false,
  include: '',
  exclude: '',
  includeGroups: [],
  excludeGroups: [],
  ruleId: '',
  maxItems: '',
  maxCollections: '',
  delaySeconds: '',
  randomDelay: false,
})

const original = ref<Job | null>(null)
const rules = ref<SiteRule[]>([])
const groups = ref<FilterGroup[]>([])
const loading = ref(!isNew)
const saving = ref(false)
const error = ref('')
const fields = ref<Record<string, string>>({})

const roots = computed(() => data.config?.roots ?? [])
const sourceLocked = computed(() => original.value?.sourceUrlRedacted === true)
const readOnly = computed(() => !canWrite.value || sourceLocked.value)

function fill(job: Job): void {
  form.name = job.name
  form.provider = job.provider
  form.sourceUrl = job.sourceUrl
  form.destinationRootId = job.destinationRootId
  form.relativeDestination = job.relativeDestination
  form.issueMonth = job.issueMonth ?? ''
  form.enabled = job.enabled
  form.authority = job.authority
  form.allowedHosts = job.allowedHosts.join('\n')
  form.scheduleKind = job.schedule.kind
  form.everyMinutes = job.schedule.everyMinutes ?? 1440
  form.cron = job.schedule.cron ?? '0 3 * * *'
  form.timeZone = job.schedule.timeZone
  form.missedPolicy = job.schedule.missedPolicy
  form.compare = { ...job.compare }
  form.subfolderFromSource = job.subfolderFromSource
  form.exportGoogle = job.exportGoogle === true
  form.include = job.include.join('\n')
  form.exclude = job.exclude.join('\n')
  form.includeGroups = [...(job.includeGroups ?? [])]
  form.excludeGroups = [...(job.excludeGroups ?? [])]
  form.ruleId = job.web?.ruleId ?? ''
  form.maxItems = job.web?.maxItems ?? ''
  form.maxCollections = job.web?.maxCollections ?? ''
  form.delaySeconds = job.web?.delaySeconds ?? ''
  form.randomDelay = job.web?.randomDelay ?? false
}

function buildDraft(): JobDraft {
  const schedule: Schedule = {
    kind: form.scheduleKind,
    timeZone: form.timeZone.trim() || data.config?.timeZone || 'UTC',
    missedPolicy: form.missedPolicy,
  }
  if (form.scheduleKind === 'interval') schedule.everyMinutes = Number(form.everyMinutes)
  if (form.scheduleKind === 'cron') schedule.cron = form.cron.trim()

  const draft: JobDraft = {
    name: form.name.trim(),
    provider: form.provider,
    sourceUrl: form.sourceUrl.trim(),
    destinationRootId: form.destinationRootId,
    relativeDestination: cleanFolder(form.relativeDestination),
    enabled: form.enabled,
    authority: form.authority,
    allowedHosts: splitLines(form.allowedHosts),
    schedule,
    compare: { ...form.compare },
    // Folder sources only; the control is hidden for a web job, so a leftover value is not sent.
    subfolderFromSource: form.provider !== 'web' && form.subfolderFromSource,
    include: splitLines(form.include),
    exclude: splitLines(form.exclude),
    includeGroups: [...form.includeGroups],
    excludeGroups: [...form.excludeGroups],
  }
  if (form.issueMonth !== '') draft.issueMonth = form.issueMonth
  if (form.provider === 'drive' && form.exportGoogle) draft.exportGoogle = true
  if (form.provider === 'web') {
    draft.web = { ruleId: form.ruleId }
    if (form.maxItems !== '') draft.web.maxItems = Number(form.maxItems)
    if (form.maxCollections !== '') draft.web.maxCollections = Number(form.maxCollections)
    if (form.delaySeconds !== '') {
      draft.web.delaySeconds = Number(form.delaySeconds)
      if (form.randomDelay) draft.web.randomDelay = true
    }
  }
  return draft
}

const picking = ref(false)

function pickFolder(path: string): void {
  form.relativeDestination = path
  picking.value = false
}

async function save(): Promise<void> {
  saving.value = true
  error.value = ''
  fields.value = {}
  try {
    const draft = buildDraft()
    if (original.value) await api.updateJob(original.value.id, original.value.revision, draft)
    else await api.createJob(draft)
    scheduleRefresh()
    await router.push('/jobs')
  } catch (err) {
    error.value = errorMessage(err)
    fields.value = errorFields(err)
  } finally {
    saving.value = false
  }
}

const otherErrors = computed(() => Object.entries(fields.value))

onMounted(async () => {
  form.timeZone = data.config?.timeZone ?? ''
  try {
    const [ruleList, groupList, job] = await Promise.all([api.rules(), api.filters(), isNew ? Promise.resolve(null) : api.job(jobId)])
    rules.value = ruleList
    groups.value = groupList
    if (job) {
      original.value = job
      fill(job)
    } else {
      if (!form.timeZone) form.timeZone = data.config?.timeZone ?? ''
      const firstRoot = roots.value.find((root) => root.available !== false)
      if (firstRoot) form.destinationRootId = firstRoot.id
    }
  } catch (err) {
    error.value = errorMessage(err)
  } finally {
    loading.value = false
  }
})
</script>

<template>
  <div class="page">
    <div class="page-head">
      <h1>{{ isNew ? 'Add job' : 'Edit job' }}</h1>
      <RouterLink
        class="button"
        to="/jobs"
      >Back to jobs</RouterLink>
    </div>

    <div
      v-if="loading"
      class="empty"
    >
      Loading…
    </div>
    <form
      v-else
      class="form wide"
      @submit.prevent="save"
    >
      <div
        v-if="sourceLocked"
        class="notice warn"
      >
        The source link is hidden for this sign-in, so this job cannot be edited here.
      </div>
      <div
        v-if="error"
        class="notice bad"
        role="alert"
      >
        {{ error }}
        <ul v-if="otherErrors.length > 0">
          <li
            v-for="[path, message] in otherErrors"
            :key="path"
          >
            <span class="mono">{{ path }}</span>: {{ message }}
          </li>
        </ul>
      </div>

      <div class="field">
        <label for="job-name">Name</label>
        <input
          id="job-name"
          v-model="form.name"
          type="text"
          required
          :disabled="readOnly"
        >
        <span
          v-if="fields.name"
          class="error"
        >{{ fields.name }}</span>
      </div>

      <div class="field">
        <label for="job-provider">Source type</label>
        <select
          id="job-provider"
          v-model="form.provider"
          :disabled="readOnly || !isNew"
        >
          <option value="drive">
            Google Drive folder
          </option>
          <option value="onedrive">
            OneDrive folder (personal account)
          </option>
          <option value="web">
            Web site (signed-in download)
          </option>
        </select>
        <span
          v-if="!isNew"
          class="hint"
        >The source type cannot be changed after the job is created.</span>
      </div>

      <div class="field">
        <label for="job-source">{{ { drive: 'Drive folder link', onedrive: 'OneDrive folder link', web: 'Start page address' }[form.provider] }}</label>
        <input
          id="job-source"
          v-model="form.sourceUrl"
          type="url"
          required
          autocomplete="off"
          spellcheck="false"
          :disabled="readOnly"
        >
        <span
          v-if="form.provider === 'onedrive'"
          class="hint"
        >The address of the open folder in OneDrive, or a link made with Share. Connect OneDrive in Accounts first.</span>
        <span
          v-if="form.provider !== 'web'"
          class="hint"
        >For a link that changes each month, paste the new one here, or let an agent bring it.</span>
        <span
          v-if="fields.sourceUrl"
          class="error"
        >{{ fields.sourceUrl }}</span>
      </div>

      <fieldset v-if="form.provider === 'web'">
        <legend>Web site</legend>
        <div class="field">
          <label for="job-rule">Site rule</label>
          <select
            id="job-rule"
            v-model="form.ruleId"
            required
            :disabled="readOnly"
          >
            <option
              value=""
              disabled
            >
              Choose a site rule
            </option>
            <option
              v-for="rule in rules"
              :key="rule.id"
              :value="rule.id"
              :disabled="!rule.valid"
            >
              {{ rule.name }}{{ rule.valid ? '' : ' (not valid)' }}
            </option>
          </select>
          <span
            v-if="rules.length === 0"
            class="hint"
          >No site rules are installed yet.</span>
          <span
            v-if="fields['web.ruleId']"
            class="error"
          >{{ fields['web.ruleId'] }}</span>
        </div>
        <div class="field">
          <label for="job-max">Most items per run</label>
          <input
            id="job-max"
            v-model.number="form.maxItems"
            type="number"
            min="0"
            max="10000"
            step="1"
            placeholder="No limit"
            :disabled="readOnly"
            style="max-width: 10rem"
          >
          <span class="hint">Leave empty to download every new item. A number takes only the newest ones, up to that many.</span>
          <span
            v-if="fields['web.maxItems']"
            class="error"
          >{{ fields['web.maxItems'] }}</span>
        </div>
        <div class="field">
          <label for="job-drops">Drops per run</label>
          <input
            id="job-drops"
            v-model.number="form.maxCollections"
            type="number"
            min="1"
            max="1000"
            step="1"
            placeholder="No limit"
            :disabled="readOnly"
            style="max-width: 10rem"
          >
          <span class="hint">For a site that groups its items in drops or collections. A run opens only this many that still have something new, newest first; older ones follow in later runs. Leave empty to open all of them every time.</span>
          <span
            v-if="fields['web.maxCollections']"
            class="error"
          >{{ fields['web.maxCollections'] }}</span>
        </div>
        <div class="field">
          <label for="job-delay">Seconds between pages and downloads</label>
          <div style="display: flex; flex-wrap: wrap; align-items: center; gap: 0.5rem 1rem">
            <input
              id="job-delay"
              v-model.number="form.delaySeconds"
              type="number"
              min="0"
              max="600"
              step="1"
              placeholder="1.5"
              :disabled="readOnly"
              style="max-width: 10rem"
            >
            <label class="check">
              <input
                v-model="form.randomDelay"
                type="checkbox"
                :disabled="readOnly || form.delaySeconds === ''"
              >
              Randomize, up to this many seconds
            </label>
          </div>
          <span class="hint">A longer pause is easier on the site. With many items, a preview can then take long. Randomized pauses run from 1 second to your number, so on average they are about half as long.</span>
          <span
            v-if="fields['web.delaySeconds']"
            class="error"
          >{{ fields['web.delaySeconds'] }}</span>
        </div>
      </fieldset>

      <fieldset>
        <legend>Destination</legend>
        <div class="row">
          <div class="field">
            <label for="job-root">Storage location</label>
            <select
              id="job-root"
              v-model="form.destinationRootId"
              required
              :disabled="readOnly"
            >
              <option
                v-for="root in roots"
                :key="root.id"
                :value="root.id"
                :disabled="root.available === false && root.id !== original?.destinationRootId"
              >
                {{ root.label }} ({{ root.path }}){{ root.available === false ? ' · unavailable' : '' }}
              </option>
            </select>
            <span
              v-if="roots.length === 0"
              class="hint"
            >No storage locations are configured for this installation.</span>
            <span
              v-if="fields.destinationRootId"
              class="error"
            >{{ fields.destinationRootId }}</span>
          </div>
          <div class="field">
            <label for="job-dest">Folder inside it</label>
            <div
              class="actions"
              style="flex-wrap: nowrap"
            >
              <input
                id="job-dest"
                v-model="form.relativeDestination"
                type="text"
                required
                spellcheck="false"
                :disabled="readOnly"
                @change="form.relativeDestination = cleanFolder(form.relativeDestination)"
              >
              <button
                type="button"
                :disabled="readOnly || form.destinationRootId === ''"
                @click="picking = true"
              >
                Browse…
              </button>
            </div>
            <span class="hint">Required, for example Models/Jawa Brothers/{yyyy}-{mm}. A path pasted from Windows is converted. {yyyy}, {mm} and {dd} are filled from the issue month, or the run date when there is none.</span>
            <span
              v-if="fields.relativeDestination"
              class="error"
            >{{ fields.relativeDestination }}</span>
          </div>
        </div>
        <div class="field">
          <label for="job-month">{{ form.provider === 'web' ? 'Fallback issue month' : 'Issue month' }}</label>
          <input
            id="job-month"
            v-model="form.issueMonth"
            type="month"
            :disabled="readOnly"
            style="max-width: 14rem"
          >
          <span
            v-if="form.provider === 'web'"
            class="hint"
          >Optional. Used only for an item whose page shows no date; a date from the site always wins. Left empty, such an item uses the day of the run.</span>
          <span
            v-else
            class="hint"
          >Optional. Used in the destination when each month goes into its own folder.</span>
          <span
            v-if="fields.issueMonth"
            class="error"
          >{{ fields.issueMonth }}</span>
        </div>
        <label
          v-if="form.provider !== 'web'"
          class="check"
        >
          <input
            v-model="form.subfolderFromSource"
            type="checkbox"
            :disabled="readOnly"
          >
          Put files in a subfolder named after the source folder
        </label>
      </fieldset>

      <fieldset>
        <legend>Schedule</legend>
        <div class="row">
          <div class="field">
            <label for="job-kind">Runs</label>
            <select
              id="job-kind"
              v-model="form.scheduleKind"
              :disabled="readOnly"
            >
              <option value="manual">
                Only when started by hand
              </option>
              <option value="interval">
                At a fixed interval
              </option>
              <option value="cron">
                On a cron schedule
              </option>
            </select>
          </div>
          <div
            v-if="form.scheduleKind === 'interval'"
            class="field"
          >
            <label for="job-every">Every (minutes)</label>
            <input
              id="job-every"
              v-model.number="form.everyMinutes"
              type="number"
              min="1"
              step="1"
              :disabled="readOnly"
            >
            <span
              v-if="fields['schedule.everyMinutes']"
              class="error"
            >{{ fields['schedule.everyMinutes'] }}</span>
          </div>
          <div
            v-if="form.scheduleKind === 'cron'"
            class="field"
          >
            <label for="job-cron">Cron expression</label>
            <input
              id="job-cron"
              v-model="form.cron"
              type="text"
              class="mono"
              spellcheck="false"
              :disabled="readOnly"
            >
            <span class="hint">Minute, hour, day, month, weekday. 0 3 * * * is every day at 03:00.</span>
            <span
              v-if="fields['schedule.cron']"
              class="error"
            >{{ fields['schedule.cron'] }}</span>
          </div>
        </div>
        <div
          v-if="form.scheduleKind !== 'manual'"
          class="row"
        >
          <div class="field">
            <label for="job-tz">Time zone</label>
            <input
              id="job-tz"
              v-model="form.timeZone"
              type="text"
              spellcheck="false"
              :disabled="readOnly"
            >
            <span
              v-if="fields['schedule.timeZone']"
              class="error"
            >{{ fields['schedule.timeZone'] }}</span>
          </div>
          <div class="field">
            <label for="job-missed">If a run time was missed</label>
            <select
              id="job-missed"
              v-model="form.missedPolicy"
              :disabled="readOnly"
            >
              <option value="once">
                Run once when FileBridge is back
              </option>
              <option value="skip">
                Skip it and wait for the next time
              </option>
            </select>
          </div>
        </div>
        <label class="check">
          <input
            v-model="form.enabled"
            type="checkbox"
            :disabled="readOnly"
          >
          Enabled
        </label>
      </fieldset>

      <fieldset>
        <legend>Approval</legend>
        <div class="field">
          <label for="job-authority">Before files are written</label>
          <select
            id="job-authority"
            v-model="form.authority"
            :disabled="readOnly"
          >
            <option value="approval">
              A person approves each preview
            </option>
            <option value="autonomous">
              Scheduled and agent runs may proceed without approval
            </option>
          </select>
          <span
            v-if="form.authority === 'autonomous' && form.provider !== 'web'"
            class="hint"
          >An agent may also bring a new folder link or issue month for this job. FileBridge saves it here and downloads the files.</span>
          <span
            v-if="fields.authority"
            class="error"
          >{{ fields.authority }}</span>
        </div>
      </fieldset>

      <fieldset>
        <legend>Which files</legend>
        <div class="row">
          <div class="field">
            <label for="job-include">Include only</label>
            <textarea
              id="job-include"
              v-model="form.include"
              spellcheck="false"
              :disabled="readOnly"
            />
            <span class="hint">One pattern per line, for example *.zip. Empty means everything.</span>
            <span
              v-if="fields.include"
              class="error"
            >{{ fields.include }}</span>
            <details v-if="groups.length > 0">
              <summary>Groups{{ form.includeGroups.length > 0 ? ` (${form.includeGroups.length} chosen)` : '' }}</summary>
              <label
                v-for="group in groups"
                :key="group.id"
                class="check"
                :title="group.patterns.join(' ')"
              ><input
                v-model="form.includeGroups"
                type="checkbox"
                :value="group.id"
                :disabled="readOnly"
              > {{ group.name }}</label>
            </details>
            <span
              v-if="fields.includeGroups"
              class="error"
            >{{ fields.includeGroups }}</span>
          </div>
          <div class="field">
            <label for="job-exclude">Leave out</label>
            <textarea
              id="job-exclude"
              v-model="form.exclude"
              spellcheck="false"
              :disabled="readOnly"
            />
            <span
              v-if="fields.exclude"
              class="error"
            >{{ fields.exclude }}</span>
            <details v-if="groups.length > 0">
              <summary>Groups{{ form.excludeGroups.length > 0 ? ` (${form.excludeGroups.length} chosen)` : '' }}</summary>
              <label
                v-for="group in groups"
                :key="group.id"
                class="check"
                :title="group.patterns.join(' ')"
              ><input
                v-model="form.excludeGroups"
                type="checkbox"
                :value="group.id"
                :disabled="readOnly"
              > {{ group.name }}</label>
            </details>
            <span
              v-if="fields.excludeGroups"
              class="error"
            >{{ fields.excludeGroups }}</span>
          </div>
        </div>
        <p class="sub">
          Groups are saved sets of patterns, kept in Settings. Changing one changes every job that uses it.
        </p>
        <p
          v-if="form.provider === 'web'"
          class="sub"
        >
          A web job downloads each item once. An item is remembered only after all of its files are saved. A file
          that already exists with different content is kept, not replaced, and that item is reported for review.
        </p>
        <div
          v-if="form.provider === 'drive'"
          class="field"
        >
          <label for="job-google">Google documents</label>
          <select
            id="job-google"
            v-model="form.exportGoogle"
            :disabled="readOnly"
          >
            <option :value="false">
              Skip
            </option>
            <option :value="true">
              Save as files (Docs, Slides and Drawings as PDF, Sheets as Excel)
            </option>
          </select>
          <span class="hint">Saved again only when the original's date changes. Google does not export documents over 10 MB.</span>
        </div>
        <div
          v-if="form.provider !== 'web'"
          class="field"
        >
          <label for="job-mode">Download</label>
          <select
            id="job-mode"
            v-model="form.compare.mode"
            :disabled="readOnly"
          >
            <option value="changed">
              Only new and changed files
            </option>
            <option value="all">
              Every file, every run
            </option>
          </select>
        </div>
        <div
          v-if="form.provider !== 'web' && form.compare.mode === 'changed'"
          class="field"
        >
          <span class="label">A file counts as changed when it differs in</span>
          <label class="check"><input
            v-model="form.compare.size"
            type="checkbox"
            :disabled="readOnly"
          > Size</label>
          <label class="check"><input
            v-model="form.compare.time"
            type="checkbox"
            :disabled="readOnly"
          > Modified time</label>
          <label class="check"><input
            v-model="form.compare.content"
            type="checkbox"
            :disabled="readOnly"
          > Content (checksum)</label>
          <label class="check"><input
            v-model="form.compare.newerOnly"
            type="checkbox"
            :disabled="readOnly"
          > Only when the source is newer</label>
        </div>
      </fieldset>

      <div class="actions">
        <button
          v-if="!readOnly"
          type="submit"
          class="primary large"
          :disabled="saving"
        >
          {{ saving ? 'Saving…' : 'Save job' }}
        </button>
        <RouterLink
          class="button large"
          to="/jobs"
        >Cancel</RouterLink>
      </div>
    </form>

    <FolderPicker
      v-if="picking"
      :root-id="form.destinationRootId"
      :root-label="roots.find((root) => root.id === form.destinationRootId)?.label ?? form.destinationRootId"
      :start="cleanFolder(form.relativeDestination)"
      @cancel="picking = false"
      @pick="pickFolder"
    />
  </div>
</template>
