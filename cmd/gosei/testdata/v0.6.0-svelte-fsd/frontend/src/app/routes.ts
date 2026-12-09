// The pages of the application, in the order of the navigation: the one
// place that says which pages exist, at which path, who may open them and
// what the navigation calls them. A page's component is loaded the first
// time it is opened. router.ts makes the router of them, and adds the
// sign-in page.
import type { Component } from 'svelte'
import type { Access } from '@/shared/api'

/** A page of the application. */
export type Page = {
  /** Its path: '/orders'; '/orders/:id' takes a parameter. */
  path: `/${string}`
  /** Its entry in the navigation; a page without one is reached by links. */
  label?: string
  /**
   * false: the page is drawn alone, without the shell — a public page
   * opened from a link in an e-mail, a page to print. It is inside the
   * shell when not given.
   */
  shell?: false
  /** Who may open it; anybody, when it is not given. */
  access?: Access
  /**
   * Loads its component: written as () => import(…), the form by which
   * sv-router tells a page loaded when first opened from a component.
   */
  load: () => Promise<{ default: Component }>
}

// "gosei gen module" adds the page of a new module above the line
// "gosei:pages": keep the line where the next page should go.
export const pages: Page[] = [
  { path: '/', label: 'Home', load: () => import('@/pages/home').then((m) => ({ default: m.HomePage })) },
  { path: '/orders', label: 'Orders', access: { signedIn: true }, load: () => import('@/pages/orders').then((m) => ({ default: m.OrdersPage })) },
  // gosei:pages
]

/** Whether pathname is a path of the page: '/orders/:id' is at '/orders/42'. */
export function isAt(page: Page, pathname: string): boolean {
  const parts = (path: string) => path.replace(/\/+$/, '').split('/').slice(1)
  const want = parts(page.path)
  const have = parts(pathname)
  return want.length === have.length && want.every((part, i) => part.startsWith(':') || part.toLowerCase() === have[i].toLowerCase())
}
