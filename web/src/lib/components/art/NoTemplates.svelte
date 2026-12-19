<script lang="ts">
  // No share link templates yet.
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <rect x="32" y="18" width="44" height="52" rx="5" fill="var(--card)" opacity=".7" />
  <rect x="20" y="26" width="44" height="52" rx="5" fill="var(--card)" />
  <path d="M28 38h18" stroke="var(--primary)" stroke-width="2.5" />
  <path d="M28 48h28M28 56h28M28 64h15" opacity=".45" />
  <path d="M78 71l1.2 3.8 3.8 1.2-3.8 1.2-1.2 3.8-1.2-3.8-3.8-1.2 3.8-1.2z" fill="var(--primary)" stroke="none" />
</svg>
