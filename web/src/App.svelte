<script lang="ts">
  // The owner app: the chat, and the share link and connector pages (loaded on demand).
  import type { Component } from 'svelte';
  import ChatLayout from './lib/components/ChatLayout.svelte';
  import { conversations } from './lib/state/conversations.svelte';
  import { connectors } from './lib/state/connectors.svelte';
  import { models } from './lib/state/models.svelte';
  import { router } from './lib/router.svelte';

  models.load();
  conversations.load();
  connectors.load();

  const sharesRoute = $derived(router.route.name === 'shares' || router.route.name === 'share');
  // The share management UI is a separate chunk (owner only, rarely used).
  const loadShares = () => import('./lib/share/SharesPage.svelte');
  const loadConnectors = () => import('./lib/connectors/ConnectorsPage.svelte');
</script>

{#snippet page(load: () => Promise<{ default: Component }>)}
  {#await load()}
    <div class="flex flex-1 items-center justify-center text-sm text-muted-foreground" role="status">불러오는 중…</div>
  {:then m}
    <m.default />
  {:catch}
    <div class="flex flex-1 items-center justify-center p-6 text-sm text-danger" role="alert">화면을 불러오지 못했습니다. 새로고침해 주세요.</div>
  {/await}
{/snippet}

{#snippet shares()}{@render page(loadShares)}{/snippet}
{#snippet connectorsPage()}{@render page(loadConnectors)}{/snippet}

<ChatLayout main={sharesRoute ? shares : router.route.name === 'connectors' ? connectorsPage : null} />
