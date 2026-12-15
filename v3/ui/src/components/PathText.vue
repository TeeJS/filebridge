<script setup lang="ts">
// One path on one line. When it does not fit, the folders are shortened and the last
// part, the file name, stays readable. The whole path is in the tooltip and in a copy.
import { computed } from 'vue'

const props = defineProps<{ path: string }>()

const cut = computed(() => props.path.replace(/\/+$/, '').lastIndexOf('/') + 1)
</script>

<template>
  <span
    class="path"
    :title="path"
  ><span
    v-if="cut > 0"
    class="path-dir"
  >{{ path.slice(0, cut) }}</span><span class="path-file">{{ path.slice(cut) }}</span></span>
</template>
