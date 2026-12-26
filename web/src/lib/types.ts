export type Role = 'user' | 'assistant' | 'system';
export type MessageStatus = 'complete' | 'streaming' | 'interrupted' | 'error';

export interface Conversation {
  id: string;
  title: string;
  provider: string;
  model: string;
  /** Only in single-conversation responses (list items omit it). */
  system_prompt?: string;
  /** Per-conversation tools/thinking settings ({} by default; absent from older servers). */
  settings?: ConversationSettings;
  created_at: string;
  updated_at: string;
}

export type Effort = '' | 'low' | 'medium' | 'high' | 'max';

export interface ConversationSettings {
  show_thinking?: boolean;
  effort?: Effort;
  /** Fast mode (Claude Opus 5.5 / Fable 5.2; higher output speed at a premium price). */
  fast?: boolean;
  web_search?: boolean;
  web_fetch?: boolean;
  code_execution?: boolean;
  /** Ids of the connectors (MCP servers) the model may use. */
  connectors?: string[];
}

export interface WebSource {
  url: string;
  title: string;
  page_age?: string;
}

export interface Cite {
  end: number;
  web: number[];
}

export interface AttachmentMeta {
  id: string;
  filename: string;
  mime_type: string;
  size_bytes: number;
  width: number | null;
  height: number | null;
}

/** A display part of an assistant message (see the server's db.Part). */
export type Part =
  | { i: number; type: 'thinking'; text: string }
  // cites: where sources are cited (end = UTF-16 offset in text, web =
  // indexes into the message's sources); stored, markers not rendered yet.
  | { i: number; type: 'text'; text: string; cites?: Cite[] }
  // Server tools (web_search / web_fetch; code execution in phase C).
  | { i: number; type: 'tool_call'; tool: string; input?: { query?: string; url?: string }; status: 'running' | 'done' | 'error' | 'incomplete'; error?: string }
  // suggestion_ref: the Gemini Search Suggestions are served for this message
  // (GET /api/messages/{id}/search-suggestion).
  | { i: number; type: 'sources'; web: WebSource[]; search_queries?: string[]; suggestion_ref?: number }
  // Code execution (phase C): tool bash | text_editor | python (Gemini);
  // text_editor calls carry command (view/create/str_replace) and path.
  | {
      i: number;
      type: 'code';
      language: string;
      code: string;
      status: 'running' | 'done' | 'incomplete';
      tool?: string;
      command?: string;
      path?: string;
      truncated?: boolean;
    }
  // files: stored generated files (attachment ids, in message.attachments);
  // files_failed: files that could not be stored.
  | {
      i: number;
      type: 'code_result';
      code_i: number;
      stdout?: string;
      stderr?: string;
      return_code?: number;
      outcome: 'ok' | 'failed' | 'timeout' | 'error' | string;
      error_code?: string;
      truncated?: boolean;
      is_file_update?: boolean;
      files?: string[];
      files_failed?: number;
    }
  | { i: number; type: 'file'; attachment_id: string; sandbox_path?: string }
  // Connectors (MCP): a search for tools, or a call of one. waiting = the
  // owner has to approve it (approval is the id to answer).
  | {
      i: number;
      type: 'mcp_call';
      action: 'search' | 'call';
      status: 'running' | 'waiting' | 'done' | 'error' | 'denied' | 'incomplete';
      server?: string;
      server_name?: string;
      query?: string;
      found?: number;
      tool?: string;
      tool_title?: string;
      read_only?: boolean;
      /** Arguments as JSON text; output: the start of the result. */
      input?: string;
      input_cut?: boolean;
      output?: string;
      output_cut?: boolean;
      error?: string;
      approval?: string;
    };

export interface Message {
  id: string;
  conversation_id: string;
  parent_id: string | null;
  role: Role;
  content: string;
  provider: string;
  model: string;
  status: MessageStatus;
  error: string;
  input_tokens: number | null;
  output_tokens: number | null;
  created_at: string;
  updated_at: string;
  /** Display parts; null/absent = a text-only row (render `content`). */
  parts?: Part[] | null;
  /** User message attachments, or an assistant message's generated files (omitted when none). */
  attachments?: AttachmentMeta[];
  /** Generated files published for this message (phase C). */
  file_count?: number;
  /**
   * Machine-readable kind of `error` (the SSE error kind, see ErrorKind; also
   * thinking_only / empty). Stored by the server, so it survives a reload;
   * absent on rows written before it was stored (fall back to `error`).
   */
  error_kind?: string;
  /** Local only: the effort the model actually applied (SSE notice tools_effective). */
  effective_effort?: string;
  /** Local only: the effort that was requested when effective_effort was reported. */
  effective_effort_for?: string;
  /** Local only: tools applied differently (SSE notice tools_effective: web_search "basic" or false, web_fetch false). */
  effective_tools?: { web_search?: string | false; web_fetch?: boolean; code_execution?: boolean; connectors?: boolean };
}

export interface ConversationPage {
  conversations: Conversation[];
  /** Pass as `cursor` to fetch the next page; null on the last page. */
  next_cursor: string | null;
}

/** GET /api/conversations/{id}: the latest page of messages (ascending). */
export interface ConversationDetail {
  conversation: Conversation;
  messages: Message[];
  /** Older messages exist; fetch them with `before` = messages[0].id. */
  has_more_before: boolean;
}

export interface ModelCaps {
  images: boolean;
  pdf: boolean;
  audio?: boolean;
  max_audio_bytes?: number;
  max_video_bytes?: number;
  video?: boolean;
  gif: boolean;
  thinking_display: boolean;
  efforts: string[];
  web_search: boolean;
  web_fetch: boolean;
  code_execution: boolean;
  /** Connectors can be used (absent from older servers). */
  client_tools?: boolean;
  /** Fast mode offered (absent from older servers). */
  fast?: boolean;
  max_inline_bytes?: number;
  /** Data/office files (absent from older servers): text documents, and office files in the code execution container. */
  attach?: { text: boolean; container_files: boolean };
}

export interface Model {
  id: string;
  name: string;
  /** Absent: no attachments, no thinking display, no effort. */
  caps?: ModelCaps;
}

export interface Limits {
  attachments: boolean;
  image_max_bytes: number;
  pdf_max_bytes: number;
  /** One text/code file and one office file (absent from older servers). */
  text_max_bytes?: number;
  file_max_bytes?: number;
  audio_max_bytes?: number;
  video_max_bytes?: number;
  max_per_message: number;
  message_max_bytes: number;
  mime_types: string[];
}

export interface ProviderInfo {
  id: string;
  name: string;
  /** Official name when `name` is a short label (tooltip). */
  full_name?: string;
  models: Model[];
}

export interface ModelsResponse {
  providers: ProviderInfo[];
  default: { provider: string; model: string };
  /** Server build id ('' when unknown; absent from older servers). */
  build?: string;
  limits?: Limits;
}
