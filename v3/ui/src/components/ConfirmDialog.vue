<script setup lang="ts">
// Used only for actions that lose credentials or data. Reversible actions act at once.
import { onMounted, ref } from 'vue'

defineProps<{ title: string; message: string; confirmLabel: string; busy?: boolean }>()
const emit = defineEmits<{ confirm: []; cancel: [] }>()

const cancelButton = ref<HTMLButtonElement | null>(null)
onMounted(() => cancelButton.value?.focus())
</script>

<template>
  <div
    class="overlay"
    @keydown.esc="emit('cancel')"
  >
    <div
      class="dialog"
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
      <div class="actions">
        <button
          ref="cancelButton"
          type="button"
          :disabled="busy"
          @click="emit('cancel')"
        >
          Keep it
        </button>
        <button
          type="button"
          class="danger"
          :disabled="busy"
          @click="emit('confirm')"
        >
          {{ confirmLabel }}
        </button>
      </div>
    </div>
  </div>
</template>
