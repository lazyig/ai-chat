<script lang="ts">
  import { codeWrap, mdLibs, renderBlock, setCodeWrap } from '../../markdown.svelte';
  import { splitBlocks } from '../../markdownBlocks';
  import type { AttachmentMeta } from '../../types';
  import { copyText, ui } from '../../state/ui.svelte';

  let { content, streaming = false, sandboxFiles }: {
    content: string;
    streaming?: boolean;
    sandboxFiles?: ReadonlyMap<string, AttachmentMeta>;
  } = $props();

  // Content is rendered per top-level block (splitBlocks): finished blocks
  // come from the shared render cache (renderBlock) and only the growing
  // tail is re-rendered on each streaming frame. Each piece is a separate
  // {@html}, so the DOM of unchanged blocks is left alone (a wrap toggle
  // survives streaming), and the end of the stream only re-renders the
  // tail. Every piece is sanitized on its own; splitBlocks only cuts where
  // the pieces should render like the whole (a tested heuristic; it stops
  // splitting for reference links and wrapping HTML).
  // Reading mdLibs.version re-renders once highlight.js / KaTeX finish loading.
  const parts = $derived.by(() => {
    void mdLibs.version;
    const { blocks, tail } = splitBlocks(content);
    const out = blocks.map((b) => renderBlock(b, false, sandboxFiles));
    if (tail) out.push(renderBlock(tail, streaming, sandboxFiles));
    return out;
  });

  let el: HTMLDivElement | undefined = $state();

  // Delegated handler for code-block buttons (rendered as HTML strings).
  $effect(() => {
    if (!el) return;
    const node = el;
    const timers = new Set<ReturnType<typeof setTimeout>>();
    const onClick = async (e: MouseEvent) => {
      const target = e.target as HTMLElement;
      const wrap = target.closest<HTMLButtonElement>('button[data-wrap-code]');
      if (wrap) {
        // A preference for all code blocks (it survives re-renders, e.g.
        // the end of a stream, and reloads). Keep the clicked header in
        // place while the blocks above re-flow.
        const top = wrap.getBoundingClientRect().top;
        setCodeWrap(!codeWrap.on);
        ui.announce(codeWrap.on ? '코드 줄바꿈 켬' : '코드 줄바꿈 끔');
        requestAnimationFrame(() => {
          const scroller = scrollParent(wrap);
          const dy = wrap.isConnected ? wrap.getBoundingClientRect().top - top : 0;
          if (scroller && Math.abs(dy) > 1) scroller.scrollTop += dy;
        });
        return;
      }
      const btn = target.closest<HTMLButtonElement>('button[data-copy-code]');
      if (!btn) return;
      const code = btn.closest('.code-block')?.querySelector('code')?.textContent ?? '';
      const label = btn.querySelector('span');
      if ((await copyText(code)) && label) {
        label.textContent = '복사됨';
        btn.dataset.tooltip = '복사됨';
        btn.classList.add('copied');
        ui.announce('코드를 복사했습니다');
        const t = setTimeout(() => {
          timers.delete(t);
          label.textContent = '복사';
          btn.dataset.tooltip = '코드 복사';
          btn.classList.remove('copied');
        }, 1500);
        timers.add(t);
      }
    };
    // Horizontal scroll of a code block: drop the right-edge fade at the
    // end, and bring it back when scrolled away from the end again.
    const onScroll = (e: Event) => {
      const t = e.target;
      if (t instanceof HTMLPreElement && t.parentElement?.classList.contains('code-block')) markOverflow(t);
    };
    node.addEventListener('click', onClick);
    node.addEventListener('scroll', onScroll, { capture: true, passive: true });
    return () => {
      node.removeEventListener('click', onClick);
      node.removeEventListener('scroll', onScroll, { capture: true });
      for (const t of timers) clearTimeout(t);
    };
  });

  function scrollParent(n: Element): Element | null {
    for (let p = n.parentElement; p; p = p.parentElement) {
      if (p.scrollHeight > p.clientHeight && /auto|scroll/.test(getComputedStyle(p).overflowY)) return p;
    }
    return null;
  }

  /** data-overflow="right" while a code block has hidden text to its right. */
  function markOverflow(pre: HTMLPreElement) {
    const more = pre.scrollWidth - pre.clientWidth - pre.scrollLeft > 1;
    if (more) pre.setAttribute('data-overflow', 'right');
    else pre.removeAttribute('data-overflow');
  }

  // After each render (the HTML strings carry no per-view state): the wrap
  // buttons' pressed state, and which code blocks overflow. Measured in a
  // frame, once per batch of streaming updates; again when the width changes.
  $effect(() => {
    if (!el) return;
    const node = el;
    void parts;
    const on = codeWrap.on;
    for (const b of node.querySelectorAll('button[data-wrap-code]')) b.setAttribute('aria-pressed', String(on));
    const measure = () => {
      for (const pre of node.querySelectorAll<HTMLPreElement>('.code-block > pre')) markOverflow(pre);
    };
    const raf = requestAnimationFrame(measure);
    return () => cancelAnimationFrame(raf);
  });

  $effect(() => {
    if (!el || typeof ResizeObserver === 'undefined') return;
    const node = el;
    let width = node.clientWidth;
    const ro = new ResizeObserver(() => {
      if (node.clientWidth === width) return;
      width = node.clientWidth;
      for (const pre of node.querySelectorAll<HTMLPreElement>('.code-block > pre')) markOverflow(pre);
    });
    ro.observe(node);
    return () => ro.disconnect();
  });
</script>

<div bind:this={el} class="markdown" class:streaming-caret={streaming} class:wrap-code={codeWrap.on}>
  {#each parts as html, i (i)}
    <!-- eslint-disable-next-line svelte/no-at-html-tags -- sanitized by DOMPurify -->
    {@html html}
  {/each}
</div>
