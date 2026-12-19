<script lang="ts">
  // A search with no matching result.
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <circle cx="44" cy="44" r="19" fill="var(--card)" />
  <path d="M58 58l16 16" stroke-width="4" />
  <path d="M35 40h18M35 48h10" opacity=".45" />
  <path d="M70 22v6M67 25h6" stroke="var(--primary)" />
  <circle cx="20" cy="70" r="1.5" opacity=".5" />
</svg>
