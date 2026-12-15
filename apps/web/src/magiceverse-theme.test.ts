import { describe, expect, test } from 'bun:test'
import { readdirSync, readFileSync } from 'node:fs'

// The fork's colors (docs/MAGICEVERSE.md). These checks keep the promises of `magiceverse-theme.css`: it only
// re-declares tokens of index.css, it is the same palette on mobile, and the pairs listed below (and only those) are
// at least WCAG AA. A pair that the app draws and that is not listed here is not checked.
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

type Channels = [number, number, number]
const hex = (value: string) => [1, 3, 5].map((i) => Number.parseInt(value.slice(i, i + 2), 16)) as Channels
const toHex = (channels: Channels) => '#' + channels.map((c) => c.toString(16).padStart(2, '0')).join('')

/** `alpha` of `front` laid over `back` (hex colors), as hex. */
const over = (front: string, back: string, alpha: number) => {
  const [f, b] = [hex(front), hex(back)]
  return toHex(f.map((c, i) => Math.round(alpha * c + (1 - alpha) * b[i]!)) as Channels)
}

/** A token as a solid hex color: `rgb(… / a%)` is laid over the `under` token (a hex color). */
function solid(tokens: Map<string, string>, name: string, under = 'background'): string {
  const value = tokens.get(name)!
  if (value.startsWith('#')) return value
  const match = /^rgb\((\d+) (\d+) (\d+)(?: \/ (\d+)%)?\)$/.exec(value)
  if (!match) throw new Error(`Unsupported color ${value}`)
  return over(toHex([Number(match[1]), Number(match[2]), Number(match[3])]), tokens.get(under)!, Number(match[4] ?? 100) / 100)
}

