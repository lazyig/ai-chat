<script lang="ts">
  // The guest left the share session.
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <path d="M12 74h14M58 74h26" />
  <rect x="26" y="20" width="32" height="54" rx="2" fill="var(--primary)" fill-opacity=".18" />
  <path d="M26 20l20 6v52l-20-4z" fill="var(--card)" />
  <circle cx="41" cy="51" r="1.5" fill="currentColor" stroke="none" />
  <path d="M64 48h20M77 41l7 7-7 7" stroke="var(--primary)" stroke-width="2.5" />
</svg>
