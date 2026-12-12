<script setup lang="ts">
// Explicit confirmation for credential loss, removal and owner review decisions.
import { onBeforeUnmount, onMounted, ref } from 'vue'

const props = withDefaults(defineProps<{ title: string; message: string; confirmLabel: string; busy?: boolean; cancelLabel?: string; confirmTone?: 'primary' | 'danger'; confirmDisabled?: boolean }>(), { cancelLabel: 'Keep it', confirmTone: 'danger', confirmDisabled: false })
const emit = defineEmits<{ confirm: []; cancel: [] }>()

const dialog = ref<HTMLDivElement | null>(null)
let previousFocus: HTMLElement | null = null
onMounted(() => {
  previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null
  dialog.value?.focus({ preventScroll: true })
})
onBeforeUnmount(() => {
  if (previousFocus?.isConnected) previousFocus.focus({ preventScroll: true })
})

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape') {
    event.preventDefault()
    if (!props.busy) emit('cancel')
    return
  }
  if (event.key !== 'Tab') return
  const panel = dialog.value
  const controls = Array.from(panel?.querySelectorAll<HTMLElement>('button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), a[href], [tabindex]:not([tabindex="-1"])') ?? []).filter((element) => element.getClientRects().length > 0)
  const first = controls[0]
  const last = controls[controls.length - 1]
  if (!first || !last) {
    event.preventDefault()
    return
  }
  const active = document.activeElement
  if (event.shiftKey && (active === first || active === panel || !panel?.contains(active))) {
    event.preventDefault()
    last.focus()
  } else if (!event.shiftKey && (active === last || active === panel || !panel?.contains(active))) {
    event.preventDefault()
    first.focus()
  }
}
</script>

<template>
  <div
    class="overlay"
    @keydown="onKeydown"
  >
    <div
      ref="dialog"
      class="dialog"
      tabindex="-1"
      role="alertdialog"
      aria-modal="true"
      aria-labelledby="confirm-title"
      aria-describedby="confirm-message"
    >
      <h2 id="confirm-title">
        {{ title }}
      </h2>
      <p id="confirm-message">
        {{ message }}
      </p>
      <slot />
      <div class="actions">
        <button
          type="button"
          :disabled="busy"
          @click="emit('cancel')"
        >
          {{ cancelLabel }}
        </button>
        <button
          type="button"
          :class="confirmTone"
          :disabled="busy || confirmDisabled"
          @click="emit('confirm')"
        >
          {{ confirmLabel }}
        </button>
      </div>
    </div>
  </div>
</template>
