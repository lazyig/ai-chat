import { load, save } from '../storage';

export type Theme = 'light' | 'dark' | 'system';

class ThemeState {
  theme = $state<Theme>(parseTheme(load('theme')));
  #mq = window.matchMedia('(prefers-color-scheme: dark)');

  constructor() {
    this.#mq.addEventListener('change', () => this.apply());
    this.apply();
  }

  set(t: Theme) {
    this.theme = t;
    save('theme', t);
    this.apply();
  }

  apply() {
    const dark = this.theme === 'dark' || (this.theme === 'system' && this.#mq.matches);
    document.documentElement.classList.toggle('dark', dark);
    // Browser toolbar: --background of each theme (app.css).
    document.querySelector('meta[name=theme-color]')?.setAttribute('content', dark ? '#262624' : '#faf9f5');
  }
}

function parseTheme(v: string | null): Theme {
  return v === 'light' || v === 'dark' ? v : 'system';
}

export const theme = new ThemeState();
