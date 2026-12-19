import { api } from '../api';
import { errText } from '../errors';
import { checkBuild } from '../build';
import { RetryLoop } from '../retryLoop';
import type { Limits, ModelCaps, ProviderInfo } from '../types';

class ModelsState {
  providers = $state<ProviderInfo[]>([]);
  defaultProvider = $state('');
  defaultModel = $state('');
  loaded = $state(false);
  error = $state('');
  /** Attachment limits (absent from older servers: attachments off). */
  limits = $state<Limits | null>(null);
  /** Build id the server reported ('' until known). */
  build = '';

  #loading: Promise<void> | null = null;
  /** After a failed load: retried with backoff until it works. */
  #retry = new RetryLoop(() => this.load());

  /** Loads (or reloads) the model list; concurrent calls share one request. */
  load(): Promise<void> {
    this.#loading ??= this.#load().finally(() => (this.#loading = null));
    return this.#loading;
  }

  async #load() {
    try {
      const r = await api.models();
      // Skip no-op updates so an open menu is not re-rendered.
      if (JSON.stringify(r.providers) !== JSON.stringify(this.providers)) this.providers = r.providers;
      this.defaultProvider = r.default.provider;
      this.defaultModel = r.default.model;
      if (JSON.stringify(r.limits ?? null) !== JSON.stringify(this.limits)) this.limits = r.limits ?? null;
      this.build = r.build ?? '';
      checkBuild(r.build);
      this.error = '';
      this.#retry.succeeded();
    } catch (e) {
      this.error = errText(e);
      this.#retry.failed();
    } finally {
      this.loaded = true;
    }
  }

  /** Display name of a model; adds the provider when another provider offers the same name. */
  label(provider: string, model: string): string {
    const p = this.providers.find((p) => p.id === provider);
    const name = p?.models.find((m) => m.id === model)?.name;
    if (!p || !name) return model || '모델 없음';
    const ambiguous = this.providers.some((o) => o.id !== provider && o.models.some((m) => m.name === name));
    return ambiguous ? `${name} · ${p.name}` : name;
  }

  /** Capabilities of a model (null: unknown, treat as text only). */
  caps(provider: string, model: string): ModelCaps | null {
    return this.providers.find((p) => p.id === provider)?.models.find((m) => m.id === model)?.caps ?? null;
  }

  /** Uploads are possible (the server has a store configured). */
  get attachmentsEnabled(): boolean {
    return !!this.limits?.attachments;
  }

  has(provider: string, model: string): boolean {
    return this.providers.some((p) => p.id === provider && p.models.some((m) => m.id === model));
  }
}

export const models = new ModelsState();
