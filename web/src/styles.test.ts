// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, test } from 'vitest';

// Read from disk: Vitest hands CSS imports, ?raw included, over empty.
const css = readFileSync(join(import.meta.dirname, 'styles.css'), 'utf8');

// tokens reads the custom properties a theme sees: :root, then its own block.
function tokens(theme: 'light' | 'dark'): Map<string, string> {
  const vars = new Map<string, string>();
  const bare = css.replace(/\/\*[\s\S]*?\*\//g, '');
  for (const [, selectors, body] of bare.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    const list = (selectors ?? '').split(',').map((s) => s.trim());
    if (!list.includes(':root') && !list.includes(`[data-theme='${theme}']`)) {
      continue;
    }
    for (const [, name, value] of (body ?? '').matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) {
      vars.set(name ?? '', (value ?? '').trim());
    }
  }
  return vars;
}

// luminance is the WCAG relative luminance of a #rrggbb color.
function luminance(hex: string): number {
  const m = /^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i.exec(hex);
  if (!m) {
    throw new Error(`not a #rrggbb color: ${hex}`);
  }
  const [r, g, b] = m.slice(1).map((h) => {
    const c = parseInt(h, 16) / 255;
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  }) as [number, number, number];
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x) as [number, number];
  return (hi + 0.05) / (lo + 0.05);
}

const text = [
  ['--fg', '--bg'],
  ['--fg', '--panel'],
  ['--fg', '--surface'],
  // The cluster of a silence.
  ['--fg', '--border'],
  ['--muted', '--bg'],
  ['--muted', '--panel'],
  ['--muted', '--surface'],
  ['--accent', '--panel'],
  // The outlined "firing".
  ['--fire', '--bg'],
  ['--fire', '--panel'],
  ['--primary-fg', '--primary-bg'],
  ['--header-fg', '--header-bg'],
  ['--log-fg', '--log-bg'],
  ['--log-muted', '--log-bg'],
  ...['crit', 'warn', 'info', 'ok', 'unknown'].map((s) => [`--${s}-fg`, `--${s}-bg`]),
];

// over lays a color, #rrggbb or rgb(r g b / a), over the #rrggbb below it.
function over(color: string, below: string): string {
  const m = /^rgb\((\d+) (\d+) (\d+) \/ ([\d.]+)\)$/.exec(color);
  if (!m) {
    return color;
  }
  const [r, g, b, a] = m.slice(1).map(Number) as [number, number, number, number];
  const hex = (c: number, i: number) => {
    const under = parseInt(below.slice(1 + 2 * i, 3 + 2 * i), 16);
    return Math.round(c * a + under * (1 - a))
      .toString(16)
      .padStart(2, '0');
  };
  return `#${hex(r, 0)}${hex(g, 1)}${hex(b, 2)}`;
}

// Graph lines need 3:1 against the panel they are drawn on.
const lines = ['--chart-1', '--chart-2', '--chart-3', '--chart-4', '--chart-5', '--fire'];

describe.each(['light', 'dark'] as const)('%s theme', (theme) => {
  const v = tokens(theme);
  const get = (name: string) => {
    const value = v.get(name);
    if (value === undefined) {
      throw new Error(`${theme} theme has no ${name}`);
    }
    return value;
  };

  test('takes the spec colors', () => {
    const want = {
      light: { '--bg': '#edf0f4', '--panel': '#ffffff', '--header-bg': '#1b2430' },
      dark: { '--bg': '#10161f', '--panel': '#161e29', '--header-bg': '#0a0f15' },
    }[theme];
    const same = { '--crit-bg': '#b3261e', '--warn-bg': '#f2b01e', '--info-bg': '#2b66c9', '--ok-bg': '#2c7a46' };
    for (const [name, value] of Object.entries({ ...want, ...same })) {
      expect(get(name), name).toBe(value);
    }
  });

  test.each(text)('%s on %s reads at 4.5:1', (fg, bg) => {
    expect(contrast(get(fg), get(bg))).toBeGreaterThanOrEqual(4.5);
  });

  // The edge of a box that scrolls sideways is shaded, not lit: a light
  // glow reads as a highlight on the dark panel.
  test('the shade of a scrolled edge is darker than the panel', () => {
    const shade = v.get('--scroll-shade') ?? '';
    const panel = v.get('--panel') ?? '';
    expect(luminance(over(shade, panel))).toBeLessThan(luminance(panel));
  });

  test.each(lines)('%s on --panel shows at 3:1', (line) => {
    expect(contrast(get(line), get('--panel'))).toBeGreaterThanOrEqual(3);
  });

  // Inside and outside of it: the login has its fields on the page.
  test.each(['--panel', '--bg'])('the edge of a field shows at 3:1 on %s', (bg) => {
    expect(contrast(get('--field'), get(bg))).toBeGreaterThanOrEqual(3);
  });
});

