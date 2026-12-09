<script setup lang="ts">
// The newest items, newest first, and how many there are in total.
import type { Order } from '../api/orders'

defineProps<{ items: Order[]; total: number }>()
</script>

<template>
  <p v-if="items.length === 0" class="empty">Nothing yet. Add the first one.</p>
  <template v-else>
    <ul class="items">
      <li v-for="item in items" :key="item.id">
        <span>{{ item.name }}</span>
        <span class="meta" :title="item.id">{{ item.id.slice(0, 8) }} · {{ new Date(item.createdAt).toLocaleTimeString() }}</span>
      </li>
    </ul>
    <p class="empty">
      {{ total }} in total{{ total > items.length ? `, the newest ${items.length} shown` : '' }}.
    </p>
  </template>
</template>
