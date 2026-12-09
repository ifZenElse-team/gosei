// The public API of the order entity: what the rest of the
// application may use of it. The calls of the orders module of the backend
// are in api/; import them from '@/entities/order', not from there.
export type { Order } from './api/orders'
export { createOrder, latestOrders } from './api/orders'
export { default as OrderList } from './ui/OrderList.vue'
