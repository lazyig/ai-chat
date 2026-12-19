<script lang="ts">
  // The message's source list (B1 simple form, no inline markers): number,
  // domain and title link per source; Gemini search queries and Search
  // Suggestions (a sandboxed same-origin iframe with its own CSP).
  import Globe from '@lucide/svelte/icons/globe';
  import { searchSuggestionURL } from '../../api';
  import type { WebSource } from '../../types';

  let {
    sources,
    queries = [],
    suggestionFor = null,
  }: {
    sources: WebSource[];
    queries?: string[];
    /** Message id whose Search Suggestions to show (null: none / not saved yet). */
    suggestionFor?: string | null;
  } = $props();

  function domain(u: string): string {
    try {
      return new URL(u).hostname.replace(/^www\./, '');
    } catch {
      return u;
    }
  }
  /** Gemini sources are redirect links; their title is the site's domain. */
  const redirect = (u: string) => domain(u) === 'vertexaisearch.cloud.google.com';

  // Long lists show the first few; the rest open on request. A list only
  // one longer than that is shown whole (a button for one source is noise).
  const FIRST = 5;
  let expanded = $state(false);
  const collapsible = $derived(sources.length > FIRST + 1);
  const shown = $derived(collapsible && !expanded ? sources.slice(0, FIRST) : sources);
  const listId = $props.id();
</script>

<section class="mt-3 rounded-xl border border-border/70 px-3 py-2 text-sm" aria-label="출처" data-sources>
  {#if sources.length}
    <div class="mb-1 flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
      <Globe class="size-3.5" />출처 {sources.length}
    </div>
    <!-- Narrow screens: the title on up to two lines, the domain below it. -->
    <ol id="{listId}-list" class="space-y-0.5 max-sm:space-y-1.5">
      {#each shown as s, k (s.url)}
        <li class="flex min-w-0 items-baseline gap-2">
          <span class="w-5 shrink-0 text-right text-xs text-muted-foreground tabular-nums">{k + 1}.</span>
          <a class="min-w-0 truncate hover:underline max-sm:flex max-sm:flex-col max-sm:whitespace-normal" href={s.url} target="_blank" rel="noopener noreferrer nofollow" data-tooltip={s.url} data-source-link>
            {#if !redirect(s.url)}<span class="text-muted-foreground max-sm:order-2 max-sm:truncate max-sm:text-xs">{domain(s.url)}</span>{#if s.title}<span class="mx-1 text-muted-foreground max-sm:hidden" aria-hidden="true">·</span>{/if}{/if}<span class="max-sm:line-clamp-2 max-sm:break-words">{s.title || domain(s.url)}</span>
          </a>
        </li>
      {/each}
    </ol>
    {#if collapsible}
      <button
        type="button"
        class="mt-1 ml-5.5 rounded-md px-1.5 py-0.5 text-xs text-muted-foreground select-none hover:bg-accent hover:text-foreground pointer-coarse:-my-1 pointer-coarse:ml-5 pointer-coarse:min-h-10 pointer-coarse:px-2"
        aria-expanded={expanded}
        aria-controls="{listId}-list"
        onclick={() => (expanded = !expanded)}
        data-sources-more
      >
        {expanded ? '접기' : `출처 ${sources.length - FIRST}개 더 보기`}
      </button>
    {/if}
  {/if}
  {#if queries.length}
    <p class="mt-1 truncate text-xs text-muted-foreground" data-tooltip={queries.join(', ')}>검색어: {queries.join(', ')}</p>
  {/if}
  {#if suggestionFor}
    <iframe
      class="mt-2 block h-14 w-full rounded-lg border-0 bg-transparent"
      title="Google 검색 추천"
      sandbox="allow-popups allow-popups-to-escape-sandbox"
      referrerpolicy="no-referrer"
      loading="lazy"
      src={searchSuggestionURL(suggestionFor)}
      data-search-suggestions
    ></iframe>
  {/if}
</section>
