import { describe, expect, it } from 'vitest';
import { Marked } from 'marked';
import { splitBlocks } from './markdownBlocks';

// ---- splitBlocks: rendering the pieces must equal rendering the whole ----

const plain = new Marked({ gfm: true });
const norm = (s: string) => s.replace(/\s+/g, ' ');

const docs: string[] = [
  '# Title\n\nPara one\nline two\n\n- a\n- b\n\n  continued para in b\n\n- c\n\n1. one\n2. two\n\n3. three\n\nText after.\n\n```py\nx = 1\n\n\ny = 2\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n> quote\n\n> quote2\n\n$$\na\n\nb\n$$\n\nend\n',
  'A\n\n\\[\nx\n\ny\n\\]\n\nafter math\n\nIntro:\n\n    indented code\n\n    more\n\nafter\n\n~~~\n```\n\nstill code\n~~~\n\ndone\n',
  '* item\n\n  ```js\n  let a;\n\n  let b;\n  ```\n\n* item2\n\nPara\n===\n\nnext\n',
  'Text with trailing\n\n```\nunclosed fence\n\nmore\n',
  'Claims need sources [x][1] and [y][2].\n\nMore text [z][1].\n\n[1]: https://a.example/one\n[2]: <https://b.example/two> "T"\n',
  'Intro\n\n<!-- a comment\n\nstill comment -->\n\nAfter comment\n\n<pre>\npre text\n\n*not md*\n</pre>\n\nafter pre\n\n<script>\nlet x;\n\nlet y;\n</script>\n\n<style>\na{}\n\nb{}\n</style>\n\n<textarea>\nt\n\nu\n</textarea>\n\nend\n',
  'Before\n\n<div align="center">\n\n**bold inside div**\n\n</div>\n\nAfter div\n\n<details><summary>S</summary>\n\nhidden *md*\n\n</details>\n',
  '> quoted [ref]\n>\n> [ref]: http://q.example\n\nnext\n',
  'Intro [a][1] and [b][x\\]y].\n\nMore\n\n- list item\n\n  [1]: http://in-list.example\n\n[x\\]y]: http://escaped.example\n',
  'See [multi\nline][ref].\n\nText\n\n[multi\nline]: http://multi.example\n',
  // "]:" inside code must not disable splitting, nor break equivalence.
  'Slicing in Python:\n\n```python\nd = {k[0]: v for k, v in pairs}\nprint(xs[1:]: )\n```\n\nThen [link][r] text.\n\n```js\nconst o = { [key]: 1 };\n```\n\nEnd.\n',
  // Reference definition after an HTML block that wraps the rest.
  'Ref [x][1] here.\n\n<div>\n\ninside\n\n</div>\n\n[1]: http://after-div.example\n',
  // Definitions inside nested lists / quotes after list markers.
  'Use [a][n].\n\n- outer\n  - inner\n\n    [n]: http://nested.example\n\ntail\n',
  'Q [q][z]\n\n> - [z]: http://quoted-list.example\n\nend\n',
  'Para [p][dd]\n\nNext para\n\n[dd]:\n  http://next-line.example\n',
  Array.from(
    { length: 16 },
    (_, i) => `## Section ${i}\n\nSome **text** ${i} with [link](http://x/${i}).\n\n- a\n- b\n\n\`\`\`go\nfunc f${i}() {\n\n}\n\`\`\`\n`,
  ).join('\n'),
];

describe('splitBlocks', () => {
  // Renders every prefix twice (quadratic): give slow CI runners room.
  it.each(docs.map((d, i) => [i, d] as const))('every prefix of doc %i renders like the whole', { timeout: 60_000 }, (_i, d) => {
    for (let n = 1; n <= d.length; n++) {
      const p = d.slice(0, n);
      const { blocks, tail } = splitBlocks(p);
      expect(blocks.join('') + tail).toBe(p);
      const whole = norm(plain.parse(p) as string);
      const parts = norm(blocks.map((b) => plain.parse(b) as string).join('') + (tail ? (plain.parse(tail) as string) : ''));
      if (whole !== parts) expect.fail(`prefix ${n} differs: ${JSON.stringify(p.slice(-80))}\nW: ${whole.slice(-300)}\nP: ${parts.slice(-300)}`);
    }
  });

  it('still splits when "]:" only appears inside code', () => {
    const d = 'a\n\n```python\nd = {k[0]: v}\n```\n\nb\n\nc\n';
    expect(splitBlocks(d).blocks.length).toBeGreaterThan(1);
  });

  it('does not split when a reference definition exists', () => {
    expect(splitBlocks('a [x][1]\n\nb\n\n[1]: http://e.example\n').blocks).toEqual([]);
    expect(splitBlocks('a [x][1]\n\nb\n\n[1]: http://e.exa').blocks).toEqual([]);
    expect(splitBlocks('a [m\nl]\n\nb\n\n[m\nl]: http://e.example\n').blocks).toEqual([]);
  });

  it('is fast on long documents with "]:" in code', () => {
    const d = Array.from({ length: 200 }, (_, i) => `Para ${i}\n\n\`\`\`py\nx = a[${i}]: 1\n\`\`\`\n`).join('\n');
    const t = performance.now();
    for (let i = 0; i < 50; i++) splitBlocks(d);
    expect(performance.now() - t).toBeLessThan(2000);
    expect(splitBlocks(d).blocks.length).toBeGreaterThan(100);
  });
});
