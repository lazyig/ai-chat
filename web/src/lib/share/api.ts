// Owner share link API (design 7.4: /api/share, owner chain). Same request
// helper (CSRF headers, error bodies) as the chat API.
import { requestJSON } from '../api';
import type { ConversationDetail } from '../types';
import { koMessage } from './policy';
import type { AuditEvent, GuestConversationSummary, Link, LinkState, OwnerDevice, OwnerSession, Policy, PolicyIssue, Quota, Template, UsageRow, WeightTable, WeightsView } from './types';

const B = '/api/share';

function qs(params: Record<string, string | number | null | undefined>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== null && v !== '') q.set(k, String(v));
  const s = q.toString();
  return s ? '?' + s : '';
}

export interface LinkInput {
  label: string;
  note?: string;
  template_id?: string | null;
  policy: Policy;
  expires_at?: string | null;
  /** Makes the link an app user (signed in with this Google account; no share address). */
  app_email?: string;
}

export interface TemplateInput {
  name: string;
  description?: string;
  policy: Policy;
  default_duration_seconds?: number | null;
}

export type LinkFilter = LinkState | 'all';

export const shareApi = {
  /** app_login: the app sign-in is configured on the server. */
  settings: () => requestJSON<{ enabled: boolean; app_login?: boolean }>('GET', `${B}/settings`),
  setSettings: (enabled: boolean) => requestJSON<{ enabled: boolean }>('PUT', `${B}/settings`, { enabled }),
  defaults: () => requestJSON<{ policy: Policy }>('GET', `${B}/defaults`),
  validate: (policy: Policy, target: 'link' | 'template', signal?: AbortSignal) =>
    requestJSON<{ policy: Policy; warnings: string[] }>('POST', `${B}/policy/validate`, { policy, for: target }, signal),

  templates: () => requestJSON<{ templates: Template[] }>('GET', `${B}/templates`),
  createTemplate: (t: TemplateInput) => requestJSON<Template>('POST', `${B}/templates`, t),
  updateTemplate: (id: string, t: Partial<TemplateInput>) => requestJSON<Template>('PATCH', `${B}/templates/${id}`, t),
  deleteTemplate: (id: string) => requestJSON<void>('DELETE', `${B}/templates/${id}`),

  links: (state: LinkFilter = 'all', cursor?: string) =>
    requestJSON<{ links: Link[]; next_cursor: string | null }>('GET', `${B}/links${qs({ state, cursor })}`),
  /** share_path is null for an app user (nothing to hand out). */
  createLink: (l: LinkInput) => requestJSON<{ link: Link; share_path: string | null; warnings?: string[] }>('POST', `${B}/links`, l),
  link: (id: string) => requestJSON<Link>('GET', `${B}/links/${id}`),
  updateLink: (id: string, p: { label?: string; note?: string; expires_at?: string | null; policy?: Policy }) =>
    requestJSON<Link>('PATCH', `${B}/links/${id}`, p),
  revoke: (id: string) => requestJSON<Link>('POST', `${B}/links/${id}/revoke`, {}),
  rotate: (id: string, endSessions: boolean) =>
    requestJSON<{ link: Link; share_path: string | null }>('POST', `${B}/links/${id}/rotate`, { end_sessions: endSessions }),
  deleteLink: (id: string) => requestJSON<Link>('DELETE', `${B}/links/${id}`),
  sessions: (id: string) => requestJSON<{ sessions: OwnerSession[] }>('GET', `${B}/links/${id}/sessions`),
  revokeSession: (id: string, sid: string) => requestJSON<OwnerSession>('POST', `${B}/links/${id}/sessions/${sid}/revoke`, {}),
  devices: (id: string) => requestJSON<{ devices: OwnerDevice[] }>('GET', `${B}/links/${id}/devices`),
  revokeDevice: (id: string, did: string) => requestJSON<OwnerDevice>('POST', `${B}/links/${id}/devices/${did}/revoke`, {}),
  usage: (id: string, cursor?: string) =>
    requestJSON<{ quota: Quota; turns: UsageRow[]; next_cursor: string | null }>('GET', `${B}/links/${id}/usage${qs({ cursor })}`),
  conversations: (id: string, opts: { session_id?: string; limit?: number; cursor?: string } = {}) =>
    requestJSON<{ conversations: GuestConversationSummary[]; next_cursor: string | null }>('GET', `${B}/links/${id}/conversations${qs(opts)}`),
  conversation: (id: string, cid: string, opts: { limit?: number; before?: string } = {}) =>
    requestJSON<ConversationDetail>('GET', `${B}/links/${id}/conversations/${cid}${qs(opts)}`),
  audit: (linkId?: string, cursor?: string) =>
    requestJSON<{ events: AuditEvent[]; next_cursor: string | null }>('GET', `${B}${linkId ? `/links/${linkId}` : ''}/audit${qs({ cursor })}`),
  recalc: (id: string) => requestJSON<{ quota: Quota }>('POST', `${B}/links/${id}/recalc`, {}),

  weights: () => requestJSON<WeightsView>('GET', `${B}/credit-weights`),
  saveWeights: (weights: WeightTable) => requestJSON<WeightsView>('PUT', `${B}/credit-weights`, { weights }),
  resetWeights: () => requestJSON<WeightsView>('DELETE', `${B}/credit-weights`),
};

/** O21: a guest attachment as the owner reads it. */
export const ownerAttachmentURL = (linkId: string, attachmentId: string, download = false) =>
  `${B}/links/${linkId}/attachments/${attachmentId}` + (download ? '?download=1' : '');

/** The issues of a 400 invalid_policy error ([] for other errors). */
export function policyIssues(e: unknown, code = 'invalid_policy'): PolicyIssue[] {
  const d = (e as { code?: string; detail?: Record<string, unknown> } | null) ?? null;
  if (!d || d.code !== code) return [];
  const errs = d.detail?.errors;
  if (!Array.isArray(errs)) return [];
  return errs
    .filter((x): x is { path: unknown; message: unknown } => !!x && typeof x === 'object')
    .map((x) => ({ path: normalizePath(String(x.path ?? '')), message: koMessage(String(x.message ?? '')) }));
}

/** Server paths may be "limits.link.turns", "/limits/link/turns", "$.models.allowed[0]": one form. */
export function normalizePath(p: string): string {
  return p
    .replace(/^\$\.?/, '')
    .replace(/^\/+/, '')
    .replace(/\//g, '.')
    .replace(/\[(\d+)\]/g, '.$1')
    .replace(/^policy\./, '');
}

/** The full share URL from the relative share_path (design 7.4). */
export function shareURL(sharePath: string, origin = location.origin): string {
  return origin + sharePath;
}
