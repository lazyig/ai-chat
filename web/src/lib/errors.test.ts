import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  apiErrorText,
  ConnectionError,
  errText,
  quotaCappedText,
  requestDetail,
  shareErrorText,
  shareKindText,
  streamErrorText,
  toolsLimitedText,
  uploadErrorText,
} from './errors';
import { ApiError, api } from './api';
import { mode } from './mode.svelte';
import { json, mockFetch } from '../test/fetchMock';

describe('share error wording (7.5, 7.6)', () => {
  it('maps every guest/owner code', () => {
    for (const c of [
      'guest_session_required', 'session_revoked', 'link_not_found', 'share_unavailable', 'share_disabled', 'link_revoked',
      'link_expired', 'quota_exhausted', 'rate_limited', 'context_budget_exceeded', 'forbidden_by_policy', 'no_model_available',
      'link_not_active', 'conflict',
    ]) expect(shareErrorText(c), c).not.toBe('');
    expect(shareErrorText('bad_request')).toBe('');
    expect(shareErrorText('internal')).toBe('');
  });
  it('uses the details', () => {
    expect(shareErrorText('quota_exhausted', { scope: 'session', metric: 'conversations' })).toBe('내 세션의 대화 수 한도를 모두 사용했습니다.');
    expect(shareErrorText('quota_exhausted', { scope: 'link', metric: 'sessions' })).toBe('이 링크의 사용자(세션) 수 한도를 모두 사용했습니다.');
    expect(shareErrorText('rate_limited', {}, 12)).toContain('12초 후');
    expect(shareErrorText('rate_limited', { scope: 'ip' }, 515)).toBe('같은 네트워크에서 최근 요청이 많습니다. 8분 35초 후에 다시 시도해 주세요.');
    expect(shareErrorText('rate_limited', { scope: 'link' })).toBe('지금 이 링크를 쓰는 사람이 많습니다. 잠시 후 다시 시도해 주세요.');
    expect(shareErrorText('context_budget_exceeded', { max_input_tokens: 100000 })).toContain('100,000 토큰');
    expect(shareErrorText('forbidden_by_policy', { field: 'model' })).toContain('(model)');
    expect(shareErrorText('quota_exhausted', { scope: 'link', metric: 'credits' })).toBe('이 링크의 크레딧 한도를 모두 사용했습니다.');
    expect(shareErrorText('context_budget_exceeded', { max_input_tokens: 50000, max_credits: 0.01 })).toContain('응답당 크레딧 한도(0.01 크레딧)');
    expect(shareErrorText('storage_full', { scope: 'link' })).toBe('이 링크의 첨부 저장 공간이 가득 찼습니다.');
    expect(shareErrorText('storage_full', {})).toBe(''); // the owner's existing message stays
  });
  it('maps the new SSE error kinds', () => {
    for (const k of ['quota_exhausted', 'input_count_failed', 'context_budget_exceeded', 'link_revoked', 'link_check_failed']) expect(shareKindText(k), k).not.toBe('');
    expect(shareKindText('rate_limit')).toBe(''); // provider 429 keeps its own text
  });
  it('notices', () => {
    expect(toolsLimitedText({ disabled: ['web_search', 'code_execution'], reason: 'quota' })).toBe('이번 응답에서는 웹 검색, 코드 실행을(를) 쓸 수 없습니다 (남은 한도 부족)');
    expect(quotaCappedText({ max_output_tokens: 1024 })).toContain('1,024 토큰');
  });
});

