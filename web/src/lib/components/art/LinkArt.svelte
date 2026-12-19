<script lang="ts" module>
  export type LinkArtKind = 'expired' | 'revoked' | 'paused' | 'off' | 'missing' | 'reopen' | 'empty';
</script>

<script lang="ts">
  // A share link and what happened to it: the chain with a badge per state
  // ('empty': no link yet, whole chain with an add badge).
  // Spot illustration (96 box): strokes follow the text colour, fills the theme tokens.
  let { kind, class: klass = 'size-24' }: { kind: LinkArtKind; class?: string } = $props();
</script>

<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 96 96" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class={klass}>
  <circle cx="48" cy="48" r="40" fill="var(--accent)" stroke="none" />
  <g transform="rotate(-45 48 48)" stroke-width="2.5">
    <path d="M36 36H24a12 12 0 0 0 0 24h12" />
    <path d="M60 36h12a12 12 0 0 1 0 24H60" />
    {#if kind === 'empty'}<path d="M38 48h20" />{/if}
  </g>
  {#if kind === 'empty'}
    <circle cx="71" cy="69" r="10" fill="var(--primary)" stroke="none" />
    <path d="M71 64.5v9M66.5 69h9" stroke="var(--primary-foreground)" stroke-width="2.5" />
    <path d="M24 18l1.44 4.56 4.56 1.44-4.56 1.44-1.44 4.56-1.44-4.56-4.56-1.44 4.56-1.44z" fill="var(--primary)" stroke="none" />
    <circle cx="76" cy="26" r="1.5" opacity=".5" />
  {:else}
    <circle cx="48" cy="48" r="18" fill="var(--card)" />
    {#if kind === 'expired'}
      <path d="M48 37v11l7 4" stroke="var(--primary)" stroke-width="2.5" />
      <path d="M48 32.5v1.5M63.5 48H62M48 63.5V62M32.5 48H34" opacity=".5" />
    {:else if kind === 'revoked'}
      <path d="M35.3 35.3l25.4 25.4" stroke="var(--danger)" stroke-width="2.5" />
    {:else if kind === 'paused'}
      <path d="M43 40v16M53 40v16" stroke="var(--primary)" stroke-width="3.5" />
    {:else if kind === 'off'}
      <path d="M41.5 42a10 10 0 1 0 13 0M48 37v10" stroke="var(--primary)" stroke-width="2.5" />
    {:else if kind === 'reopen'}
      <path d="M45 38.5l-2.5 19M55.5 38.5l-2.5 19M38.5 44.5h20M37.5 52h20" stroke="var(--primary)" stroke-width="2.5" />
    {:else}
      <g transform="translate(30 30) scale(1.5)" stroke="var(--primary)" stroke-width="1.67">
        <path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3" />
        <path d="M12 17h.01" />
      </g>
    {/if}
  {/if}
</svg>
