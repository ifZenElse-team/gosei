<script lang="ts">
  // A page of orders in a table; actions is what can be done with each.
  import type { Snippet } from 'svelte'
  import type { Order } from '../api/orders'

  let { items, actions }: { items: Order[]; actions: Snippet<[Order]> } = $props()
</script>

{#if items.length === 0}
  <p class="empty">Nothing here yet.</p>
{:else}
  <table class="items">
    <thead>
      <tr>
        <th scope="col">Name</th>
        <th scope="col">Created</th>
        <th scope="col"><span class="visually-hidden">Actions</span></th>
      </tr>
    </thead>
    <tbody>
      {#each items as item (item.id)}
        <tr>
          <td>{item.name}</td>
          <td class="meta" title={item.id}>
            <time datetime={item.createdAt}>{new Date(item.createdAt).toLocaleString()}</time>
          </td>
          <td class="actions">{@render actions(item)}</td>
        </tr>
      {/each}
    </tbody>
  </table>
{/if}
