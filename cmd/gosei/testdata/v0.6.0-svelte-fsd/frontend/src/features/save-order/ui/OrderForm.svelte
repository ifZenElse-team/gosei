<script lang="ts">
  // Adds a order, or changes the one given. The backend validates the
  // request: what it refuses is shown under the field it names, the rest once
  // under the form.
  import { createMutation } from '@tanstack/svelte-query'
  import { type Order, orderMutations } from '@/entities/order'
  import { formErrors } from '@/shared/api'

  let { item, ondone }: { item?: Order; ondone?: () => void } = $props()

  const id = $props.id()
  // The form starts from the item; it is created anew for another one.
  // svelte-ignore state_referenced_locally
  let name = $state(item?.name ?? '')
  const create = createMutation(() => orderMutations.create)
  const update = createMutation(() => orderMutations.update)
  const saving = $derived(item ? update : create)
  const errors = $derived(formErrors(saving.error, ['name']))

  function submit(event: SubmitEvent) {
    event.preventDefault()
    if (item) {
      update.mutate({ params: { path: { id: item.id } }, body: { name } }, { onSuccess: () => ondone?.() })
    } else {
      create.mutate({ body: { name } }, { onSuccess: () => (name = '') })
    }
  }
</script>

<form class="entry" onsubmit={submit} novalidate>
  <div class="field">
    <label for="{id}-name">{item ? 'New name' : 'Name'}</label>
    <!-- svelte-ignore a11y_autofocus -->
    <input
      id="{id}-name"
      bind:value={name}
      aria-invalid={errors.fields.name ? true : undefined}
      aria-describedby={errors.fields.name ? `${id}-name-error` : undefined}
      autofocus={item !== undefined}
    />
    {#if errors.fields.name}
      <small id="{id}-name-error" class="field-error">{errors.fields.name}</small>
    {/if}
  </div>
  <div class="buttons">
    <button type="submit" disabled={saving.isPending}>{item ? 'Save' : 'Add'}</button>
    {#if item}
      <button type="button" class="secondary" onclick={() => ondone?.()}>Cancel</button>
    {/if}
  </div>
  {#if errors.message}
    <p class="error" role="alert">{errors.message}</p>
  {/if}
</form>
