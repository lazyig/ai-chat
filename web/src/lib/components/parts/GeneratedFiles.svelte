<script lang="ts">
  // Files produced by code execution: raster images inline (lightbox over
  // all images of the message, "첨부로 사용" adds one to the composer) and
  // other files as download chips. Images without known dimensions (over
  // the pixel limits) are chips too.
  import FileText from '@lucide/svelte/icons/file-text';
  import ImageOff from '@lucide/svelte/icons/image-off';
  import Paperclip from '@lucide/svelte/icons/paperclip';
  import { attachmentURL } from '../../api';
  import { isImage, usableGenerated } from '../../state/attachments.svelte';
  import { lightbox } from '../../state/lightbox.svelte';
  import { chat } from '../../state/chat.svelte';
  import { ui } from '../../state/ui.svelte';
  import type { AttachmentMeta } from '../../types';

  let {
    files,
    gallery = files,
    canUse = false,
  }: {
    files: AttachmentMeta[];
    /** All previewable images of the message (lightbox navigation). */
    gallery?: AttachmentMeta[];
    /** Offer "첨부로 사용" (the composer of this conversation). */
    canUse?: boolean;
  } = $props();

  const preview = (a: AttachmentMeta) => isImage(a.mime_type) && !!a.width && !!a.height;
  const images = $derived(files.filter(preview));
  const others = $derived(files.filter((a) => !preview(a)));
  const lightboxImages = $derived(gallery.filter(preview));
  let broken = $state<Record<string, boolean>>({});

  function box(a: AttachmentMeta): { w: number; h: number } {
    const W = a.width ?? 0;
    const H = a.height ?? 0;
    const k = Math.min(320 / W, 240 / H, 1);
    return { w: Math.max(48, Math.round(W * k)), h: Math.max(48, Math.round(H * k)) };
  }
  const fmtSize = (n: number) => (n >= 1 << 20 ? (n / (1 << 20)).toFixed(1) + 'MB' : Math.max(1, Math.round(n / 1024)) + 'KB');

  function use(a: AttachmentMeta) {
    if (chat.current.attachments.addExisting(a)) ui.toast(`${a.filename}을(를) 첨부했습니다`);
    else ui.toast('첨부할 수 없습니다 (이미 첨부했거나 개수 한도)');
  }
</script>

{#if files.length}
  <div class="my-2 flex flex-wrap items-start gap-2" data-generated-files>
    {#each images as a (a.id)}
      {@const b = box(a)}
      {#if broken[a.id]}
        <div class="flex items-center gap-2 rounded-xl border border-border bg-card px-3 py-2 text-xs text-muted-foreground" data-tooltip={a.filename}>
          <ImageOff class="size-4" />파일을 찾을 수 없음
        </div>
      {:else}
        <figure class="group/img relative m-0 max-w-full">
          <button
            type="button"
            class="block max-w-full overflow-hidden rounded-xl border border-border bg-white hover:opacity-90"
            style:width="{b.w}px"
            style:aspect-ratio="{b.w} / {b.h}"
            aria-label="{a.filename} 크게 보기"
            data-tooltip={a.filename}
            onclick={() => lightbox.show(lightboxImages, Math.max(0, lightboxImages.findIndex((x) => x.id === a.id)))}
            data-generated-image
          >
            <img
              src={attachmentURL(a.id)}
              alt={a.filename}
              width={b.w}
              height={b.h}
              loading="lazy"
              decoding="async"
              class="size-full object-contain"
              onerror={() => (broken = { ...broken, [a.id]: true })}
            />
          </button>
          {#if canUse && usableGenerated(a)}
            <button
              type="button"
              class="absolute right-1.5 bottom-1.5 inline-flex items-center gap-1 rounded-md bg-black/60 px-1.5 py-1 text-xs text-white transition-opacity md:can-hover:opacity-0 md:can-hover:group-hover/img:opacity-100 md:can-hover:focus-visible:opacity-100"
              data-tooltip="다음 메시지에 첨부"
              onclick={() => use(a)}
              data-use-attachment
            >
              <Paperclip class="size-3.5" />첨부로 사용
            </button>
          {/if}
        </figure>
      {/if}
    {/each}
    {#each others as a (a.id)}
      <a
        href={attachmentURL(a.id, true)}
        class="flex max-w-64 min-w-0 items-center gap-2 rounded-xl border border-border bg-card px-3 py-2 text-left hover:bg-accent"
        data-tooltip="내려받기"
        download={a.filename}
        data-generated-file
      >
        <FileText class="size-5 shrink-0 text-muted-foreground" />
        <span class="min-w-0">
          <span class="block truncate text-sm">{a.filename}</span>
          <span class="block truncate text-xs text-muted-foreground">{a.mime_type} · {fmtSize(a.size_bytes)}</span>
        </span>
      </a>
    {/each}
  </div>
{/if}
