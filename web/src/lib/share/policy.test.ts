import { describe, expect, it } from 'vitest';
import {
  clonePolicy,
  defaultPolicy,
  durationLabel,
  expiresAtFor,
  FORM_PATHS,
  fromDisplay,
  getPath,
  issuesAt,
  LINK_FIELDS,
  presetOf,
  setPath,
  toDisplay,
  unplacedIssues,
  validatePolicy,
} from './policy';
import { normalizePath, policyIssues, shareURL } from './api';
import { ApiError } from '../api';

const model = { provider: 'anthropic', model: 'claude-haiku-5-5' };
const valid = () => defaultPolicy(model);
const paths = (p: ReturnType<typeof valid>) => validatePolicy(p).errors.map((e) => e.path);

describe('defaultPolicy', () => {
  it('matches the design defaults: guest features on, finite link caps, the given model', () => {
    const p = valid();
    expect(p.v).toBe(1);
    expect(p.features).toMatchObject({ attachments: true, web_search: true, web_fetch: true, code_execution: true, show_thinking: true });
    expect(p.features.attachment_types).toEqual(['image', 'pdf', 'text', 'office']);
    for (const f of LINK_FIELDS.filter((x) => !x.nullable)) expect(Number.isFinite(getPath(p, f.path))).toBe(true);
    expect(p.models.allowed).toEqual([model]);
    expect(p.models.default).toEqual(model);
    expect(validatePolicy(p)).toEqual({ errors: [], warnings: [] });
  });
  it('clones deeply', () => {
    const p = valid();
    const c = clonePolicy(p);
    c.limits.link.turns = 1;
    c.models.allowed.push({ provider: 'x', model: 'y' });
    expect(p.limits.link.turns).toBe(200);
    expect(p.models.allowed).toHaveLength(1);
  });
});

describe('validatePolicy', () => {
  it('requires finite link limits (null, NaN, fractions, out of range)', () => {
    const p = valid();
    setPath(p, 'limits.link.turns', null);
    setPath(p, 'limits.link.input_tokens', NaN);
    setPath(p, 'limits.link.output_tokens', 1.5);
    setPath(p, 'limits.link.sessions', 0);
    setPath(p, 'limits.link.web_searches', 0); // 0 is allowed
    const e = validatePolicy(p).errors;
    expect(e.find((x) => x.path === 'limits.link.turns')?.message).toContain('필수');
    expect(e.find((x) => x.path === 'limits.link.input_tokens')?.message).toContain('숫자');
    expect(e.find((x) => x.path === 'limits.link.output_tokens')?.message).toContain('정수');
    expect(e.find((x) => x.path === 'limits.link.sessions')?.message).toContain('1–100,000');
    expect(e.some((x) => x.path === 'limits.link.web_searches')).toBe(false);
  });
  it('allows null session and rate limits', () => {
    const p = valid();
    for (const k of Object.keys(p.limits.session)) setPath(p, `limits.session.${k}`, null);
    for (const k of Object.keys(p.limits.rate)) setPath(p, `limits.rate.${k}`, null);
    expect(paths(p)).toEqual([]);
  });
  it('checks the turn ranges', () => {
    const p = valid();
    p.limits.turn.max_output_tokens = 255;
    p.limits.turn.max_input_tokens = 999;
    p.limits.turn.max_message_chars = 200_001;
    expect(paths(p)).toEqual(['limits.turn.max_output_tokens', 'limits.turn.max_input_tokens', 'limits.turn.max_message_chars']);
  });
  it('cross-field rules: default in allowed, office needs code execution, fetch needs search', () => {
    const p = valid();
    p.models.default = { provider: 'google-aistudio', model: 'gemini' };
    p.features.code_execution = false;
    p.features.web_search = false;
    expect(paths(p)).toEqual(['models.default', 'features.attachment_types', 'features.web_fetch']);
  });
  it('needs at least one allowed model and at most 20', () => {
    const p = valid();
    p.models.allowed = [];
    expect(paths(p)).toContain('models.allowed');
    p.models.allowed = Array.from({ length: 21 }, (_, i) => ({ provider: 'p', model: 'm' + i }));
    p.models.default = p.models.allowed[0];
    expect(validatePolicy(p).errors.find((e) => e.path === 'models.allowed')?.message).toContain('20');
  });
  it('rejects the owner-only OpenAI provider without rejecting compatible servers', () => {
    const p = valid();
    p.models.allowed.push({ provider: 'openai-compat-local', model: 'llama' });
    expect(paths(p)).toEqual([]);
    p.models.allowed.push({ provider: 'openai', model: 'gpt-6.3-astra' });
    expect(paths(p)).toContain('models.allowed');
  });
  it('caps attachments per message by the server limit when known', () => {
    const p = valid();
    p.features.max_attachments_per_message = 8;
    expect(validatePolicy(p, { maxAttachments: 10 }).errors).toEqual([]);
    expect(validatePolicy(p, { maxAttachments: 5 }).errors.map((e) => e.path)).toEqual(['features.max_attachments_per_message']);
  });
  it('limits the prompt and welcome lengths', () => {
    const p = valid();
    p.system_prompt = 'x'.repeat(100_001);
    p.welcome = 'y'.repeat(2001);
    expect(paths(p)).toEqual(['system_prompt', 'welcome']);
  });
  it('warns when a session limit exceeds the link limit', () => {
    const p = valid();
    p.limits.session.turns = 500;
    const v = validatePolicy(p);
    expect(v.errors).toEqual([]);
    expect(v.warnings.join()).toContain('세션 대화 턴 한도(500)가 링크 한도(200)보다 큽니다');
  });
});

