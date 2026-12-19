// Share links: the API objects of design 7 (guest and owner).
import type { Conversation, Effort } from '../types';

/** One quota metric: used = settled + reserved; limit null = no limit at this scope (credits: decimal credits). */
export interface Metric {
  used: number;
  limit: number | null;
}

export type SessionMetricKey = 'turns' | 'input_tokens' | 'output_tokens' | 'web_searches' | 'web_fetches' | 'code_exec_turns' | 'conversations' | 'credits';
export type LinkMetricKey = 'turns' | 'input_tokens' | 'output_tokens' | 'web_searches' | 'web_fetches' | 'code_exec_turns' | 'sessions' | 'attach_bytes' | 'credits';
export type MetricKey = SessionMetricKey | LinkMetricKey;

/** 7.1 Quota (the owner's has no "session"). */
export interface Quota {
  session?: Partial<Record<SessionMetricKey, Metric>>;
  link: Partial<Record<LinkMetricKey, Metric>>;
  expires_at: string | null;
  exhausted: null | { scope: 'session' | 'link'; metric: MetricKey | string };
}

export interface GuestLink {
  id: string;
  label: string;
  welcome: string;
  expires_at: string | null;
}

export interface GuestSession {
  display_name: string;
  created_at: string;
  expires_at: string;
}

export type AttachmentKind = 'image' | 'pdf' | 'text' | 'office';

export interface GuestPolicyView {
  guest_can_choose_model: boolean;
  regenerate: boolean;
  edit: boolean;
  delete_conversations: boolean;
  max_message_chars: number;
  max_attachments_per_message: number;
  max_output_tokens: number;
  features: {
    attachments: boolean;
    attachment_types: AttachmentKind[];
    web_search: boolean;
    web_fetch: boolean;
    code_execution: boolean;
    show_thinking: boolean;
    max_effort: Effort;
    /** Fast mode allowed (absent from older servers = off). */
    fast?: boolean;
  };
}

/** G3 GET /me */
export interface GuestMe {
  link: GuestLink;
  session: GuestSession;
  policy: GuestPolicyView;
  quota: Quota;
  build?: string;
}

// ---- Owner (7.4) ----

export interface ModelRef {
  provider: string;
  model: string;
}

/** 2.1 policy JSON (v1). */
export interface Policy {
  v: 1;
  limits: {
    link: {
      turns: number;
      input_tokens: number;
      output_tokens: number;
      web_searches: number;
      web_fetches: number;
      code_exec_turns: number;
      sessions: number;
      attach_bytes: number;
      /** Optional credit cap (decimal credits; null/absent = none, design 2.6). */
      credits?: number | null;
    };
    session: {
      turns: number | null;
      input_tokens: number | null;
      output_tokens: number | null;
      web_searches: number | null;
      web_fetches: number | null;
      code_exec_turns: number | null;
      conversations: number | null;
      credits?: number | null;
    };
    turn: {
      max_output_tokens: number;
      max_input_tokens: number;
      max_message_chars: number;
      max_web_searches: number;
      max_web_fetches: number;
      max_continuations: number;
      max_credits?: number | null;
    };
    rate: {
      session_turns_per_minute: number | null;
      session_turns_per_hour: number | null;
      link_turns_per_minute: number | null;
    };
    concurrency: { session_streams: number; link_streams: number };
  };
  models: { allowed: ModelRef[]; default: ModelRef; guest_can_choose: boolean };
  features: {
    attachments: boolean;
    attachment_types: AttachmentKind[];
    max_attachments_per_message: number;
    web_search: boolean;
    web_fetch: boolean;
    code_execution: boolean;
    show_thinking: boolean;
    max_effort: Effort;
    /** Fast mode allowed (absent from older servers = off). */
    fast?: boolean;
    regenerate: boolean;
    edit: boolean;
    delete_conversations: boolean;
  };
  system_prompt: string;
  welcome: string;
}

export interface Template {
  id: string;
  name: string;
  description: string;
  policy: Policy;
  default_duration_seconds: number | null;
  created_at: string;
  updated_at: string;
}

export type LinkState = 'active' | 'expired' | 'revoked' | 'deleting';

export interface Link {
  id: string;
  public_id: string;
  label: string;
  note: string;
  state: LinkState;
  template_id: string | null;
  policy: Policy;
  policy_version: number;
  expires_at: string | null;
  revoked_at: string | null;
  purge_after: string | null;
  created_at: string;
  updated_at: string;
  last_used_at: string | null;
  quota: Quota;
  warnings?: string[];
  /** An app user's link: the person signs in with this Google account (null: an ordinary link). */
  app_email?: string | null;
  /** The app user signed in at least once (their Google account is bound). */
  app_bound?: boolean;
}

/** A signed-in app device of an app user (O25). */
export interface OwnerDevice {
  id: string;
  label: string;
  created_at: string;
  last_seen_at: string;
  expires_at: string;
  revoked_at: string | null;
}

export interface UsageCounts {
  turns: number;
  input_tokens: number;
  output_tokens: number;
  web_searches: number;
  web_fetches: number;
  code_exec_turns: number;
  conversations?: number;
  /** Decimal credits (absent from servers before credits). */
  credits?: number;
}

export interface OwnerSession {
  id: string;
  display_name: string;
  created_at: string;
  last_seen_at: string;
  expires_at: string;
  revoked_at: string | null;
  usage: UsageCounts;
}

export interface UsageRow {
  id: string;
  session_id: string;
  conversation_id: string | null;
  provider: string;
  model: string;
  status: 'reserved' | 'settled';
  outcome: string | null;
  dispatched: boolean | null;
  usage_final: boolean | null;
  reserved: UsageCounts;
  charged: UsageCounts | null;
  counts_turn: boolean | null;
  continuations: number;
  created_at: string;
  settled_at: string | null;
  /** The credit weights the turn is charged with (null before credits). */
  weights?: TurnWeights | null;
}

// ---- Credit weights (design 2.6, O24–O26) ----

export interface ModelWeight {
  /** Glob on "provider:model" (* and ?), first match wins. */
  pattern: string;
  label: string;
  /** Credits per 1M input / output tokens. */
  input_per_mtok: number;
  output_per_mtok: number;
  /** A coarse seed value the owner should adjust. */
  approximate: boolean;
}

export interface ToolWeights {
  web_search: number;
  web_fetch: number;
  code_exec_turn: number;
}

export interface WeightTable {
  models: ModelWeight[];
  tools: ToolWeights;
}

export interface TurnWeights extends ToolWeights {
  version: number;
  pattern: string;
  label: string;
  unknown: boolean;
  input_per_mtok: number;
  output_per_mtok: number;
}

/** O24 GET /api/share/credit-weights (also the PUT/DELETE response). */
export interface WeightsView {
  weights: WeightTable;
  version: number;
  is_default: boolean;
  updated_at: string;
  defaults: WeightTable;
  fallback: { input_per_mtok: number; output_per_mtok: number };
  unmatched: ModelRef[];
  warnings: string[];
}

export interface AuditEvent {
  id: number | string;
  at: string;
  actor: string;
  action: string;
  link_id: string | null;
  detail: Record<string, unknown>;
}

/** O19 rows: a conversation summary with its guest session. */
export type GuestConversationSummary = Conversation & { session_id: string; display_name: string };

export interface PolicyIssue {
  path: string;
  message: string;
}
