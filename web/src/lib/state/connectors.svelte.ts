// The owner's connectors (remote MCP servers) and which of them new chats use.
// Guests have none.
import { ApiError } from '../api';
import { connectorApi, needsAuth, type Connector } from '../connectors/api';
import { errText } from '../errors';
import { load, save } from '../storage';

const OFF_KEY = 'connectorsOff';

function loadOff(): string[] {
  try {
    const v = JSON.parse(load(OFF_KEY) ?? '[]');
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [];
  } catch {
    return [];
  }
}

/** Leaves the page for an authorization server (replaced in tests). */
export const browser = { go: (url: string) => location.assign(url) };

class ConnectorsState {
  list = $state<Connector[]>([]);
  /** The server can store credentials (MCP_ENCRYPTION_KEY is set). */
  secrets = $state(false);
  loaded = $state(false);
  /** The server has no connector support (older server). */
  unavailable = $state(false);
  error = $state('');
  /** Connectors new chats do not use (a new connector is used). */
  #off = $state<string[]>(loadOff());

  async load() {
    try {
      const r = await connectorApi.list();
      this.list = r.connectors;
      this.secrets = r.secrets;
      this.error = '';
      this.unavailable = false;
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) this.unavailable = true;
      else this.error = errText(e);
    } finally {
      this.loaded = true;
    }
  }

  /** Ids a new chat uses. */
  get defaults(): string[] {
    return this.list.filter((c) => c.authorized && !this.#off.includes(c.id)).map((c) => c.id);
  }

  setDefault(id: string, on: boolean) {
    this.#off = on ? this.#off.filter((x) => x !== id) : [...this.#off.filter((x) => x !== id), id];
    save(OFF_KEY, JSON.stringify(this.#off));
  }

  /** Inserts or replaces a connector. */
  put(c: Connector) {
    this.list = this.list.some((x) => x.id === c.id) ? this.list.map((x) => (x.id === c.id ? c : x)) : [...this.list, c];
  }

  async remove(id: string) {
    await connectorApi.remove(id);
    this.list = this.list.filter((c) => c.id !== id);
    this.setDefault(id, true); // forget it
  }

  /**
   * Contacts the server and lists its tools. If it wants a login, the
   * browser goes to the service's login page ('redirect') and comes back to
   * /connectors. Without `login` a missing login is an error instead (right
   * after a login, so a server that keeps refusing cannot loop).
   */
  async connect(c: Connector, login = true): Promise<'connected' | 'redirect'> {
    try {
      if (c.auth_type !== 'oauth' || c.authorized) {
        this.put(await connectorApi.refresh(c.id));
        return 'connected';
      }
    } catch (e) {
      if (!needsAuth(e) || !login || c.auth_type === 'headers' || !this.secrets) {
        await this.load(); // last_error
        throw e;
      }
      if (c.auth_type === 'none') this.put(await connectorApi.update(c.id, { auth_type: 'oauth' }));
    }
    const { url } = await connectorApi.authorize(c.id);
    if (!/^https?:\/\//i.test(url)) throw new Error('잘못된 로그인 주소입니다');
    browser.go(url);
    return 'redirect';
  }
}

export const connectors = new ConnectorsState();
