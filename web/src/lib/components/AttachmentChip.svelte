<script lang="ts">
  // One unsent attachment: thumbnail (image) or file icon, upload progress
  // ring, error with retry, expiry, model support warning, remove.
  import X from '@lucide/svelte/icons/x';
  import FileText from '@lucide/svelte/icons/file-text';
  import FileSpreadsheet from '@lucide/svelte/icons/file-spreadsheet';
  import FileCode from '@lucide/svelte/icons/file-code';
  import ImageOff from '@lucide/svelte/icons/image-off';
  import { extLabel, iconKind } from '../filetypes';
  import RotateCw from '@lucide/svelte/icons/rotate-cw';
  import TriangleAlert from '@lucide/svelte/icons/triangle-alert';
  import type { AttachmentList, Chip } from '../state/attachments.svelte';

  let { chip, list, warning = '' }: { chip: Chip; list: AttachmentList; warning?: string } = $props();

  const thumb = $derived(list.thumb(chip));
  /** The thumbnail that failed to decode (a corrupt image): the file icon instead. */
  let broken = $state('');
  const ext = $derived(extLabel(chip.name, chip.mime));
  const Icon = $derived(thumb && thumb === broken ? ImageOff : { sheet: FileSpreadsheet, code: FileCode, doc: FileText }[iconKind(chip.mime)]);
  const pending = $derived(chip.status === 'preparing' || chip.status === 'uploading');
  const failed = $derived(chip.status === 'error' || chip.status === 'expired');
  const pct = $derived(Math.round(chip.progress * 100));
  // Progress ring geometry (r = 14 in a 36 box).
  const C = 2 * Math.PI * 14;
  const sizeLabel = $derived(
    chip.size >= 1 << 20 ? (chip.size / (1 << 20)).toFixed(1) + 'MB' : chip.size < 1024 ? chip.size + 'B' : Math.round(chip.size / 1024) + 'KB',
  );
  const title = $derived(
    [chip.name, sizeLabel, chip.error, failed ? chip.errorDetail : warning, chip.status === 'uploading' ? `업로드 ${pct}%` : chip.status === 'preparing' ? '준비 중' : '']
      .filter(Boolean)
      .join(' · '),
  );
</script>

<div
  class="group/chip relative flex h-14 max-w-56 items-center gap-2 rounded-xl border bg-background pr-7 text-left {failed
    ? 'border-danger/50'
    : warning
      ? 'border-amber-500/50'
      : 'border-border'}"
  data-tooltip={title}
  data-attachment-chip={chip.status}
  data-attachment-id={chip.meta?.id}
>
  <div class="relative ml-1 size-12 shrink-0 overflow-hidden rounded-lg bg-accent">
    {#if thumb && thumb !== broken}
      <img src={thumb} alt="" class="size-full object-cover {pending ? 'opacity-60' : ''}" onerror={() => (broken = thumb)} />
    {:else}
      <div class="flex size-full flex-col items-center justify-center gap-0.5 text-muted-foreground" data-file-ext={ext}>
        <Icon class="size-5" />{#if ext}<span class="text-[9px] leading-none font-semibold tracking-wide">{ext}</span>{/if}
      </div>
    {/if}
    {#if pending}
      <svg class="absolute inset-0 m-auto size-9 -rotate-90" viewBox="0 0 36 36" role="progressbar" aria-label="업로드 진행률" aria-valuenow={pct} aria-valuemin={0} aria-valuemax={100}>
        <circle cx="18" cy="18" r="14" fill="none" stroke="currentColor" stroke-width="3" class="text-black/20 dark:text-white/20" />
        <circle
          cx="18"
          cy="18"
          r="14"
          fill="none"
          stroke="currentColor"
          stroke-width="3"
          stroke-linecap="round"
          class="text-primary transition-[stroke-dashoffset] duration-200 {chip.status === 'preparing' ? 'animate-pulse' : ''}"
          stroke-dasharray={C}
          stroke-dashoffset={C * (1 - (chip.status === 'preparing' ? 0.1 : Math.max(0.04, chip.progress)))}
        />
      </svg>
    {/if}
  </div>
  <div class="min-w-0 py-1">
    <div class="truncate text-xs font-medium">{chip.name}</div>
    <div class="flex items-center gap-1 truncate text-[11px] {failed ? 'text-danger' : 'text-muted-foreground'}">
      {#if failed}
        <span class="truncate">{chip.error || '업로드 실패'}</span>
        {#if list.canRetry(chip)}
          <button
            type="button"
            class="relative inline-flex shrink-0 items-center gap-0.5 font-medium text-primary hover:underline pointer-coarse:after:absolute pointer-coarse:after:-inset-x-1.5 pointer-coarse:after:-inset-y-3"
            data-tooltip="업로드 다시 시도"
            onclick={() => list.retry(chip.key)}
          >
            <RotateCw class="size-3" />다시 시도
          </button>
        {/if}
      {:else if pending}
        <span>{chip.status === 'preparing' ? '준비 중…' : `${pct}%`}</span>
      {:else if warning}
        <TriangleAlert class="size-3 shrink-0 text-amber-600" /><span class="truncate">{warning}</span>
      {:else}
        <span>{sizeLabel}</span>
      {/if}
    </div>
  </div>
  <button
    type="button"
    class="absolute top-1 right-1 rounded-full p-0.5 text-muted-foreground hover:bg-accent hover:text-foreground pointer-coarse:after:absolute pointer-coarse:after:-inset-3 pointer-coarse:after:rounded-full"
    aria-label="{chip.name} 첨부 제거"
    data-tooltip="첨부 제거"
    onclick={() => list.remove(chip.key)}
  >
    <X class="size-3.5" />
  </button>
</div>
