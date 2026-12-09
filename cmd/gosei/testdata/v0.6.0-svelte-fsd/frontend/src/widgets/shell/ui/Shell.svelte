<script lang="ts">
  // The frame of every page: the bar with the navigation and who is
  // signed in, and the page below it. The navigation lists the pages that
  // have a label, but those that need a role the user lacks.
  import { createMutation, createQuery, useQueryClient } from '@tanstack/svelte-query'
  import type { Snippet } from 'svelte'
  import { type Access, belongsTo, mayOpen, meQuery, signInRoute, signOutMutation } from '@/shared/api'

  /** An entry of the navigation: a page of routes.ts with a label. */
  type Entry = { path: string; label?: string; access?: Access }
  let {
    pages,
    isCurrent,
    onsignedout,
    children,
  }: { pages: readonly Entry[]; isCurrent: (path: string) => boolean; onsignedout: () => void; children: Snippet } = $props()

  const me = createQuery(() => meQuery)
  const user = $derived(me.data ?? null)
  const navigation = $derived(pages.filter((page) => page.label && mayOpen(user, page.access)))

  const queryClient = useQueryClient()
  const signOut = createMutation(() => ({
    ...signOutMutation,
    onSuccess: () => {
      // What was asked as this user is not for whoever comes next.
      queryClient.removeQueries({ predicate: (query) => !belongsTo(query.queryKey, '/v1/auth') })
      onsignedout()
    },
  }))
</script>

<header class="bar">
  <a href="/" class="brand">shop</a>
  <nav aria-label="Main">
    {#each navigation as page (page.path)}
      <a href={page.path} aria-current={isCurrent(page.path) ? 'page' : undefined}>{page.label}</a>
    {/each}
  </nav>
  <div class="who">
    {#if user}
      <span>{user.email || user.id}</span>
      <button type="button" class="secondary" disabled={signOut.isPending} onclick={() => signOut.mutate(undefined)}>Sign out</button>
    {:else}
      <a href={signInRoute}>Sign in</a>
    {/if}
  </div>
</header>
<main>
  {@render children()}
</main>
