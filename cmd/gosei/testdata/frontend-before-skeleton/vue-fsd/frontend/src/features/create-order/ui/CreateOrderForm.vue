<script setup lang="ts">
// Creates one order from a name. The backend validates the request; when
// it refuses, its answer is shown under the form as it is.
import { ref } from 'vue'
import { createOrder } from '@/entities/order'
import { describeError } from '@/shared/api'

const emit = defineEmits<{ created: [] }>()

const name = ref('')
const error = ref('')
const busy = ref(false)

async function submit() {
  busy.value = true
  try {
    await createOrder(name.value)
    name.value = ''
    error.value = ''
    emit('created')
  } catch (e) {
    error.value = describeError(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <form @submit.prevent="submit">
    <input v-model="name" placeholder="Name" aria-label="Name" />
    <button type="submit" :disabled="busy">Add</button>
  </form>
  <p v-if="error" class="error">{{ error }}</p>
</template>
