// Owner API of the connectors (remote MCP servers): /api/connectors.
import { ApiError, requestJSON } from '../api';
import { errText } from '../errors';

export type ToolMode = 'allow' | 'ask' | 'off';
export type DefaultMode = 'auto' | 'ask' | 'allow';
export type AuthType = 'none' | 'headers' | 'oauth';

export interface ConnectorTool {
  name: string;
  title?: string;
  description?: string;
  read_only: boolean;
}

export interface Connector {
  id: string;
  name: string;
  /** Short name the model uses. */
  slug: string;
  url: string;
  description: string;
  auth_type: AuthType;
  /** auto: read-only tools run, others ask. */
  default_mode: DefaultMode;
  /** Per-tool exceptions. */
  tool_modes: Record<string, ToolMode>;
  /** The credentials its auth type needs are stored. */
  authorized: boolean;
  header_names: string[];
  client_id: string;
  info: { name: string; title?: string; version?: string; instructions?: string } | null;
  tools: ConnectorTool[];
  tools_at: string | null;
  last_error: string;
  created_at: string;
}

export interface ConnectorInput {
  name?: string;
  url?: string;
  description?: string;
  auth_type?: AuthType;
  default_mode?: DefaultMode;
  headers?: Record<string, string>;
  client_id?: string;
  client_secret?: string;
  /** '' removes the exception. */
  tool_modes?: Record<string, ToolMode | ''>;
}

const B = '/api/connectors';

export const connectorApi = {
  list: () => requestJSON<{ connectors: Connector[]; secrets: boolean }>('GET', B),
  create: (c: ConnectorInput) => requestJSON<Connector>('POST', B, c),
  update: (id: string, c: ConnectorInput) => requestJSON<Connector>('PATCH', `${B}/${id}`, c),
  remove: (id: string) => requestJSON<void>('DELETE', `${B}/${id}`),
  refresh: (id: string) => requestJSON<Connector>('POST', `${B}/${id}/refresh`, {}),
  authorize: (id: string) => requestJSON<{ url: string }>('POST', `${B}/${id}/authorize`, {}),
  disconnect: (id: string) => requestJSON<Connector>('DELETE', `${B}/${id}/authorization`),
  decide: (approval: string, decision: 'allow' | 'deny', always = false) =>
    requestJSON<void>('POST', `/api/tool-approvals/${approval}`, { decision, always }),
};

export const needsAuth = (e: unknown): boolean => e instanceof ApiError && e.code === 'connector_auth_required';

/** Korean wording of the server's common connector errors (others as they are). */
export function koConnectorError(msg: string): string {
  if (/requires authorization|not authorized/i.test(msg)) return '로그인(인증)이 필요합니다';
  if (/MCP_ENCRYPTION_KEY is not set/.test(msg)) return '서버에 MCP_ENCRYPTION_KEY가 설정되지 않아 인증 정보를 저장할 수 없습니다';
  if (/secret cannot be read/.test(msg)) return '저장된 인증 정보를 읽을 수 없습니다. 다시 연결해 주세요 (MCP_ENCRYPTION_KEY가 바뀌었을 수 있습니다)';
  if (/did not answer in time/.test(msg)) return '서버가 제시간에 응답하지 않았습니다';
  if (/MCP_PRIVATE_CIDRS/.test(msg)) return '내부 네트워크 주소입니다. 서버의 MCP_PRIVATE_CIDRS에 허용된 대역만 연결할 수 있습니다';
  if (/connection refused|no such host/.test(msg)) return '서버에 연결할 수 없습니다. 주소를 확인해 주세요';
  if (/no automatic client registration/.test(msg)) return '이 서버는 자동 등록을 지원하지 않습니다. 서비스에서 OAuth 클라이언트를 만들어 클라이언트 ID를 입력해 주세요';
  return msg;
}

export const connectorErrText = (e: unknown): string => koConnectorError(errText(e));

/** The owner's description, or the server's title if it says more than the name. */
export const aboutConnector = (c: Connector): string => c.description || (c.info?.title && c.info.title !== c.name ? c.info.title : '');
