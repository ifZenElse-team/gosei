<script lang="ts">
  // Asks the backend whether it is ready, every few seconds.
  import { onMount } from 'svelte'
  import { type Readiness, readiness } from '@/shared/api'

  let ready = $state<Readiness | null>(null)

  async function check() {
    ready = await readiness()
  }

  const db = $derived(ready?.checks?.db)

  onMount(() => {
    check()
    const timer = setInterval(check, 5000)
    return () => clearInterval(timer)
  })
</script>

<section class="card">
  <h2>Backend</h2>
  <p class="hint">Read from <code>GET /readyz</code>, the endpoint an orchestrator probes.</p>
  <div class="status">
    <span class="dot {ready === null ? '' : ready.status === 'unreachable' ? 'down' : 'up'}"></span>
    <span class="name">API</span>
    {#if ready === null}
      <span>checking…</span>
    {:else if ready.status === 'unreachable'}
      <span>not reachable — is <code>gosei dev</code> running?</span>
    {:else}
      <span>running</span>
    {/if}
  </div>
  <div class="status">
    <span class="dot {db?.status ?? ''}"></span>
    <span class="name">Database</span>
    {#if ready === null}
      <span>checking…</span>
    {:else if !db}
      <span>unknown</span>
    {:else if db.status === 'up'}
      <span>PostgreSQL connected · {db.latencyMs} ms</span>
    {:else}
      <span>not connected: {db.error}</span>
    {/if}
  </div>
</section>