// The page with styles.css: jsdom applies its rules, custom properties too.
describe('styles.css on the page', () => {
  const style = document.createElement('style');
  style.textContent = css;
  document.head.append(style);
  // shown is the style of the element of html that selector picks, the
  // first one by default.
  const shown = (html: string, selector = ':scope > *') => {
    const box = document.createElement('div');
    box.innerHTML = html;
    document.body.append(box);
    return getComputedStyle(box.querySelector(selector) as Element);
  };

  // A bucket of settings.severity_order without its own color.
  test.each(['<span class="badge sev-page">page</span>', '<div class="tile-bar sev-page"></div>'])(
    '%s takes the unknown colors',
    (html) => {
      const s = shown(html);
      expect([s.backgroundColor, s.color]).toEqual(['rgb(107, 118, 132)', 'rgb(255, 255, 255)']);
    },
  );

  test('a known bucket keeps its own color', () => {
    expect(shown('<span class="badge sev-critical">critical</span>').backgroundColor).toBe('rgb(179, 38, 30)');
    expect(shown('<span class="badge sev-warning">warning</span>').color).toBe('rgb(42, 29, 0)');
  });

  // The focus ring of a button at the edge of a group stays in view.
  test('a feed group does not clip what it holds', () => {
    expect(shown('<ul class="groups"><li class="panel"></li></ul>', 'li').overflow).not.toBe('hidden');
  });

  // Each feed group and each firing list of the dashboard is a table of its
  // own: fixed column widths line the columns up from table to table.
  // jsdom does not apply media queries: the rule is read as text. Up to
  // 900 px the rows are cards.
  test('the tables share their column widths from 901 px', () => {
    const wide = css.slice(css.indexOf('@media (width > 900px)'));
    expect(wide).toMatch(/^@media \(width > 900px\) \{\s*\.firing,\s*\.groups table \{\s*table-layout: fixed;/);
    const block = wide.slice(0, wide.indexOf('\n}\n'));
    // The last column of both holds an icon.
    for (const table of ['.groups', '.firing']) {
      const widths = block.matchAll(new RegExp(`\\${table} thead th:nth-child\\((\\d)\\) \\{\\s*width: \\d+(?:%|px);`, 'g'));
      expect([...new Set([...widths].map((m) => m[1]))].sort(), table).toHaveLength(6);
    }
    expect(block).not.toMatch(/\.flat/);
  });

  // So do the two tables of the silences page, whatever their rows hold.
  test('the tables of the silences page share their column widths', () => {
    expect(shown('<table class="t silence-table"></table>').tableLayout).toBe('fixed');
    // All but the comment, which takes what is left.
    const widths = css.matchAll(/\.silence-table thead th:nth-child\((\d)\) \{\s*width: \d+(?:%|px);/g);
    expect([...new Set([...widths].map((m) => m[1]))]).toEqual(['1', '2', '4', '5', '6']);
  });

  // The page is a column: the retry of a failed load would fill its width.
  test('a button of the silences page is as wide as its text', () => {
    expect(shown('<div class="silences"><button>Retry</button></div>', 'button').alignSelf).toBe('flex-start');
  });

  // The chosen cluster of the silences page is filled as the primary button.
  test('the chosen cluster stands out', () => {
    const buttons = '<div class="clusters"><button aria-pressed="true">a <span class="muted">1</span></button></div>';
    expect(css).toMatch(/\.clusters button\[aria-pressed='true'\] \{[^}]*background: var\(--primary-bg\);/);
    expect(shown(buttons, 'button').color).toBe('rgb(255, 255, 255)');
    expect(shown(buttons, '.muted').color).toBe('rgb(255, 255, 255)');
  });

  // Read as text: jsdom has no layout. Whatever text stands above a chart, or
  // in place of one, the charts of two windows are level.
  test('two windows of charts side by side share their rows', () => {
    const at = css.indexOf('@media (width >= 900px)');
    const block = css.slice(at, css.indexOf('\n}\n', at));
    const both = /\.chart-windows > :not\(:only-child\),\s*\.chart-windows > :not\(:only-child\) > figure \{([^}]*)\}/;
    expect(both.exec(block)?.[1]).toMatch(
      // Stretched to its row, a short legend would have its lines pulled apart.
      /display: grid;\s*grid-template: subgrid \/ [^;]*;\s*align-items: start;/,
    );
    // Without these the charts of a window lie on top of one another.
    expect(block).toMatch(/\.chart-windows > :not\(:only-child\) \{\s*grid-row: 1 \/ span 7;/);
    expect(block).toMatch(/\.chart-windows > :not\(:only-child\) > figure \{\s*grid-row: span 2;/);
  });

  // A zoomed page can be 900.5 px wide: a block for wider screens starts
  // right above the width where the narrow one ends, not at the next whole
  // pixel, so no width gets neither.
  test('the blocks for wide screens leave no gap after the narrow ones', () => {
    const ends = [...css.matchAll(/@media \(max-width: (\d+)px\)/g)].map((m) => Number(m[1]));
    expect(ends).toContain(600);
    expect(ends).toContain(900);
    for (const end of ends) {
      expect(css).not.toContain(`(min-width: ${end + 1}px)`);
    }
    expect(css).toContain('@media (width > 600px) {');
    expect(css).toContain('@media (width > 900px) {');
  });

  // A part of an object (cluster, app, pod) wraps as a whole: it breaks
  // inside only when it is wider than the cell.
  test('a part of an object keeps to one line while it fits', () => {
    const part = shown('<td><span class="part">e2e-a-1</span></td>', '.part');
    expect([part.display, part.maxWidth, part.overflowWrap]).toEqual(['inline-block', '100%', 'anywhere']);
  });

  test('one rule hides text from the screen but not from screen readers', () => {
    expect(css.match(/clip-path: inset\(50%\)/g)).toHaveLength(1);
    expect(shown('<span class="sr-only">x</span>').position).toBe('absolute');
  });

  // The browser keeps such a box at its end, also when a late font or a
  // narrower window wraps its lines anew; a scroll from a script stays short.
  test('a log shows its end first', () => {
    const log = shown('<pre class="log">a\nb</pre>');
    expect([log.display, log.flexDirection, log.overflow]).toEqual(['flex', 'column-reverse', 'auto']);
  });

  // In a list of what fires every row does: the fill is for critical alone.
  test('firing is outlined, critical filled', () => {
    expect(shown('<span class="badge status-firing">firing</span>').backgroundColor).toBe('rgba(0, 0, 0, 0)');
    expect(shown('<span class="badge sev-critical">critical</span>').backgroundColor).toBe('rgb(179, 38, 30)');
  });

  // The header's light link color is for its dark background alone.
  test('a nav on a page keeps the link color', () => {
    expect(shown('<nav><a href="/alerts">Alerts</a></nav>', 'a').color).toBe(
      shown('<p><a href="/alerts">Alerts</a></p>', 'a').color,
    );
  });

  // The top menu is a 48 px bar of 15 px links, the current page white and
  // underlined; the buttons beside it 14 px.
  test('the top menu is large enough to tap', () => {
    const bar =
      '<header><nav><a href="/">Дашборд</a><a href="/alerts" aria-current="page">Алерты</a></nav><button>en</button></header>';
    const header = shown(bar);
    expect([header.minHeight, header.boxSizing]).toEqual(['48px', 'border-box']);
    const link = shown(bar, 'a');
    expect([link.fontSize, link.fontWeight, link.lineHeight, link.padding]).toEqual(['15px', '500', '24px', '8px 12px']);
    const current = shown(bar, 'a[aria-current]');
    expect([current.fontWeight, current.color, current.boxShadow]).toEqual([
      '600',
      'rgb(255, 255, 255)',
      'rgb(255, 255, 255) 0px -2px inset',
    ]);
    expect(shown(bar, 'button').fontSize).toBe('14px');
  });

  // The GitHub mark is 18 px: its padding makes it a 40 px target like the menu.
  test('the source link is large enough to tap', () => {
    const link = shown('<header><a class="source" href="/"><svg width="18" height="18"></svg></a></header>', 'a');
    expect(link.padding).toBe('11px');
  });

  // The short labels of the header buttons are for phones alone.
  test('a wide screen shows the long labels of the header buttons', () => {
    const button = '<header><button><span class="wide-only">English</span><span class="narrow-only">EN</span></button></header>';
    expect(shown(button, '.wide-only').display).not.toBe('none');
    expect(shown(button, '.narrow-only').display).toBe('none');
  });

  // A long unbroken address or cluster name wraps instead of being cut off.
  // Only the count badges of a tile drop the underline: the burst window
  // link, a count link in the text, stays underlined as the text links.
  test('a tile underlines its text links but not its count badges', () => {
    const tile = `<li class="panel tile"><div class="line"><a href="/" data-count="2">2</a></div>
      <div class="muted"><a href="/a/1">first</a> <a href="/" data-count="3">window</a></div></li>`;
    expect(shown(tile, '.line a').textDecoration).toBe('none');
    expect(shown(tile, '.muted a[data-count]').textDecoration).not.toBe('none');
  });

  // The whole tile leads to its alerts; its other links and its button, and
  // the reason, which one may want to copy, lie above that.
  test('the name of a tile covers it, under what else it holds', () => {
    const tile = `<li class="panel tile"><a class="name" href="/">prod-1</a><div class="line"><a href="/">2</a></div>
      <div class="text">timeout</div><button class="refresh"></button></li>`;
    expect(css).toMatch(/\.tile \.name::after \{[^}]*inset: 0/);
    expect(shown(tile, '.line a').zIndex).toBe('1');
    expect(shown(tile, '.text').zIndex).toBe('1');
    expect(shown(tile, '.refresh').zIndex).toBe('1');
  });

  test('a tile breaks long words', () => {
    expect(shown('<li class="panel tile"></li>').overflowWrap).toBe('anywhere');
  });

  // The light link and button text of the header needs a light focus ring.
  test('the header draws a white focus ring', () => {
    const rule = /(^|\n)header :focus-visible \{([^}]*)\}/.exec(css)?.[2] ?? '';
    expect(rule).toMatch(/outline: 2px solid #ffffff;/);
    expect(rule).toMatch(/outline-offset: 2px;/);
  });

  // The logs are dark in both themes: their lines take a token of their own.
  test('the log box takes its line color from a token', () => {
    const rule = /(^|\n)pre,\n\.loglines \{([^}]*)\}/.exec(css)?.[2] ?? '';
    expect(rule).toMatch(/--border: var\(--log-border\);/);
    expect(rule).not.toMatch(/#[0-9a-f]{3,8}\b/i);
  });

  // A box that scrolls sideways shades the edge it hides more behind: the
  // shades scroll with the box, the covers in the panel color with its
  // content. jsdom does not take a background of several layers: the rule
  // is read as text.
  test('a box that scrolls sideways shades its hidden edges', () => {
    const rule = /(^|\n)\.scroll \{([^}]*)\}/.exec(css)?.[2] ?? '';
    expect(rule).toMatch(/overflow-x: auto;/);
    const layers = /background:([^;]*);/.exec(rule)?.[1] ?? '';
    expect(layers.match(/var\(--panel\)[^,]*, transparent\)[^,]*\blocal\b/g)).toHaveLength(2);
    expect(layers.match(/\bscroll(,|$)/g)).toHaveLength(2);
    expect(layers.match(/var\(--scroll-shade\), transparent\)/g)).toHaveLength(2);
  });

  // narrow is the declarations of the rules of the blocks for screens up to
  // width (max-width) whose selector list holds selector, joined.
  const narrow = (selector: string, width = 600) => {
    const blocks = new RegExp(`@media \\(max-width: ${width}px\\) \\{([\\s\\S]*?)\\n\\}`, 'g');
    return [...css.replace(/\/\*[\s\S]*?\*\//g, '').matchAll(blocks)]
      .flatMap((m) => [...(m[1] ?? '').matchAll(/([^{}]+)\{([^{}]*)\}/g)])
      .filter(([, selectors]) => (selectors ?? '').split(',').some((x) => x.trim() === selector))
      .map(([, , body]) => body)
      .join('');
  };

  // On a phone a long message keeps its row one line high: the table
  // scrolls in its box, and no row is taller than what shows of it.
  test('a narrow screen keeps the message columns of the tables on one line', () => {
    expect(narrow('.t .msg')).toMatch(/white-space: nowrap;/);
  });

  // Up to 900 px each feed row is a card, as the dashboard's firing rows: no
  // cell out of sight to the right, no blank height under the row.
  test('a screen up to 900 px shows the rows of the tables as cards', () => {
    for (const table of ['.firing', '.groups table', '.silence-table']) {
      expect(narrow(table, 900), table).toMatch(/display: block;/);
    }
    // The name of a field stands before it, as the headers are gone.
    expect(narrow('.silence-table tr', 900)).toMatch(/display: grid;/);
    expect(narrow('.silence-table [data-label]::before', 900)).toMatch(/content: attr\(data-label\);/);
    expect(narrow('.groups tbody', 900)).toMatch(/display: block;/);
    expect(narrow('.groups tbody tr', 900)).toMatch(/display: flex;[\s\S]*flex-wrap: wrap;/);
    expect(narrow('.groups tbody td', 900)).toMatch(/display: block;/);
    expect(narrow('.groups .hint', 900)).toMatch(/flex-basis: 100%;[\s\S]*min-width: 0;/);
    expect(narrow('.groups table')).toBe('');
    // The headers of the firing tables and of the silences show from 901 px.
    expect(css).toMatch(
      /@media not all and \(max-width: 900px\) \{\s*\.firing thead,\s*\.silence-table thead \{\s*all: revert;/,
    );
  });
});

// The elements in a theme: the tokens of [data-theme] resolved.
describe.each(['light', 'dark'] as const)('styles.css in the %s theme', (theme) => {
  // The stylesheet is on the page already, from the describe above.
  const v = tokens(theme);
  const rgb = (name: string) => {
    const [r, g, b] = (/^#(..)(..)(..)$/.exec(v.get(name) ?? '') ?? []).slice(1).map((h) => parseInt(h, 16));
    return `rgb(${r}, ${g}, ${b})`;
  };
  const shown = (html: string, selector: string) => {
    const box = document.createElement('div');
    box.dataset.theme = theme;
    box.innerHTML = html;
    document.body.append(box);
    return getComputedStyle(box.querySelector(selector) as Element);
  };

  // A label reads name = value: the name and "=" muted sans, the value mono.
  test('a label sets its name apart from its value', () => {
    const li =
      '<ul class="labels"><li><span class="label-name">ns</span><span class="label-op">=</span><span class="label-value">shop</span></li></ul>';
    const name = shown(li, '.label-name');
    const op = shown(li, '.label-op');
    const value = shown(li, '.label-value');
    // jsdom drops the quotes of a font name.
    const font = (name: string) => v.get(name)?.replaceAll("'", '');
    expect([name.color, name.fontFamily, name.fontWeight]).toEqual([rgb('--muted'), font('--font'), '400']);
    expect(op.color).toBe(rgb('--muted'));
    expect(op.marginLeft).not.toBe('0px');
    expect([value.color, value.fontFamily]).toEqual([rgb('--fg'), font('--mono')]);
  });

  // The silence dialog is a panel: its title on a strip, the preview on the
  // secondary background.
  test('the silence dialog heads itself with a strip', () => {
    const d = '<dialog class="silence" open><h2>Silence</h2><section class="preview"></section></dialog>';
    const h2 = shown(d, 'h2');
    expect([h2.backgroundColor, h2.borderBottomColor, h2.fontSize, h2.fontWeight]).toEqual([
      rgb('--surface'),
      rgb('--border'),
      '15px',
      '600',
    ]);
    expect(shown(d, '.preview').backgroundColor).toBe(rgb('--surface'));
  });

  // The comment of a silence is a field like the others.
  test.each(['<input>', '<select></select>', '<dialog open><textarea></textarea></dialog>'])(
    '%s has the edge of a field',
    (html) => {
      expect(shown(html, 'input, select, textarea').borderTopColor).toBe(rgb('--field'));
    },
  );

  test('the names of the pods table wrap on a wide screen', () => {
    expect(css).toMatch(/@media \(width > 600px\) \{\s*\.card \.pods :is\(th, td\):not\(\.msg\) \{\s*white-space: normal;/);
  });

  // A pod of several container rows is a row group with one line under it.
  test('the pods table draws one line between pods', () => {
    const table =
      '<table class="t pods"><tbody><tr><th rowspan="2">a</th><td>1</td></tr><tr><td>2</td></tr></tbody>' +
      '<tbody><tr><th>b</th><td>1</td></tr></tbody></table>';
    expect(shown(table, 'tbody td').borderBottomStyle).toBe('none');
    expect(shown(table, 'tbody + tbody th').borderTopColor).toBe(rgb('--border'));
    expect(shown(table, 'tbody + tbody td').borderTopStyle).toBe('solid');
  });
});
