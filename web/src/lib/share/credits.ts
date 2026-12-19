// Credits (design 2.6): a relative cost unit (1 크레딧 ≈ $1 in the default
// seed) computed from token and tool usage with the owner's weight table.
// Matching mirrors the server (first matching glob on "provider:model",
// case-insensitive; no match = the table's largest weights). The server
// stays the authority; this drives the editor's live preview and checks.
import type { ModelRef, ModelWeight, PolicyIssue, WeightTable } from './types';

/** The tooltip that explains the unit. */
export const CREDIT_TOOLTIP = '1 크레딧 ≈ $1 기준의 상대값입니다. 실제 청구 금액이 아니라 소유자가 정한 가중치로 계산한 사용량입니다.';

/** Server limits (share.NormalizeWeights). */
export const MAX_WEIGHT_ENTRIES = 100;
export const MAX_PATTERN_LEN = 200;
export const MAX_WEIGHT_LABEL = 80;
export const MAX_TOKEN_WEIGHT = 10_000;
export const MAX_TOOL_WEIGHT = 1_000;

/** Display of a credit amount: "0.05", "1.2345", "12", "<0.0001". */
export function formatCredits(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n)) return '';
  if (n === 0) return '0';
  const a = Math.abs(n);
  if (a < 0.0001) return n < 0 ? '>-0.0001' : '<0.0001';
  const digits = a >= 100 ? 0 : a >= 1 ? 2 : 4;
  return n.toLocaleString('ko-KR', { maximumFractionDigits: digits, minimumFractionDigits: 0 });
}

/** "0.05 크레딧" */
export const creditsText = (n: number | null | undefined) => `${formatCredits(n)} 크레딧`;

/** Glob match ('*' any run, '?' one character), case-insensitive. */
export function glob(pattern: string, s: string): boolean {
  const p = [...pattern.toLowerCase()];
  const t = [...s.toLowerCase()];
  let pi = 0;
  let ti = 0;
  let star = -1;
  let mark = 0;
  while (ti < t.length) {
    if (pi < p.length && (p[pi] === '?' || p[pi] === t[ti])) {
      pi++;
      ti++;
    } else if (pi < p.length && p[pi] === '*') {
      star = pi++;
      mark = ti;
    } else if (star >= 0) {
      pi = star + 1;
      ti = ++mark;
    } else return false;
  }
  while (pi < p.length && p[pi] === '*') pi++;
  return pi === p.length;
}

/** Index of the first entry matching the model (-1: none). */
export function matchIndex(models: ModelWeight[], ref: ModelRef): number {
  const key = `${ref.provider}:${ref.model}`;
  return models.findIndex((m) => glob(m.pattern.trim(), key));
}

/** The weights of an unmatched model: the largest input and output weight. */
export function fallbackWeights(models: ModelWeight[]): { input_per_mtok: number; output_per_mtok: number } {
  let i = 0;
  let o = 0;
  for (const m of models) {
    if (Number.isFinite(m.input_per_mtok)) i = Math.max(i, m.input_per_mtok);
    if (Number.isFinite(m.output_per_mtok)) o = Math.max(o, m.output_per_mtok);
  }
  return { input_per_mtok: i, output_per_mtok: o };
}

const PATTERN_RE = /^[A-Za-z0-9._\-*?:/@+]+$/;

/**
 * At most 6 decimal places (micro-credits), decided from the number's
 * shortest decimal representation (no scaled float tolerance: 16701.678101
 * is valid although 16701.678101 * 1e6 is not an exact integer in floats).
 */
export function sixDecimals(v: number): boolean {
  if (!Number.isFinite(v)) return false;
  const m = /^-?(\d+)(?:\.(\d+))?(?:e([+-]\d+))?$/i.exec(String(v));
  if (!m) return false;
  const frac = (m[2] ?? '').length - Number(m[3] ?? 0);
  return frac <= 6;
}

function checkWeight(v: unknown, path: string, hi: number, out: PolicyIssue[]) {
  if (typeof v !== 'number' || !Number.isFinite(v)) return void out.push({ path, message: '숫자를 입력하세요' });
  if (v < 0 || v > hi) return void out.push({ path, message: `0–${hi.toLocaleString('ko-KR')} 사이여야 합니다` });
  if (!sixDecimals(v)) out.push({ path, message: '소수점 아래 6자리까지 입력할 수 있습니다' });
}

