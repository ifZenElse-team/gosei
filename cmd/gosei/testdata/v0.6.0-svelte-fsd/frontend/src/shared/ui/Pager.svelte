<script lang="ts">
  // The pages of a list of the API ({ total, page, pageSize }): which items
  // are shown, and links to the page before and after. The page is in the
  // URL (?page=2), so a reload and the back button keep it.
  import { pageInfo, withPage } from '@/shared/api'

  let { page, pageSize, total }: { page: number; pageSize: number; total: number } = $props()

  const info = $derived(pageInfo({ page, pageSize, total }))
  // The URL of another page: read when the page changes, which changes the URL.
  const at = (to: number) => location.pathname + withPage(location.search, to)
  const previous = $derived(at(Math.min(page, info.pages + 1) - 1))
  const next = $derived(at(page + 1))
</script>

{#if total > 0 || page > 1}
  <nav class="pager" aria-label="Pages">
    <span class="count">{info.from}–{info.to} of {total}</span>
    {#if page > 1}
      <a href={previous}>Previous</a>
    {:else}
      <span aria-disabled="true">Previous</span>
    {/if}
    <span>Page {page} of {info.pages}</span>
    {#if page < info.pages}
      <a href={next}>Next</a>
    {:else}
      <span aria-disabled="true">Next</span>
    {/if}
  </nav>
{/if}
