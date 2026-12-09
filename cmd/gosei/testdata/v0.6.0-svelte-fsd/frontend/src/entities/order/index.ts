// The public API of the order entity: what the rest of the
// application may use of it. The orders module of the API is in api/;
// import it from '@/entities/order', not from there.
export type { Order } from './api/orders'
export { orderMutations, orderQueries } from './api/orders'
export { default as OrderList } from './ui/OrderList.svelte'
