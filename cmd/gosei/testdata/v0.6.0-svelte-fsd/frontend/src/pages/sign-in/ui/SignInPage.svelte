<script lang="ts">
  // Signs in with an e-mail address and a password, then goes on to the page
  // that sent the browser here (?next=), or to the start page.
  import { createMutation, createQuery, useQueryClient } from '@tanstack/svelte-query'
  import { searchParams } from 'sv-router'
  import { formErrors, meQuery, safeNext, signInMutation } from '@/shared/api'

  const id = $props.id()
  // Read once: the page leaves when it has the answer.
  const next = safeNext(searchParams.get('next')?.toString())
  const me = createQuery(() => meQuery)
  const queryClient = useQueryClient()

  let email = $state('')
  let password = $state('')
  const signIn = createMutation(() => ({
    ...signInMutation,
    onSuccess: async () => {
      // Everything asked so far was asked as nobody.
      await queryClient.resetQueries()
      goNext()
    },
  }))
  const errors = $derived(formErrors(signIn.error, ['email', 'password']))

  // On to the next page, in place of this one in the history. sv-router
  // follows the history; the router itself is the application's (app/), which a
  // page does not import.
  function goNext() {
    history.replaceState(history.state, '', next)
    dispatchEvent(new PopStateEvent('popstate'))
  }

  // Signed in already: on to the next page.
  $effect(() => {
    if (me.data) goNext()
  })

  function submit(event: SubmitEvent) {
    event.preventDefault()
    signIn.mutate({ body: { email, password } })
  }
</script>

<section class="card narrow">
  <h1>Sign in</h1>
  <form class="stack" onsubmit={submit} novalidate>
    <div class="field">
      <label for="{id}-email">E-mail</label>
      <!-- svelte-ignore a11y_autofocus -->
      <input
        id="{id}-email"
        type="email"
        bind:value={email}
        autocomplete="username"
        aria-invalid={errors.fields.email ? true : undefined}
        aria-describedby={errors.fields.email ? `${id}-email-error` : undefined}
        autofocus
      />
      {#if errors.fields.email}
        <small id="{id}-email-error" class="field-error">{errors.fields.email}</small>
      {/if}
    </div>
    <div class="field">
      <label for="{id}-password">Password</label>
      <input
        id="{id}-password"
        type="password"
        bind:value={password}
        autocomplete="current-password"
        aria-invalid={errors.fields.password ? true : undefined}
        aria-describedby={errors.fields.password ? `${id}-password-error` : undefined}
      />
      {#if errors.fields.password}
        <small id="{id}-password-error" class="field-error">{errors.fields.password}</small>
      {/if}
    </div>
    {#if errors.message}
      <p class="error" role="alert">{errors.message}</p>
    {/if}
    <button type="submit" disabled={signIn.isPending}>Sign in</button>
  </form>
  <p class="hint">Accounts are created with <code>gosei users create you@example.com</code>.</p>
</section>
