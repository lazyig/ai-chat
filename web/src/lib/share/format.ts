// Display helpers of the owner share pages.
import type { LinkState } from './types';

export const STATE_LABEL: Record<LinkState, string> = {
  active: '활성',
  expired: '만료됨',
  revoked: '폐기됨',
  deleting: '삭제 중',
};

export const STATE_CLASS: Record<LinkState, string> = {
  active: 'bg-emerald-500/15 text-emerald-700 dark:text-emerald-300',
  expired: 'bg-amber-500/15 text-amber-700 dark:text-amber-300',
  revoked: 'bg-danger/10 text-danger',
  deleting: 'bg-muted text-muted-foreground',
};

export const ACTION_LABEL: Record<string, string> = {
  'template.create': '템플릿 생성',
  'template.update': '템플릿 수정',
  'template.delete': '템플릿 삭제',
  'link.create': '링크 생성',
  'link.update': '링크 수정',
  'link.revoke': '링크 폐기',
  'link.rotate': '링크 재발급',
  'link.delete': '링크 삭제',
  'link.purge_claim': '보존 기간 종료(삭제 시작)',
  'link.purged': '링크 데이터 삭제 완료',
  'session.revoke': '세션 종료',
  'settings.update': '공유 설정 변경',
  'credit_weights.update': '크레딧 가중치 변경',
  'credit_weights.reset': '크레딧 가중치 기본값 복원',
};

export const OUTCOME_LABEL: Record<string, string> = {
  complete: '완료',
  max_tokens: '출력 한도',
  interrupted: '중단',
  error: '오류',
  rejected: '프로바이더 거절',
  pre_dispatch: '시작 전 실패',
  revoked: '폐기로 중단',
  lease_lost: '리스 상실',
  recovered: '복구 정산',
};

/** "2026. 10. 26. 오후 3:04" */
export function dateTime(iso: string | null | undefined): string {
  if (!iso) return '';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString('ko-KR', { dateStyle: 'medium', timeStyle: 'short' });
}

/** "10. 26. 15:04": for narrow table columns. */
export function shortDateTime(iso: string | null | undefined): string {
  if (!iso) return '';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString('ko-KR', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
}

/** "3분 전", "2일 후" relative to now. */
export function relative(iso: string | null | undefined, now = Date.now()): string {
  if (!iso) return '';
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return '';
  const diff = t - now;
  const abs = Math.abs(diff);
  const rtf = new Intl.RelativeTimeFormat('ko', { numeric: 'auto' });
  if (abs < 60_000) return diff < 0 ? '방금' : '곧';
  if (abs < 3_600_000) return rtf.format(Math.round(diff / 60_000), 'minute');
  if (abs < 86_400_000) return rtf.format(Math.round(diff / 3_600_000), 'hour');
  return rtf.format(Math.round(diff / 86_400_000), 'day');
}

/** Compact JSON of an audit detail (no secrets are stored there, design 5.1). */
export function detailText(d: Record<string, unknown> | null | undefined): string {
  if (!d || Object.keys(d).length === 0) return '';
  return Object.entries(d)
    .map(([k, v]) => `${k}: ${typeof v === 'object' ? JSON.stringify(v) : String(v)}`)
    .join(', ');
}
