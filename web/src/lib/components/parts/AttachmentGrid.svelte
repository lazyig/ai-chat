<script lang="ts">
  // Attachments of a sent user message: image thumbnails (open the
  // lightbox) and file chips (download).
  import FileText from '@lucide/svelte/icons/file-text';
  import ImageOff from '@lucide/svelte/icons/image-off';
  import { attachmentURL } from '../../api';
  import { isImage } from '../../state/attachments.svelte';
  import { lightbox } from '../../state/lightbox.svelte';
  import type { AttachmentMeta } from '../../types';

  let { attachments }: { attachments: AttachmentMeta[] } = $props();

  const images = $derived(attachments.filter((a) => isImage(a.mime_type)));
  const files = $derived(attachments.filter((a) => !isImage(a.mime_type)));
  let broken = $state<Record<string, boolean>>({});

  // Thumbnail box: at most 12rem high/wide, keeping the aspect ratio.
  function box(a: AttachmentMeta): { w: number; h: number } {
    const W = a.width ?? 0;
    const H = a.height ?? 0;
    if (!W || !H) return { w: 192, h: 192 };
    const k = Math.min(192 / W, 192 / H, 1);
    return { w: Math.max(48, Math.round(W * k)), h: Math.max(48, Math.round(H * k)) };
  }
  const fmtSize = (n: number) => (n >= 1 << 20 ? (n / (1 << 20)).toFixed(1) + 'MB' : Math.max(1, Math.round(n / 1024)) + 'KB');
</script>

{#if attachments.length}
  <div class="flex max-w-[85%] flex-wrap justify-end gap-2" data-attachment-grid>
    {#each images as a, k (a.id)}
      {@const b = box(a)}
      {#if broken[a.id]}
        <div class="flex items-center gap-2 rounded-xl border border-border bg-card px-3 py-2 text-xs text-muted-foreground" data-tooltip={a.filename}>
          <ImageOff class="size-4" />파일을 찾을 수 없음
        </div>
      {:else}
        <button
          type="button"
          class="overflow-hidden rounded-xl border border-border bg-accent hover:opacity-90"
          style:width="{b.w}px"
          style:height="{b.h}px"
          aria-label="{a.filename} 크게 보기"
          data-tooltip={a.filename}
          onclick={() => lightbox.show(images, k)}
        >
          <img
            src={attachmentURL(a.id)}
            alt={a.filename}
            width={b.w}
            height={b.h}
            loading="lazy"
            decoding="async"
            class="size-full object-cover"
            onerror={() => (broken = { ...broken, [a.id]: true })}
          />
        </button>
      {/if}
    {/each}
    {#each files as a (a.id)}
      <a
        href={attachmentURL(a.id, true)}
        class="flex max-w-64 items-center gap-2 rounded-xl border border-border bg-card px-3 py-2 text-left hover:bg-accent"
        data-tooltip="내려받기"
        download={a.filename}
      >
        <FileText class="size-5 shrink-0 text-muted-foreground" />
        <span class="min-w-0">
          <span class="block truncate text-sm">{a.filename}</span>
          <span class="block text-xs text-muted-foreground">{a.mime_type === 'application/pdf' ? 'PDF' : a.mime_type} · {fmtSize(a.size_bytes)}</span>
        </span>
      </a>
    {/each}
  </div>
{/if}
