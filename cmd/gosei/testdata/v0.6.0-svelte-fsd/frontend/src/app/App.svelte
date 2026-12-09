<script lang="ts">
  // The root of the application: the query client, and the shell with the
  // page of the router in it — or the page alone, when routes.ts says so.
  import { QueryClientProvider } from '@tanstack/svelte-query'
  import { Router } from 'sv-router'
  import { queryClient } from '@/shared/api'
  import { Shell } from '@/widgets/shell'
  import { isCurrent, router, withShell } from './router'
  import { pages } from './routes'
</script>

<QueryClientProvider client={queryClient}>
  {#if withShell()}
    <Shell {pages} {isCurrent} onsignedout={() => router.navigate('/')}>
      <Router />
    </Shell>
  {:else}
    <Router />
  {/if}
</QueryClientProvider>
