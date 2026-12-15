import { describe, expect, test } from 'bun:test'
import { readFileSync } from 'node:fs'

// The fork's colors (docs/MAGICEVERSE.md). These checks keep the promises of `magiceverse-theme.css`: it only
// re-declares tokens of index.css, it is the same palette on mobile, and the pairs the app draws stay readable (WCAG AA).
const read = (path: string) => readFileSync(new URL(path, import.meta.url), 'utf8')
const theme = read('./magiceverse-theme.css')
const base = read('./index.css')

function block(source: string, selector: string): Map<string, string> {
  const start = source.search(new RegExp(`^${selector.replace('.', '\\.')} \\{`, 'm'))
  expect(start).toBeGreaterThanOrEqual(0)
  const body = source.slice(source.indexOf('{', start) + 1, source.indexOf('\n}', start))
  return new Map([...body.matchAll(/--([\w-]+):\s*([^;]+);/g)].map(([, name, value]) => [name, value.trim()]))
}

const light = block(theme, ':root')
const dark = block(theme, '.dark')

const hex = (value: string) => [1, 3, 5].map((i) => Number.parseInt(value.slice(i, i + 2), 16)) as [number, number, number]

/** A token's color as hex channels; `rgb(… / a%)` is laid over `under`, a hex color. */
function rgb(value: string, under: string): [number, number, number] {
  if (value.startsWith('#')) return hex(value)
  const match = /^rgb\((\d+) (\d+) (\d+)(?: \/ (\d+)%)?\)$/.exec(value)
  if (!match) throw new Error(`Unsupported color ${value}`)
  const alpha = Number(match[4] ?? 100) / 100
  const behind = hex(under)
  return [1, 2, 3].map((i) => Math.round(alpha * Number(match[i]) + (1 - alpha) * behind[i - 1]!)) as [number, number, number]
}

function luminance([r, g, b]: [number, number, number]): number {
  const [lr, lg, lb] = [r, g, b].map((channel) => {
    const c = channel / 255
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * lr! + 0.7152 * lg! + 0.0722 * lb!
}

function contrast(tokens: Map<string, string>, foreground: string, background: string): number {
  const back = rgb(tokens.get(background)!, '#000000')
  const fore = rgb(tokens.get(foreground)!, '#' + back.map((c) => c.toString(16).padStart(2, '0')).join(''))
  const [high, low] = [luminance(fore), luminance(back)].sort((a, b) => b - a)
  return (high! + 0.05) / (low! + 0.05)
}

describe('magiceverse theme', () => {
  test('light and dark declare the same tokens, and only tokens that index.css has', () => {
    const baseTokens = new Set([...block(base, ':root').keys(), ...block(base, '.dark').keys()])
    for (const name of [...light.keys(), ...dark.keys()]) expect(baseTokens.has(name)).toBe(true)
    const onlyOne = [...light.keys()].filter((name) => !dark.has(name)).concat([...dark.keys()].filter((name) => !light.has(name)))
    // the sidebar tint and wash are dark-only in index.css; the other tokens are declared for both modes
    expect(onlyOne.filter((name) => !/^sidebar-(tint|tint-foreground|wash)$/.test(name))).toEqual([])
  })

  test('is imported after index.css', () => {
    const main = read('./main.tsx')
    expect(main.indexOf("import './index.css'")).toBeGreaterThanOrEqual(0)
    expect(main.indexOf("import './magiceverse-theme.css'")).toBeGreaterThan(main.indexOf("import './index.css'"))
  })

  test('the mobile tokens carry the same primary, background and foreground', () => {
    const generated = read('../../mobile/src/theme/tokens.gen.ts')
    const [lightPart, darkPart] = generated.split('export const dark')
    for (const [part, tokens] of [[lightPart!, light], [darkPart!, dark]] as const) {
      for (const [name, key] of [['primary', 'primary'], ['background', 'background'], ['foreground', 'foreground'], ['primary-foreground', 'primaryForeground']] as const) {
        expect(part).toContain(`"${key}": "${tokens.get(name)}"`)
      }
    }
  })

  const pairs: [string, string, number][] = [
    ['foreground', 'background', 4.5],
    ['card-foreground', 'card', 4.5],
    ['popover-foreground', 'popover', 4.5],
    ['primary-foreground', 'primary', 4.5],
    ['primary', 'background', 4.5],
    ['primary', 'card', 4.5],
    ['primary', 'muted', 4.5],
    ['primary', 'accent', 4.5],
    ['muted-foreground', 'background', 4.5],
    ['muted-foreground', 'muted', 4.5],
    ['muted-foreground', 'accent', 4.5],
    ['secondary-foreground', 'secondary', 4.5],
    ['accent-foreground', 'accent', 4.5],
    ['sidebar-foreground', 'sidebar', 4.5],
    ['sidebar-nav', 'sidebar', 4.5],
    ['sidebar-nav-muted', 'sidebar', 4.5],
    ['sidebar-nav', 'sidebar-accent', 4.5],
    ['sidebar-nav-active', 'sidebar-accent', 4.5],
    ['sidebar-primary-foreground', 'sidebar-primary', 4.5],
    // focus rings: 3:1 against the surface they sit on (WCAG 1.4.11)
    ['ring', 'background', 3],
    ['ring', 'card', 3],
    ['sidebar-ring', 'sidebar', 3],
  ]
  for (const [mode, tokens] of [['light', light], ['dark', dark]] as const) {
    test.each(pairs)(`${mode}: --%s on --%s is at least %p:1`, (foreground, background, minimum) => {
      expect(contrast(tokens, foreground, background)).toBeGreaterThanOrEqual(minimum)
    })
  }

  test('the primary on its own 10% tint stays readable', () => {
    for (const tokens of [light, dark]) {
      const back = rgb(tokens.get('background')!, '#000000')
      const primary = rgb(tokens.get('primary')!, '#000000')
      const tint = back.map((c, i) => Math.round(0.1 * primary[i]! + 0.9 * c)) as [number, number, number]
      const [high, low] = [luminance(primary), luminance(tint)].sort((a, b) => b - a)
      expect((high! + 0.05) / (low! + 0.05)).toBeGreaterThanOrEqual(4.5)
    }
  })
})