function luminance(color: string): number {
  const [lr, lg, lb] = hex(color).map((channel) => {
    const c = channel / 255
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * lr! + 0.7152 * lg! + 0.0722 * lb!
}

function ratio(a: string, b: string): number {
  const [high, low] = [luminance(a), luminance(b)].sort((x, y) => y - x)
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

  test('the mobile tokens carry the same colors', () => {
    const generated = read('../../mobile/src/theme/tokens.gen.ts')
    const [lightPart, darkPart] = generated.split('export const dark')
    const camel = (name: string) => name.replace(/-(\w)/g, (_, char: string) => char.toUpperCase())
    for (const [part, tokens] of [[lightPart!, light], [darkPart!, dark]] as const) {
      for (const name of ['primary', 'primary-foreground', 'background', 'foreground', 'ring', 'sidebar', 'sidebar-popover', 'sidebar-accent']) {
        expect(part).toContain(`"${camel(name)}": "${tokens.get(name)}"`)
      }
    }
  })

  // Text on a surface: 4.5:1 (WCAG 1.4.3). [foreground token, background token]
  const text: [string, string][] = [
    ['foreground', 'background'],
    ['card-foreground', 'card'],
    ['popover-foreground', 'popover'],
    ['foreground', 'sidebar-popover'],
    ['muted-foreground', 'sidebar-popover'],
    ['primary-foreground', 'primary'],
    ['primary', 'background'],
    ['primary', 'card'],
    ['primary', 'popover'],
    ['primary', 'muted'],
    ['primary', 'accent'],
    ['muted-foreground', 'background'],
    ['muted-foreground', 'card'],
    ['muted-foreground', 'muted'],
    ['muted-foreground', 'accent'],
    ['secondary-foreground', 'secondary'],
    ['accent-foreground', 'accent'],
    ['sidebar-foreground', 'sidebar'],
    ['sidebar-nav', 'sidebar'],
    ['sidebar-nav-muted', 'sidebar'],
    ['sidebar-nav', 'sidebar-accent'],
    ['sidebar-nav-active', 'sidebar-accent'],
    ['sidebar-primary-foreground', 'sidebar-primary'],
    ['sidebar-primary', 'sidebar'],
  ]
  // The focus border (`border-ring`, solid) against the surface it sits on: 3:1 (WCAG 1.4.11). The 3px `ring-ring/50`
  // that components draw around it is not counted: it is under 3:1 alone and only adds to the border.
  const surfaces = ['background', 'card', 'popover', 'muted', 'accent', 'secondary']
  // The primary as a translucent fill under `text-primary` (chips, mentions, badges): [alpha %, surfaces]
  const tints: Record<string, [number, string[]][]> = {
    light: [[10, ['background', 'card', 'popover']], [12, ['background', 'card']], [15, ['background', 'card']]],
    dark: [[10, ['background', 'card', 'popover']], [20, ['background', 'card', 'popover']]],
  }

  for (const [mode, tokens] of [['light', light], ['dark', dark]] as const) {
    describe(mode, () => {
      test.each(text)('--%s on --%s is at least 4.5:1', (foreground, background) => {
        expect(ratio(solid(tokens, foreground, background), solid(tokens, background))).toBeGreaterThanOrEqual(4.5)
      })

      test.each(surfaces)('the focus border (--ring) on --%s is at least 3:1', (surface) => {
        expect(ratio(solid(tokens, 'ring'), solid(tokens, surface))).toBeGreaterThanOrEqual(3)
      })

      test('the focus border of the sidebar (--sidebar-ring) on --sidebar is at least 3:1', () => {
        expect(ratio(solid(tokens, 'sidebar-ring'), solid(tokens, 'sidebar'))).toBeGreaterThanOrEqual(3)
      })

      test('the button hover (--primary at 80%) keeps its text at 4.5:1', () => {
        for (const surface of ['background', 'card', 'popover']) {
          const hover = over(solid(tokens, 'primary'), solid(tokens, surface), 0.8)
          expect(ratio(solid(tokens, 'primary-foreground'), hover)).toBeGreaterThanOrEqual(4.5)
        }
      })

      test('text-primary on its own translucent fill is at least 4.5:1', () => {
        for (const [percent, surfaceNames] of tints[mode]!) {
          for (const surface of surfaceNames) {
            const fill = over(solid(tokens, 'primary'), solid(tokens, surface), percent / 100)
            expect(ratio(solid(tokens, 'primary'), fill)).toBeGreaterThanOrEqual(4.5)
          }
        }
      })

      test('the text of the bulk-selection bar (--foreground on --primary at 12% and 25% over a popover) is at least 4.5:1', () => {
        for (const percent of [12, 25]) {
          const fill = over(solid(tokens, 'primary'), solid(tokens, 'popover'), percent / 100)
          expect(ratio(solid(tokens, 'foreground'), fill)).toBeGreaterThanOrEqual(4.5)
        }
      })
    })
  }

  test('dark --primary-foreground is ink: no source puts it, or white, on a translucent or dark-mode primary', () => {
    const files: string[] = []
    const walk = (directory: string) => {
      for (const entry of readdirSync(new URL(directory, import.meta.url), { withFileTypes: true })) {
        if (entry.isDirectory()) walk(`${directory}${entry.name}/`)
        else if (/\.tsx?$/.test(entry.name) && !/\.test\.tsx?$/.test(entry.name)) files.push(`${directory}${entry.name}`)
      }
    }
    walk('./')
    const offenders: string[] = []
    for (const file of files) {
      for (const [, classes] of read(file).matchAll(/["'`]([^"'`\n]*(?:bg-primary)[^"'`\n]*)["'`]/g)) {
        const tokens = classes!.split(/\s+/)
        // a translucent fill (not a hover or pressed state, which the hover test above covers) with primary-foreground on it
        const translucent = tokens.some((token) => /^(dark:)?bg-primary\/\d+$/.test(token))
        const foreground = tokens.some((token) => /^(dark:)?text-primary-foreground$/.test(token))
        // white text on the primary in dark mode
        const darkWhite = tokens.some((token) => /^dark:[^ ]*bg-primary$/.test(token)) && tokens.some((token) => /^dark:[^ ]*text-white$/.test(token))
        if ((translucent && foreground) || darkWhite) offenders.push(`${file}: ${classes!.slice(0, 120)}`)
      }
    }
    expect(offenders).toEqual([])
  })
})
