// Quota display helpers (design 7.1, 8.2): pure functions over the Quota
// object, shared by the guest indicator and the owner's link pages.
import { quotaWhat } from '../errors';
import { formatCredits } from './credits';
import type { Metric, MetricKey, Quota } from './types';

export type Level = 'ok' | 'warn' | 'danger';

/** Remaining of a metric (null: no limit). */
export function remaining(m: Metric | undefined): number | null {
  if (!m || m.limit === null || m.limit === undefined) return null;
  return Math.max(0, m.limit - m.used);
}

/** Used fraction 0..1 (null: no limit). A zero limit counts as fully used. */
export function usedRatio(m: Metric | undefined): number | null {
  if (!m || m.limit === null || m.limit === undefined) return null;
  if (m.limit <= 0) return 1;
  return Math.min(1, Math.max(0, m.used / m.limit));
}

/** Over 80% used is a warning (design 8.2). */
export function level(ratio: number | null, exhausted = false): Level {
  if (exhausted) return 'danger';
  if (ratio === null) return 'ok';
  if (ratio >= 1) return 'danger';
  return ratio > 0.8 ? 'warn' : 'ok';
}

/** The binding metric of session and link: the one with less left (by count for turns). */
export function minRemaining(q: Quota, key: MetricKey): number | null {
  const s = remaining((q.session as Record<string, Metric> | undefined)?.[key]);
  const l = remaining((q.link as Record<string, Metric>)[key]);
  if (s === null) return l;
  if (l === null) return s;
  return Math.min(s, l);
}

/** The larger used ratio of session and link (the scope closer to its limit). */
export function maxRatio(q: Quota, key: MetricKey): number | null {
  const s = usedRatio((q.session as Record<string, Metric> | undefined)?.[key]);
  const l = usedRatio((q.link as Record<string, Metric>)[key]);
  if (s === null) return l;
  if (l === null) return s;
  return Math.max(s, l);
}

/** Text of the exhausted reason ("이 링크의 대화 턴 한도를 모두 사용했습니다"), '' when not exhausted. */
export function exhaustedText(q: Quota | null): string {
  if (!q?.exhausted) return '';
  return `${quotaWhat(q.exhausted)} 한도를 모두 사용했습니다. 더 이상 메시지를 보낼 수 없습니다.`;
}

/** Compact number: 1234 -> "1,234", 12345 -> "12.3k", 2500000 -> "2.5M". */
export function compact(n: number): string {
  const a = Math.abs(n);
  if (a >= 1e9) return trim(n / 1e9) + 'B';
  if (a >= 1e6) return trim(n / 1e6) + 'M';
  if (a >= 1e4) return trim(n / 1e3) + 'k';
  return n.toLocaleString('ko-KR');
}
const trim = (x: number) => (Math.abs(x) >= 100 ? Math.round(x).toString() : x.toFixed(1).replace(/\.0$/, ''));

/** Bytes as KB/MB/GB. */
export function bytes(n: number): string {
  if (n >= 1 << 30) return trim(n / (1 << 30)) + 'GB';
  if (n >= 1 << 20) return trim(n / (1 << 20)) + 'MB';
  if (n >= 1 << 10) return Math.round(n / (1 << 10)) + 'KB';
  return n + 'B';
}

/** "3일", "5시간", "12분", "1분 미만" until `iso` (null: no expiry; '' when past). */
export function timeLeft(iso: string | null | undefined, now = Date.now()): string | null {
  if (!iso) return null;
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return null;
  const ms = t - now;
  if (ms <= 0) return '';
  const min = Math.floor(ms / 60000);
  if (min < 1) return '1분 미만';
  if (min < 60) return `${min}분`;
  const h = Math.floor(min / 60);
  if (h < 48) return `${h}시간`;
  return `${Math.floor(h / 24)}일`;
}

/** "12 / 40" style value of a metric (bytes for attach_bytes, decimal credits for credits). */
export function metricValue(key: string, m: Metric): string {
  const f = key === 'attach_bytes' ? bytes : key === 'credits' ? formatCredits : compact;
  return m.limit === null ? `${f(m.used)} / 제한 없음` : `${f(m.used)} / ${f(m.limit)}`;
}
