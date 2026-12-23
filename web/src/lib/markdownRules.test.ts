import { beforeAll, describe, expect, it } from 'vitest';
import { preloadLibsFor, renderMarkdown } from './markdown.svelte';

function dom(md: string): HTMLElement {
  const div = document.createElement('div');
  div.innerHTML = renderMarkdown(md);
  return div;
}
const texts = (root: Element, sel: string) => [...root.querySelectorAll(sel)].map((e) => e.textContent);
/** Rows of the first table as cell texts (formulas as TeX). */
function rows(md: string): string[][] {
  const root = dom(md);
  for (const k of root.querySelectorAll('.katex')) k.replaceWith(k.querySelector('annotation')!.textContent!);
  return [...(root.querySelector('table')?.rows ?? [])].map((r) => [...r.cells].map((c) => c.textContent!));
}

beforeAll(async () => {
  await preloadLibsFor(['$x$', '```js\nx\n```'], 10_000);
});

describe('strikethrough', () => {
  it.each([
    '기간은 3~5일이고 비용은 10~20만원',
    '~한 글자~',
    '약 ~100개, ~200개',
    '좋아요~~! 네~~!',
    '감사합니다~~(웃음) 또 봐요~~!',
    '네~~"좋아요" 하하~~ 그래요',
    '~~ 공백 ~~',
    '\\~~취소 아님\\~~',
    '`~~코드~~`',
  ])('leaves %j alone', (md) => {
    expect(dom(md).querySelector('del')).toBeNull();
  });

  it.each([
    ['~~취소~~', '취소'],
    ['~~취소~~는', '취소'],
    ['~~취소(선)~~은 문장', '취소(선)'],
    ['가격~~(이전)~~은', '(이전)'],
    ['~~`코드`~~는', '코드'],
    ['가~~`코드`~~는', '코드'],
    ['~~**취소**~~는', '취소'],
    ['~~취소 *기울임(b)*~~는', '취소 기울임(b)'],
    ['~~"인용"~~이라고', '"인용"'],
    ['~~3~5일~~ 7일', '3~5일'],
    ['3~5일 ~~10~20일~~', '10~20일'],
    ['~~10,000원(정가)~~8,000원', '10,000원(정가)'],
    ['~~a **b** c~~', 'a b c'],
  ])('strikes %j', (md, want) => {
    expect(texts(dom(md), 'del')).toEqual([want]);
  });

  it('keeps the text around several spans', () => {
    const root = dom('~~하나~~ 둘 ~~셋(3)~~은 1~2개');
    expect(texts(root, 'del')).toEqual(['하나', '셋(3)']);
    expect(root.textContent!.trim()).toBe('하나 둘 셋(3)은 1~2개');
  });
});

describe('strong and emphasis next to punctuation', () => {
  it.each([
    ['**"중요"**은', ['"중요"']],
    ['**강조(괄호)**은 그대로', ['강조(괄호)']],
    ['이것은**(중요)**합니다', ['(중요)']],
    ['**`코드`**는', ['코드']],
    ['**10%**~**20%**', ['10%', '20%']],
    ['**10%**~20% 할인, **3월(초)**~5월', ['10%', '3월(초)']],
    ['__굵게__~3일', ['굵게']],
    ['**가격:**10,000원, **원인:**API 키', ['가격:', '원인:']],
    ['**50%**가 **A.**로', ['50%', 'A.']],
    ['끝.**시작**합니다. **다음(b)**은', ['시작', '다음(b)']],
  ])('renders %j', (md, want) => {
    expect(texts(dom(md), 'strong')).toEqual(want);
  });

  it('follows CommonMark for other scripts and spaces', () => {
    expect(dom('a**"b"**c').querySelector('strong')).toBeNull();
    expect(dom('(a)**2 + (b)**2').querySelector('strong')).toBeNull();
    expect(dom('총액 = 단가*(1+세율)*수량').querySelector('em')).toBeNull();
    expect(dom('2 ** 3 ** 4').querySelector('strong')).toBeNull();
  });

  it('keeps emphasis next to a single tilde', () => {
    expect(texts(dom('_강조_~10, *기울임*~20'), 'em')).toEqual(['강조', '기울임']);
  });

  it('handles characters outside the BMP before the closing run', () => {
    expect(texts(dom('**좋음👍**은 ~~나쁨👎~~은'), 'strong, del')).toEqual(['좋음👍', '나쁨👎']);
  });
});

