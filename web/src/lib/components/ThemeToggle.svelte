<script lang="ts">
  import Sun from '@lucide/svelte/icons/sun';
  import Moon from '@lucide/svelte/icons/moon';
  import Monitor from '@lucide/svelte/icons/monitor';
  import { theme, type Theme } from '../state/theme.svelte';

  const options: { value: Theme; label: string; icon: typeof Sun }[] = [
    { value: 'light', label: '라이트 테마', icon: Sun },
    { value: 'dark', label: '다크 테마', icon: Moon },
    { value: 'system', label: '시스템 설정 따르기', icon: Monitor },
  ];
</script>

<div class="inline-flex rounded-lg border border-border p-0.5" role="radiogroup" aria-label="테마">
  {#each options as o (o.value)}
    <button
      type="button"
      role="radio"
      aria-checked={theme.theme === o.value}
      aria-label={o.label}
      data-tooltip={o.label}
      class="inline-flex size-7 items-center pointer-coarse:size-9 justify-center rounded-md text-muted-foreground hover:text-foreground {theme.theme ===
      o.value
        ? 'bg-accent text-foreground'
        : ''}"
      onclick={() => theme.set(o.value)}
    >
      <o.icon class="size-3.5" />
    </button>
  {/each}
</div>
