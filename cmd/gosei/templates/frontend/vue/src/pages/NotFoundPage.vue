<script setup lang="ts">
// The page for a path no page of routes.ts has.
import { RouterLink, useRoute } from 'vue-router'

const route = useRoute()
</script>

<template>
  <section class="card">
    <h1>Page not found</h1>
    <p>
      There is no page at <code>{{ route.path }}</code>. <RouterLink to="/">Go to the start page</RouterLink>.
    </p>
  </section>
</template>
