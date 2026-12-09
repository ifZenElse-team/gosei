<script setup lang="ts">
// Calls the API of the orders module: creates items and lists the newest.
import { onMounted, ref } from 'vue'
import { type Order, OrderList, latestOrders } from '@/entities/order'
import { CreateOrderForm } from '@/features/create-order'
import { describeError } from '@/shared/api'

const items = ref<Order[]>([])
const total = ref(0)
const error = ref('')

async function load() {
  try {
    const latest = await latestOrders(5)
    items.value = latest.items
    total.value = latest.total
    error.value = ''
  } catch (e) {
    error.value = describeError(e)
  }
}

onMounted(load)
</script>

<template>
  <section class="card">
    <h2>Try the API</h2>
    <p class="hint">
      The form sends <code>POST /v1/orders</code>; the list is <code>GET /v1/orders</code>.
      Items are kept in memory: restart the backend and they are gone.
      Submit an empty name to see how the backend reports a validation error.
    </p>
    <CreateOrderForm @created="load" />
    <p v-if="error" class="error">{{ error }}</p>
    <OrderList :items="items" :total="total" />
  </section>
</template>