describe('owner API errors in Korean', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    mode.setGuest('');
  });

  it('maps codes and bare statuses, keeps Korean server text', () => {
    expect(apiErrorText('internal', 500, 'internal error')).toBe('서버 오류가 발생했습니다. 잠시 후 다시 시도해 주세요.');
    expect(apiErrorText('', 502, '502 Bad Gateway')).toContain('일시적으로');
    expect(apiErrorText('', 503, 'Service Unavailable')).toContain('일시적으로');
    expect(apiErrorText('message_too_large', 413, 'message too long')).toContain('메시지가 너무 깁니다');
    expect(apiErrorText('conversation_too_large', 413, 'x')).toContain('새 대화에서');
    expect(apiErrorText('busy', 409, 'an upload is in progress; try again shortly')).toContain('업로드가 진행 중');
    expect(apiErrorText('busy', 409, 'a response is already being generated')).toContain('다른 곳에서 응답을 생성 중');
    expect(apiErrorText('bad_request', 400, 'title too long')).toBe('요청을 처리할 수 없습니다 (title too long).');
    expect(apiErrorText('attachment_too_large', 413, 'x', { max: 10 << 20 })).toBe('파일이 너무 큽니다 (최대 10MB).');
    // Already Korean, form validation and unknown codes keep the server text.
    expect(apiErrorText('busy', 429, '동시에 생성할 수 있는 답변 수를 넘었습니다')).toBe('');
    expect(apiErrorText('invalid_policy', 400, 'limits: bad')).toBe('');
    expect(apiErrorText('something_new', 400, 'x')).toBe('');
    expect(apiErrorText('', 418, "418 I'm a teapot")).toBe('요청을 처리하지 못했습니다 (HTTP 418).');
  });

  it('toError keeps the raw text and share codes win', async () => {
    mockFetch((req) =>
      req.url.endsWith('/models')
        ? json(500, { error: 'internal error', code: 'internal' }, { 'X-Request-Id': 'r1' })
        : json(429, { error: '요청이 너무 잦습니다', code: 'rate_limited', detail: { scope: 'session', retry_after: 5 } }),
    );
    const e = (await api.models().catch((x) => x)) as ApiError;
    expect(e).toBeInstanceOf(ApiError);
    expect(e.message).toBe('서버 오류가 발생했습니다. 잠시 후 다시 시도해 주세요.');
    expect(e.raw).toBe('internal error');
    expect(requestDetail(e)).toBe('요청 ID r1 · 500 internal error');
    const r = (await api.listConversations().catch((x) => x)) as ApiError;
    expect(r.message).toBe('짧은 시간에 보낼 수 있는 요청 수를 넘었습니다. 5초 후에 다시 시도해 주세요.');
  });

  it('the detail line shows the raw text to the owner only', () => {
    const e = new ApiError(500, 'internal error', 'internal', 'r2');
    e.message = '서버 오류';
    expect(requestDetail(e)).toBe('요청 ID r2 · 500 internal error');
    // The browser's own text of a failed fetch ("Failed to fetch") is not shown.
    expect(requestDetail(new ConnectionError(new TypeError('Failed to fetch')))).toBeUndefined();
    mode.setGuest('abcdefghijk2');
    expect(requestDetail(e)).toBe('요청 ID r2');
    expect(requestDetail(new Error('x'))).toBeUndefined();
  });

  it('a failed fetch is a ConnectionError with Korean text; aborts stay aborts', async () => {
    mockFetch(() => {
      throw new TypeError('Failed to fetch');
    });
    const e = await api.models().catch((x) => x);
    expect(e).toBeInstanceOf(ConnectionError);
    expect(e.message).toBe('서버에 연결할 수 없습니다. 네트워크 연결을 확인해 주세요.');
    expect(e.raw).toBe('Failed to fetch');
    expect(errText(new TypeError('Load failed'))).toContain('서버에 연결할 수 없습니다');
    expect(errText(new TypeError('x is not a function'))).toBe('x is not a function');
    vi.stubGlobal('navigator', { ...navigator, onLine: false });
    expect(new ConnectionError().message).toContain('오프라인');
    vi.unstubAllGlobals();
    mockFetch(() => {
      throw new DOMException('aborted', 'AbortError');
    });
    const ac = new AbortController();
    ac.abort();
    const a = await api.getConversation('x', { signal: ac.signal }).catch((x) => x);
    expect(a).toBeInstanceOf(DOMException);
  });
});