describe('issue mapping', () => {
  it('normalizes server paths', () => {
    expect(normalizePath('/limits/link/turns')).toBe('limits.link.turns');
    expect(normalizePath('$.models.allowed[0]')).toBe('models.allowed.0');
    expect(normalizePath('policy.features.web_fetch')).toBe('features.web_fetch');
    expect(normalizePath('limits.turn.max_output_tokens')).toBe('limits.turn.max_output_tokens');
  });
  it('reads invalid_policy errors from an ApiError', () => {
    const e = new ApiError(400, 'bad', 'invalid_policy', '', { detail: { errors: [{ path: '/limits/link/turns', message: '범위 밖' }, { path: 'models.allowed[1]', message: '없는 모델' }] } });
    expect(policyIssues(e)).toEqual([
      { path: 'limits.link.turns', message: '범위 밖' },
      { path: 'models.allowed.1', message: '없는 모델' },
    ]);
    expect(policyIssues(new ApiError(400, 'x', 'bad_request'))).toEqual([]);
  });
  it('places issues at fields and lists the rest', () => {
    const issues = [
      { path: 'models.allowed.1', message: 'a' },
      { path: 'limits.link.turns', message: 'b' },
      { path: 'v', message: 'c' },
      { path: '', message: 'd' },
    ];
    expect(issuesAt(issues, 'models.allowed').map((i) => i.message)).toEqual(['a']);
    expect(unplacedIssues(issues, FORM_PATHS).map((i) => i.message)).toEqual(['c', 'd']);
  });
  it('builds the share URL from the relative path', () => {
    expect(shareURL('/s/abcdefghijk2#sec', 'https://chat.example')).toBe('https://chat.example/s/abcdefghijk2#sec');
  });
});

describe('display units and expiry', () => {
  it('shows attach_bytes in MB', () => {
    const f = LINK_FIELDS.find((x) => x.path === 'limits.link.attach_bytes')!;
    expect(toDisplay(f, 104_857_600)).toBe(100);
    expect(fromDisplay(f, 1.5)).toBe(1_572_864);
  });
  it('computes expires_at from presets', () => {
    const now = Date.parse('2026-10-26T00:00:00Z');
    expect(expiresAtFor('none', '', now)).toBeNull();
    expect(expiresAtFor('24h', '', now)).toBe('2026-10-27T00:00:00.000Z');
    expect(expiresAtFor('7d', '', now)).toBe('2026-11-02T00:00:00.000Z');
    expect(() => expiresAtFor('custom', '', now)).toThrow();
    expect(() => expiresAtFor('custom', '2020-01-01T00:00', now)).toThrow('이후');
  });
  it('maps durations to presets and labels', () => {
    expect(presetOf(null)).toBe('none');
    expect(presetOf(604800)).toBe('7d');
    expect(presetOf(1234)).toBe('custom');
    expect(durationLabel(604800)).toBe('7일');
    expect(durationLabel(7200)).toBe('2시간');
    expect(durationLabel(null)).toBe('만료 없음');
  });
});

describe('server messages', () => {
  it('translates the known English messages', async () => {
    const { koMessage } = await import('./policy');
    expect(koMessage('required')).toBe('필수 항목입니다');
    expect(koMessage('must be between 1 and 1000000')).toBe('1–1,000,000 사이여야 합니다');
    expect(koMessage('web_fetch needs web_search')).toBe('페이지 읽기는 웹 검색을 켜야 쓸 수 있습니다');
    expect(koMessage('limits.session.turns (500) is above the link limit (200); the link limit applies')).toBe('세션 대화 턴 한도(500)가 링크 한도(200)보다 큽니다');
    expect(koMessage('something new')).toBe('something new');
  });
});
