// Splits streaming markdown into top-level blocks, so the finished ones can
// be rendered once and cached (see splitBlocks).

const LIST_ITEM = /^(?:[-*+]|\d{1,9}[.)])(?:[ \t]|$)/;
const FENCE = /^ {0,3}(`{3,}|~{3,})/;
// A line that may hold a link reference definition ("[1]: url"), also after
// any mix of quote and list markers ("> - [1]: url") and with escaped "]" in
// the label. Leading indentation is not limited to 3 spaces (definitions
// inside list items are indented). Deliberately loose: a false positive only
// costs the per-block caching.
const REF_DEF = /^(?:[ \t]*(?:>|(?:[-*+]|\d{1,9}[.)])(?=[ \t])))*[ \t]*\[(?:[^\]\\]|\\.)+\]:/;
// Start of a label that does not close on its line ("[multi\nline]: url").
const OPEN_LABEL = /^(?:[ \t]*(?:>|(?:[-*+]|\d{1,9}[.)])(?=[ \t])))*[ \t]*\[(?:[^\]\\]|\\.)*$/;
const REF_DEF_ANYWHERE = /^(?:[ \t]*(?:>|(?:[-*+]|\d{1,9}[.)])(?=[ \t])))*[ \t]*\[(?:[^\]\\]|\\.)+\]:/m;

/** The line may define a link reference (or finish a multi-line label). */
function maybeRefDef(line: string, openLabel: boolean): boolean {
  if (openLabel && line.includes(']:')) return true;
  return line.includes('[') && REF_DEF.test(line);
}

/**
 * Start of a CommonMark HTML block: the end marker for types 1-5 (they run
 * until that marker, across blank lines), 'open' for types 6-7 (they end at
 * a blank line, but their tags may wrap the markdown that follows, e.g.
 * <div> ... </div> around paragraphs), or '' for no HTML block.
 */
function htmlBlockStart(line: string): { end: string; rest: string } | 'open' | null {
  let m = /^ {0,3}<(script|pre|style|textarea)(?=[\s>]|$)/i.exec(line);
  if (m) return { end: `</${m[1].toLowerCase()}>`, rest: line.slice(m[0].length) };
  if ((m = /^ {0,3}<!--/.exec(line))) return { end: '-->', rest: line.slice(m[0].length) };
  if ((m = /^ {0,3}<\?/.exec(line))) return { end: '?>', rest: line.slice(m[0].length) };
  if ((m = /^ {0,3}<!\[CDATA\[/.exec(line))) return { end: ']]>', rest: line.slice(m[0].length) };
  if ((m = /^ {0,3}<![A-Za-z]/.exec(line))) return { end: '>', rest: line.slice(m[0].length) };
  if (/^ {0,3}<\/?[A-Za-z][A-Za-z0-9-]*(?=[\s/>]|$)/.test(line)) return 'open';
  return null;
}

/**
 * Splits streaming markdown into finished top-level blocks and the growing
 * tail, so finished blocks can be rendered once and cached. A boundary is a
 * blank line outside code fences, display math ($$ or \[ blocks) and HTML
 * blocks of types 1-5 (<pre>, <script>, <style>, <textarea>, comments, ...)
 * that is followed by a line that surely starts a new top-level block: not
 * indented (a list item continuation or indented code), and not a list item
 * (it could continue the list above; splitting would make two lists).
 *
 * Splitting is conservative where block-local rendering would differ from
 * rendering the whole document:
 *   - if a line outside code fences, math and HTML blocks may be a link
 *     reference definition ("[1]: url", whose references may sit in any
 *     block; also multi-line labels), nothing is split;
 *   - from the first HTML block of types 6-7 (<div>, <details>, any tag at
 *     the start of a line) on, the rest stays one piece, since such tags may
 *     wrap the markdown after them.
 * This is a heuristic, not a proof: it is checked by rendering every prefix
 * of a set of test documents both ways (whole vs. pieces), but unusual input
 * may still render slightly differently while streaming. The pieces are
 * sanitized separately, so a difference can only affect layout, not safety.
 * Returns the block texts (each ending with its blank line) and the tail.
 */
export function splitBlocks(src: string): { blocks: string[]; tail: string } {
  const whole: { blocks: string[]; tail: string } = { blocks: [], tail: src };
  const blocks: string[] = [];
  let start = 0; // start of the current block
  let fence: { ch: string; len: number } | null = null;
  let math: '' | '$$' | '\\]' = ''; // closing delimiter of an open display-math block
  let html = ''; // end marker of an open HTML block (types 1-5)
  let prevBlank = false;
  let openLabel = false; // a line started a link label that is still open
  let pos = 0;
  scan: while (pos < src.length) {
    const nl = src.indexOf('\n', pos);
    if (nl < 0) {
      // The last line is incomplete: never a boundary, but it may already
      // be a reference definition that applies to the blocks above.
      if (!fence && !math && !html && maybeRefDef(src.slice(pos), openLabel)) return whole;
      break;
    }
    const line = src.slice(pos, nl);
    if (fence) {
      const m = FENCE.exec(line);
      if (m && m[1][0] === fence.ch && m[1].length >= fence.len && line.slice(m[0].length).trim() === '') fence = null;
      prevBlank = false;
    } else if (math) {
      if (line.includes(math)) math = '';
      prevBlank = false;
    } else if (html) {
      if (line.toLowerCase().includes(html)) html = '';
      prevBlank = false;
    } else if (line.trim() === '') {
      prevBlank = true;
    } else {
      if (maybeRefDef(line, openLabel)) return whole;
      if (line.includes('[') && OPEN_LABEL.test(line)) openLabel = true;
      if (prevBlank && pos > start && !/^[ \t]/.test(line) && !LIST_ITEM.test(line)) {
        blocks.push(src.slice(start, pos));
        start = pos;
      }
      prevBlank = false;
      const m = FENCE.exec(line);
      const hb = m ? null : htmlBlockStart(line);
      if (m) {
        // A backtick fence's info string may not contain backticks.
        if (m[1][0] !== '`' || !line.slice(m[0].length).includes('`')) fence = { ch: m[1][0], len: m[1].length };
      } else if (hb === 'open') {
        // The rest stays one piece; a definition in it still applies to
        // the blocks above.
        if (REF_DEF_ANYWHERE.test(src.slice(pos)) || (openLabel && src.includes(']:', pos))) return whole;
        break scan;
      } else if (hb) {
        if (!hb.rest.toLowerCase().includes(hb.end)) html = hb.end;
      } else if (line.trimStart().startsWith('$$') && !line.trim().slice(2).includes('$$')) {
        math = '$$';
      } else if (line.trimStart().startsWith('\\[') && !line.includes('\\]')) {
        math = '\\]';
      }
    }
    pos = nl + 1;
  }
  return { blocks, tail: src.slice(start) };
}