describe('tables', () => {
  const H = '| a | b |\n|---|---|\n';

  it('keeps cells with pipes inside code and formulas', () => {
    expect(rows(H + '| `x|y` | 2 |')).toEqual([['a', 'b'], ['x|y', '2']]);
    expect(rows(H + '| `a || b` | `c|d` |')).toEqual([['a', 'b'], ['a || b', 'c|d']]);
    expect(rows(H + '| $|x|$ | 2 |')).toEqual([['a', 'b'], ['|x|', '2']]);
    expect(rows(H + '| \\(P(A|B)\\) | 2 |')).toEqual([['a', 'b'], ['P(A|B)', '2']]);
    expect(rows('| `a|b` | c |\n|---|---|\n| 1 | 2 |')).toEqual([['a|b', 'c'], ['1', '2']]);
  });

  it('keeps code with pipes in a row with missing cells', () => {
    expect(rows('| a | b | c |\n|---|---|---|\n| `x || y` | 1 |')[1]).toEqual(['x || y', '1', '']);
  });

  it('keeps standard rows as GFM reads them', () => {
    expect(rows(H + '| `x\\|y` | 2 |')).toEqual([['a', 'b'], ['x|y', '2']]);
    expect(rows(H + '| ` | ` |')).toEqual([['a', 'b'], ['`', '`']]);
    expect(rows(H + '| $5 | $6 |\n| 1 |')).toEqual([['a', 'b'], ['$5', '$6'], ['1', '']]);
    expect(rows(H + '| 3~5 | 6~7 |')).toEqual([['a', 'b'], ['3~5', '6~7']]);
  });

  it('repairs a delimiter row of the wrong length', () => {
    expect(rows('| a | b | c |\n|---|---|\n| 1 | 2 | 3 |')).toEqual([['a', 'b', 'c'], ['1', '2', '3']]);
    expect(rows('| a | b |\n|---|---|---|\n| 1 | 2 | 3 |')).toEqual([['a', 'b', ''], ['1', '2', '3']]);
  });

  it('does not make tables of prose', () => {
    expect(dom('| a | b |\n|' + '---|'.repeat(300)).querySelector('table')).toBeNull();
    expect(dom('a | b\n--- | --- | ---').querySelector('table')).toBeNull();
    expect(dom('| a | b |\n|---').querySelector('table')).toBeNull();
    expect(dom('a|b\n---').querySelector('table')).toBeNull();
  });

  it('continues with the text after a repaired table', () => {
    const root = dom('앞\n| a | b |\n|---|---|\n| `x|y` | 2 |\n\n다음 `문장`\n\n- | a | b |\n  |---|---|\n  | `p|q` | 1 |\n- 둘');
    expect(root.querySelectorAll('table').length).toBe(2);
    expect(texts(root, 'p')).toEqual(['앞', '다음 문장']);
    expect(texts(root, 'li').at(-1)).toBe('둘');
    expect(texts(root, 'td')).toEqual(['x|y', '2', 'p|q', '1']);
  });

  it('wraps every table, also raw HTML ones with attributes', () => {
    const root = dom('<table class="x"><tr><td>1</td></tr></table>\n\n' + H + '| 1 | 2 |');
    expect(root.querySelectorAll('.table-wrap > table').length).toBe(2);
    expect(root.querySelectorAll('.table-wrap').length).toBe(2);
  });

  // Inputs that are slow in marked itself (runs that never close) stay short.
  it('stays fast on hostile rows', () => {
    const t = performance.now();
    for (const cell of ['`|', '$|', '\\(|', '``|`', '$$|']) renderMarkdown(H + '| ' + cell.repeat(3000) + ' |');
    renderMarkdown('가)**나~~('.repeat(100));
    renderMarkdown('| a |\n'.repeat(500));
    renderMarkdown('~_'.repeat(400));
    renderMarkdown('~~가)'.repeat(150));
    renderMarkdown('가~~('.repeat(2500));
    renderMarkdown('a|b\n-|-|-\n'.repeat(1600));
    renderMarkdown(H + '|' + '`'.repeat(32_000) + 'a|b|c|');
    renderMarkdown('a|b\n-|-' + ' '.repeat(32_000) + 'x');
    renderMarkdown('<table '.repeat(5000));
    expect(performance.now() - t).toBeLessThan(5000);
  });
});
