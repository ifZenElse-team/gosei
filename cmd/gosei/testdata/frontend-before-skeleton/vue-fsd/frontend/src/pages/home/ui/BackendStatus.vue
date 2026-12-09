<script setup lang="ts">
// Asks the backend whether it is ready, every few seconds.
import { onMounted, onUnmounted, ref } from 'vue'
import { type Readiness, readiness } from '@/shared/api'

const ready = ref<Readiness | null>(null)
let timer: ReturnType<typeof setInterval> | undefined

async function check() {
  ready.value = await readiness()
}

onMounted(() => {
  check()
  timer = setInterval(check, 5000)
})

onUnmounted(() => clearInterval(timer))
</script>

<template>
  <section class="card">
    <h2>Backend</h2>
    <p class="hint">Read from <code>GET /readyz</code>, the endpoint an orchestrator probes.</p>
    <div class="status">
      <span class="dot" :class="ready === null ? '' : ready.status === 'unreachable' ? 'down' : 'up'" />
      <span class="name">API</span>
      <span v-if="ready === null">checking…</span>
      <span v-else-if="ready.status === 'unreachable'">not reachable — is <code>gosei dev</code> running?</span>
      <span v-else>running</span>
    </div>
  </section>
</template>
