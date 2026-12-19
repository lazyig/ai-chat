<script lang="ts">
  // No conversations yet.
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { class: klass = 'size-24' }: { class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <path d="M22 22h34a6 6 0 0 1 6 6v16a6 6 0 0 1-6 6H36l-8 7v-7h-6a6 6 0 0 1-6-6V28a6 6 0 0 1 6-6z" fill="var(--card)" />
  <path d="M24 32h26M24 40h15" opacity=".45" />
  <path d="M44 44h30a6 6 0 0 1 6 6v14a6 6 0 0 1-6 6h-4v7l-8-7H44a6 6 0 0 1-6-6V50a6 6 0 0 1 6-6z" fill="var(--card)" />
  <circle cx="51" cy="57" r="1.8" fill="var(--primary)" stroke="none" />
  <circle cx="59" cy="57" r="1.8" fill="var(--primary)" stroke="none" />
  <circle cx="67" cy="57" r="1.8" fill="var(--primary)" stroke="none" />
  <path d="M74 21l1.2 3.8 3.8 1.2-3.8 1.2-1.2 3.8-1.2-3.8-3.8-1.2 3.8-1.2z" fill="var(--primary)" stroke="none" />
</svg>