describe('streamErrorText', () => {
  it('gives Korean headlines and actions per kind', () => {
    expect(streamErrorText('overloaded', 'Anthropic: the API is overloaded (529)')).toEqual({
      headline: '모델이 혼잡합니다. 잠시 후 다시 시도하거나 다른 모델을 써 보세요.',
      detail: 'Anthropic: the API is overloaded (529)',
      retry: true,
      otherModel: true,
    });
    expect(streamErrorText('auth', 'bad key')).toMatchObject({ retry: false, otherModel: true });
    expect(streamErrorText('thinking_only', 'the model only thought')).toMatchObject({ headline: '모델이 생각만 하고 답을 내지 못했습니다.', retry: true, otherModel: true });
    expect(streamErrorText('lease_lost', '')).toMatchObject({ detail: undefined, otherModel: false });
    for (const k of ['context_too_long', 'rate_limit', 'timeout', 'provider', 'output_too_large', 'internal', 'empty', 'idle', 'pause_limit', 'output_limit']) {
      expect(streamErrorText(k, 'raw').headline, k).toMatch(/[가-힣]/);
    }
  });
  it('guest kinds keep their wording; Korean server text wins; unknown kinds show the raw text', () => {
    expect(streamErrorText('quota_exhausted', 'server text')).toMatchObject({ headline: shareKindText('quota_exhausted'), retry: false });
    expect(streamErrorText('provider', '서버의 한국어 설명')).toEqual({ headline: '서버의 한국어 설명', retry: true, otherModel: true });
    expect(streamErrorText('brand_new', 'something broke')).toEqual({ headline: 'something broke', retry: true, otherModel: false });
    expect(streamErrorText(undefined, '')).toMatchObject({ headline: '응답을 생성하지 못했습니다.' });
    // Old rows: the error is the kind name.
    expect(streamErrorText(undefined, 'pause_limit')).toMatchObject({ headline: '도구 실행 단계가 너무 많아 중단되었습니다.', detail: undefined });
  });
});

describe('uploadErrorText', () => {
  const err = (status: number, code: string, detail?: Record<string, unknown>, msg = 'the file is not UTF-8 text') =>
    new ApiError(status, msg, code as never, '', detail ? { detail } : {});
  it('uses detail.reason, then the code, then the status', () => {
    expect(uploadErrorText(err(415, 'unsupported_media_type', { reason: 'text_encoding' }))).toEqual({
      text: 'UTF-8 텍스트가 아닙니다. UTF-8로 저장한 뒤 다시 첨부하세요',
      retry: false,
    });
    expect(uploadErrorText(err(400, 'bad_request', { reason: 'empty_file' })).text).toBe('빈 파일입니다');
    expect(uploadErrorText(err(422, 'bad_image', { reason: 'image_dimensions', max: 8000 })).text).toBe('이미지가 너무 큽니다 (한 변 최대 8,000px)');
    // Both limits (the reply does not say which one a 6000x5000 image broke).
    expect(uploadErrorText(err(422, 'bad_image', { reason: 'image_dimensions', max: 8000, max_pixels: 25_000_000 })).text).toBe(
      '이미지가 너무 큽니다 (한 변 최대 8,000px, 최대 2,500만 화소)',
    );
    // A proxy's bare 413 (HTML body, no code) is the size limit.
    expect(uploadErrorText(new ApiError(413, '413 Request Entity Too Large'))).toEqual({ text: '파일이 너무 큽니다', retry: false });
    expect(uploadErrorText(err(413, 'attachment_too_large', { reason: 'too_large', max: 5 << 20 })).text).toBe('파일이 너무 큽니다 (최대 5MB)');
    expect(uploadErrorText(err(429, 'busy'))).toEqual({ text: '업로드가 몰려 있습니다. 잠시 후 다시 시도하세요', retry: true });
    expect(uploadErrorText(err(503, 'busy')).retry).toBe(true);
    expect(uploadErrorText(err(502, 'internal'))).toEqual({ text: '서버 오류로 올리지 못했습니다', retry: true });
    expect(uploadErrorText(err(507, 'storage_full'))).toMatchObject({ retry: false });
    expect(uploadErrorText(err(400, 'bad_request'))).toEqual({ text: '이 파일은 첨부할 수 없습니다', retry: false });
    expect(uploadErrorText(err(415, ''))).toEqual({ text: '이 파일은 첨부할 수 없습니다', retry: false });
  });
  it('keeps Korean server text and share wording; network errors retry', () => {
    expect(uploadErrorText(err(415, 'unsupported_media_type', undefined, '이 공유 링크에서는 이 형식의 파일을 첨부할 수 없습니다')).text).toBe(
      '이 공유 링크에서는 이 형식의 파일을 첨부할 수 없습니다',
    );
    // A bad_request the client wrapped in Korean is not "server Korean".
    const wrapped = err(400, 'bad_request', undefined, 'the file is empty');
    wrapped.message = '요청을 처리할 수 없습니다 (the file is empty).';
    expect(uploadErrorText(wrapped).text).toBe('이 파일은 첨부할 수 없습니다');
    expect(uploadErrorText(new ConnectionError('x'))).toMatchObject({ retry: true });
    expect(uploadErrorText(new TypeError('Failed to fetch'))).toMatchObject({ retry: true });
  });
});
