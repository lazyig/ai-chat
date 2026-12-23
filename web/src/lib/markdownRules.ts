// Parsing rules on top of marked's GFM, for what models actually write
// (above all in Korean). Each one only changes text that GFM leaves as raw
// markers, strikes by accident or drops from a table:
//   - "~" strikes only when doubled: "3~5일, 10~20명" is two ranges;
//   - ** and ~~ also work next to punctuation without a space, as Korean
//     particles follow directly: "**강조(괄호)**은", "~~`코드`~~는";
//   - a table row with "|" inside code or a formula keeps its cells, and a
//     delimiter row of the wrong length no longer turns the table into text.
import { Tokenizer, type MarkedExtension } from 'marked';

const CJK = '\\p{Script=Hangul}\\p{Script=Han}\\p{Script=Hiragana}\\p{Script=Katakana}';
const OPENING = '\\p{Ps}\\p{Pi}"\'';

const SINGLE_TILDE = /(?<!~)~(?!~)/g;
// Punctuation (not an opening bracket or quote) between the marked text and
// a run that a letter follows: "(괄호)**은". CommonMark never closes there.
const PUNCT_BEFORE_CLOSER = new RegExp(
  `(?![${OPENING}*_~])[\\p{P}\\p{S}](?=\\*+[${CJK}]|~~[\\p{L}\\p{N}])|["'](?=\\*+[${CJK}]|~~[\\p{L}\\p{N}])`,
  'gu',
);
// A run directly after a letter that opens before a bracket, quote, code or
// formula: "은**(괄호)", "가격~~`10`". Sentence marks do not count, so
// "좋아요~~! 네~~!" stays text.
const OPENS_BEFORE_PUNCT = new RegExp(`^(?:\\*+|~~)[${OPENING}\`$]`, 'u');
const CJK_CHAR = new RegExp(`[${CJK}]`, 'u');
const LETTER = /[\p{L}\p{N}]/u;

/** Code spans and inline formulas (as in markdown.svelte.ts) within one table row. */
const PIPE_SPANS = /\\[^(]|(`+)(?!`)(?:.*?[^`])\1(?!`)|\$\$(?:\\.|[^\\$])+?\$\$|\$(?!\s)(?:\\.|[^\\$])+?(?<!\s)\$(?!\d)|\\\(.+?\\\)/g;
const DELIMITER_ROW = /^ {0,3}\|? *:?-+:? *(?:\| *:?-+:? *)*\|? *$/;

/** Number of cells GFM finds in a table row. */
function countCells(row: string): number {
  const inner = row.trim().replace(/^\|/, '');
  let pipes = 0;
  let endsWithPipe = false;
  for (let i = 0; i < inner.length; i++) {
    endsWithPipe = inner[i] === '|';
    if (endsWithPipe) pipes++;
    else if (inner[i] === '\\') i++;
  }
  return pipes + (endsWithPipe ? 0 : 1);
}

/**
 * Escapes the pipes inside code and formulas of a row that has more cells
 * than the table has columns (GFM would drop the surplus). Rows that fit are
 * left alone, so tables written to the GFM rules render as before.
 */
function protectPipes(row: string, columns: number): string {
  if (countCells(row) <= columns) return row;
  const fixed = row.replace(PIPE_SPANS, (m) => (m.length > 2 ? m.replace(/\\.|\|/g, (p) => (p === '|' ? '\\|' : p)) : m));
  return countCells(fixed) >= columns ? fixed : row;
}

/** The table at the start of `src` with repaired rows (same number of lines), or null when nothing needs repair. */
function repairTable(src: string): string | null {
  const headEnd = src.indexOf('\n');
  if (headEnd < 0) return null;
  const delimEnd = src.indexOf('\n', headEnd + 1);
  let head = src.slice(0, headEnd);
  let delim = src.slice(headEnd + 1, delimEnd < 0 ? src.length : delimEnd);
  if (!head.includes('|') || !delim.includes('|') || !DELIMITER_ROW.test(delim)) return null;
  // The table ends at a blank line at the latest.
  const rest = delimEnd < 0 ? '' : src.slice(delimEnd);
  const blank = /\n[ \t]*(?:\n|$)/.exec(rest);
  const body = blank ? rest.slice(0, blank.index) : rest;

  let columns = countCells(delim);
  head = protectPipes(head, columns);
  const headCells = countCells(head);
  // Only for rows that are clearly meant as a table: prose may hold a pipe.
  if (headCells !== columns && columns > 1 && headCells > 1 && /^ {0,3}\|/.test(head) && /^ {0,3}\|/.test(delim)) {
    if (headCells > columns) delim = delim.trimEnd().replace(/\|?$/, '|') + '---|'.repeat(headCells - columns);
    else head = head.trimEnd().replace(/(?<!\\)\|$/, '') + '|' + ' |'.repeat(columns - headCells);
    columns = Math.max(columns, headCells);
  }
  const rows = body.split('\n').map((r) => (r.includes('|') ? protectPipes(r, columns) : r));
  const table = head + '\n' + delim + rows.join('\n');
  return table === src.slice(0, table.length) ? null : table;
}

const gfm = Tokenizer.prototype;

export const markdownRules: MarkedExtension = {
  hooks: {
    // The copy of the text in which marked looks for closing runs (code,
    // links and escapes are already masked). The length must not change.
    emStrongMask(masked: string) {
      return masked.replace(SINGLE_TILDE, 'a').replace(PUNCT_BEFORE_CLOSER, (p) => 'a'.repeat(p.length));
    },
  },
  tokenizer: {
    emStrong(src, maskedSrc, prevChar = '') {
      // Without a previous character the run counts as one that may open.
      const open = src[0] === '*' && CJK_CHAR.test(prevChar) && OPENS_BEFORE_PUNCT.test(src);
      return gfm.emStrong.call(this, src, maskedSrc, open ? '' : prevChar);
    },
    del(src, maskedSrc, prevChar = '') {
      if (!src.startsWith('~~')) return undefined;
      const open = LETTER.test(prevChar) && OPENS_BEFORE_PUNCT.test(src);
      return gfm.del.call(this, src, maskedSrc, open ? '' : prevChar);
    },
    table(src) {
      const repaired = repairTable(src);
      if (repaired === null) return false;
      const token = gfm.table.call(this, repaired);
      // `raw` is what gets consumed: the same lines of the original text.
      if (token) token.raw = src.split('\n', token.raw.split('\n').length).join('\n');
      return token;
    },
  },
};
