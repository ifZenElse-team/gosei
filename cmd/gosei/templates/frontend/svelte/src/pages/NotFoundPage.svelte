<script lang="ts">
  // The page for a path no page of routes.ts has.
  import type { RouteProps } from 'sv-router'

  let { route }: RouteProps = $props()
</script>

<section class="card">
  <h1>Page not found</h1>
  <p>There is no page at <code>{route.pathname}</code>. <a href="/">Go to the start page</a>.</p>
</section>
