<script setup lang="ts">
// The start page: composed of its own blocks and of the slices below.
import BackendStatus from './BackendStatus.vue'
import Demo from './Demo.vue'
import goseiLogo from './gosei.svg'
import vueLogo from './vue.svg'
</script>

<template>
  <main>
    <header>
      <div class="logos">
        <a href="https://github.com/ifzenelse-team/gosei" target="_blank" rel="noreferrer">
          <img :src="goseiLogo" alt="gosei logo" />
        </a>
        <span class="plus">+</span>
        <a href="https://vuejs.org" target="_blank" rel="noreferrer">
          <img :src="vueLogo" alt="Vue logo" />
        </a>
      </div>
      <h1><span>gosei</span> + Vue</h1>
      <p class="lead">Edit <code>frontend/src/pages/home/ui/HomePage.vue</code> and save: the page updates in place.</p>
    </header>

    <BackendStatus />
    <Demo />

    <footer>
      <a href="/docs">API documentation</a>
      <a href="https://github.com/ifzenelse-team/gosei/tree/main/docs" target="_blank" rel="noreferrer">gosei guide</a>
      <a href="https://vuejs.org" target="_blank" rel="noreferrer">Vue</a>
    </footer>
  </main>
</template>
