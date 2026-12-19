// Short Korean relative times for lists ("방금", "5분 전", "어제", "3일 전", "10월 2일").

const rtf = new Intl.RelativeTimeFormat('ko', { numeric: 'auto' });

/** How long ago `ts` was, relative to `now`; '' for an invalid date. */
export function relativeTime(ts: string, now = new Date()): string {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return '';
  const sec = Math.round((now.getTime() - d.getTime()) / 1000);
  if (sec < 60) return '방금';
  if (sec < 3600) return rtf.format(-Math.floor(sec / 60), 'minute');
  // Calendar days from here on, so "어제" means the previous date.
  const day = (x: Date) => Math.floor(new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime() / 86_400_000);
  const days = Math.round(day(now) - day(d));
  if (days <= 0) return rtf.format(-Math.floor(sec / 3600), 'hour');
  if (days < 7) return rtf.format(-days, 'day');
  return d.toLocaleDateString('ko-KR', d.getFullYear() === now.getFullYear() ? { month: 'short', day: 'numeric' } : { dateStyle: 'medium' });
}
