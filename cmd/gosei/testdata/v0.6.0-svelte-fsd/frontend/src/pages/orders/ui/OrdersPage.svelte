<script lang="ts">
  // The orders of the orders module, newest first: add, rename, delete.
  import { createQuery, keepPreviousData } from '@tanstack/svelte-query'
  import { searchParams } from 'sv-router'
  import { type Order, OrderList, orderQueries } from '@/entities/order'
  import { DeleteOrderButton } from '@/features/delete-order'
  import { OrderForm } from '@/features/save-order'
  import { pageOf, pageParam, userMessage } from '@/shared/api'
  import { Pager } from '@/shared/ui'

  const page = $derived(pageOf(searchParams.get(pageParam)))
  // The page shown stays on screen while the next one loads.
  const list = createQuery(() => ({ ...orderQueries.page(page), placeholderData: keepPreviousData }))
  let editing = $state<Order | null>(null)
</script>

<section class="card">
  <h1>Orders</h1>
  <p class="hint">
    <code>/v1/orders</code>: the form adds one, or renames the one being edited; what the backend refuses is shown
    under the field.
  </p>
  {#if editing}
    {#key editing.id}
      <OrderForm item={editing} ondone={() => (editing = null)} />
    {/key}
  {:else}
    <OrderForm />
  {/if}
  {#if list.error}
    <p class="error" role="alert">{userMessage(list.error)}</p>
  {/if}
  {#if list.data}
    <OrderList items={list.data.items}>
      {#snippet actions(item: Order)}
        <button type="button" class="secondary" aria-label="Edit {item.name}" onclick={() => (editing = item)}>Edit</button>
        <DeleteOrderButton {item} />
      {/snippet}
    </OrderList>
    <Pager page={list.data.page} pageSize={list.data.pageSize} total={list.data.total} />
  {/if}
</section>