/** Local checks of a weight table (mirrors share.NormalizeWeights). */
export function validateWeights(t: WeightTable): PolicyIssue[] {
  const out: PolicyIssue[] = [];
  if (t.models.length === 0) out.push({ path: 'models', message: '항목을 하나 이상 두세요' });
  if (t.models.length > MAX_WEIGHT_ENTRIES) out.push({ path: 'models', message: `항목은 ${MAX_WEIGHT_ENTRIES}개까지입니다` });
  const seen = new Map<string, number>();
  t.models.forEach((m, i) => {
    const p = `models.${i}`;
    const pat = m.pattern.trim();
    const [prov, model, extra] = pat.split(':');
    if (!pat) out.push({ path: p + '.pattern', message: '패턴을 입력하세요' });
    else if (pat.length > MAX_PATTERN_LEN) out.push({ path: p + '.pattern', message: `${MAX_PATTERN_LEN}자까지입니다` });
    else if (!prov || !model || extra !== undefined) out.push({ path: p + '.pattern', message: 'provider:model 형식이어야 합니다 (* ? 사용 가능)' });
    else if (!PATTERN_RE.test(pat)) out.push({ path: p + '.pattern', message: '영문, 숫자와 . _ - * ? : / @ + 만 쓸 수 있습니다' });
    else {
      const k = pat.toLowerCase();
      const j = seen.get(k);
      if (j !== undefined) out.push({ path: p + '.pattern', message: `${j + 1}번 항목과 같은 패턴입니다` });
      else seen.set(k, i);
    }
    if (m.label.trim().length > MAX_WEIGHT_LABEL) out.push({ path: p + '.label', message: `${MAX_WEIGHT_LABEL}자까지입니다` });
    checkWeight(m.input_per_mtok, p + '.input_per_mtok', MAX_TOKEN_WEIGHT, out);
    checkWeight(m.output_per_mtok, p + '.output_per_mtok', MAX_TOKEN_WEIGHT, out);
  });
  checkWeight(t.tools.web_search, 'tools.web_search', MAX_TOOL_WEIGHT, out);
  checkWeight(t.tools.web_fetch, 'tools.web_fetch', MAX_TOOL_WEIGHT, out);
  checkWeight(t.tools.code_exec_turn, 'tools.code_exec_turn', MAX_TOOL_WEIGHT, out);
  return out;
}

/** The server's English weight messages in Korean (unknown ones pass through). */
export function koWeightMessage(msg: string): string {
  let m: RegExpExecArray | null;
  if (msg === 'required') return '필수 항목입니다';
  if ((m = /^must list 1 to (\d+) entries$/.exec(msg))) return `항목은 1–${m[1]}개여야 합니다`;
  if (msg.startsWith('must look like provider:model')) return 'provider:model 형식이어야 합니다 (* ? 사용 가능)';
  if (msg.startsWith('may only contain')) return '영문, 숫자와 . _ - * ? : / @ + 만 쓸 수 있습니다';
  if ((m = /^duplicate of models\[(\d+)\]$/.exec(msg))) return `${Number(m[1]) + 1}번 항목과 같은 패턴입니다`;
  if ((m = /^must be between (\S+) and (\S+)$/.exec(msg))) return `${m[1]}–${m[2]} 사이여야 합니다`;
  if (msg.startsWith('must be a decimal number')) return '소수점 아래 6자리까지의 숫자를 입력하세요';
  if ((m = /^at most (\d+) characters$/.exec(msg))) return `${m[1]}자까지입니다`;
  if ((m = /^model (\S+)\/(\S+) matches no credit weight/.exec(msg))) return `${m[2]} (${m[1]}): 맞는 가중치가 없어 가장 큰 가중치로 계산합니다`;
  if (msg.startsWith('some weights are approximate')) return '일부 가중치는 대략적인 초기값입니다. 조정하세요';
  return msg;
}

export const cloneWeights = (t: WeightTable): WeightTable => JSON.parse(JSON.stringify(t)) as WeightTable;
