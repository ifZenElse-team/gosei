<script lang="ts">
  // The start page: what this is, and whether the backend runs.
  import BackendStatus from './BackendStatus.svelte'
  import goseiLogo from './gosei.svg'
  import svelteLogo from './svelte.svg'
</script>

<header>
  <div class="logos">
    <a href="https://github.com/ifzenelse-team/gosei" target="_blank" rel="noreferrer">
      <img src={goseiLogo} alt="gosei logo" />
    </a>
    <span class="plus">+</span>
    <a href="https://svelte.dev" target="_blank" rel="noreferrer">
      <img src={svelteLogo} alt="Svelte logo" />
    </a>
  </div>
  <h1><span>gosei</span> + Svelte</h1>
  <p class="lead">Edit <code>frontend/src/pages/home/ui/HomePage.svelte</code> and save: the page updates in place.</p>
</header>

<BackendStatus />

<section class="card">
  <h2>Try the API</h2>
  <p class="hint">
    The page <a href="/orders">Orders</a> lists, adds, renames and deletes through
    <code>/v1/orders</code>.
    Items are rows of the <code>orders</code> table in PostgreSQL.
  </p>
</section>

<footer>
  <a href="/docs">API documentation</a>
  <a href="https://github.com/ifzenelse-team/gosei/tree/main/docs" target="_blank" rel="noreferrer">gosei guide</a>
  <a href="https://svelte.dev" target="_blank" rel="noreferrer">Svelte</a>
</footer>
