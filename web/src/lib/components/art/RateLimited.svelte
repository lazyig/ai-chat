<script lang="ts">
  // Too many requests: waiting for the retry time.
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <path d="M36 22v8c0 9 10 11 10 18s-10 9-10 18v8h24v-8c0-9-10-11-10-18s10-9 10-18v-8z" fill="var(--card)" />
  <path d="M40.5 35h15c-1.5 3.5-5 5.5-7.5 8.5-2.5-3-6-5-7.5-8.5z" fill="var(--primary)" stroke="none" />
  <path d="M39 72c.5-5 5-8 9-8s8.5 3 9 8z" fill="var(--primary)" stroke="none" />
  <path d="M48 49v11" stroke="var(--primary)" stroke-dasharray="1 4" />
  <path d="M31 22h34M31 74h34" stroke-width="2.5" />
  <path d="M76 40v6M73 43h6" opacity=".5" />
  <circle cx="20" cy="56" r="1.5" opacity=".5" />
</svg>
