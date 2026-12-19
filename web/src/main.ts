import './app.css';
import { mount, type Component } from 'svelte';
import { chunkFailed } from './lib/chunkFailed';
import { installTooltips } from './lib/tooltip';
import { mode } from './lib/mode.svelte';
import App from './App.svelte';

// A lazily imported chunk (or its CSS) failed to load: after a deploy the
// old hashed files are gone, so offer a reload, but not for a network
// failure (offline phone, same build on the server; see chunkFailed). Not
// prevented: the import must still reject so its caller falls back.
window.addEventListener('vite:preloadError', () => {
  void chunkFailed();
});

installTooltips();

// A share link page (/s/...) runs the guest app, never the owner app (design
// 8.1). The owner app is in the main chunk (no extra round trip); it shares
// nearly all of its code with the guest app anyway.
// mode.guest was decided from the URL when the mode module loaded, before
// any other module (the router) could touch the URL.
const Root: Component = mode.guest ? (await import('./GuestApp.svelte')).default : App;

const app = mount(Root, { target: document.getElementById('app')! });

export default app;
