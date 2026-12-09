<script lang="ts">
  // Deletes a order, once the user confirms.
  import { createMutation } from '@tanstack/svelte-query'
  import { type Order, orderMutations } from '@/entities/order'
  import { userMessage } from '@/shared/api'

  let { item }: { item: Order } = $props()

  const remove = createMutation(() => orderMutations.delete)

  function confirmAndDelete() {
    if (confirm(`Delete “${item.name}”?`)) {
      remove.mutate({ params: { path: { id: item.id } } })
    }
  }
</script>

<button type="button" class="secondary danger" disabled={remove.isPending} aria-label="Delete {item.name}" onclick={confirmAndDelete}>Delete</button>
{#if remove.error}
  <span class="field-error" role="alert">{userMessage(remove.error)}</span>
{/if}
