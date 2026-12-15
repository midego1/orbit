import { afterAll, afterEach, beforeAll, expect, test } from 'bun:test'
import { readFileSync } from 'node:fs'
import { render } from '@testing-library/react'
import { ThemeProvider } from './theme'

// The inline script of index.html puts the appearance on <html> before the first paint (signed in or not). It cannot
// import lib/theme.tsx, so this test runs the script itself and checks it against what ThemeProvider does.
const html = readFileSync(new URL('../../index.html', import.meta.url), 'utf8')
const script = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].map((match) => match[1]).find((code) => code.includes('orbit:appearance-v2'))

function runIndexScript() {
  if (!script) throw new Error('index.html has no appearance script')
  new Function(script)()
}

const root = document.documentElement
const seen = () => ({
  dark: root.classList.contains('dark'),
  flat: root.hasAttribute('data-flat'),
  floating: root.hasAttribute('data-floating'),
  font: root.dataset.font,
  textSize: root.dataset.textSize,
})

let systemDark = false
const originalMatchMedia = window.matchMedia
beforeAll(() => {
  window.matchMedia = ((query: string) => ({
    matches: query.includes('dark') && systemDark,
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
  })) as unknown as typeof window.matchMedia
})
afterAll(() => {
  window.matchMedia = originalMatchMedia
})

function reset() {
  localStorage.clear()
  root.className = ''
  for (const name of ['data-flat', 'data-floating', 'data-font', 'data-text-size']) root.removeAttribute(name)
  systemDark = false
}

afterEach(reset)

test('a first visit gets System, Floating, Flat, Geist and the default text size, and saves no choice', () => {
  runIndexScript()
  expect(seen()).toEqual({ dark: false, flat: true, floating: true, font: 'geist', textSize: 'default' })
  systemDark = true
  root.className = ''
  runIndexScript()
  expect(root.classList.contains('dark')).toBe(true)
  expect(['theme', 'orbit:style', 'orbit:nav-style', 'orbit:font', 'orbit:text-size'].map((key) => localStorage.getItem(key))).toEqual([null, null, null, null, null])
})

test('the values older versions saved for everyone are dropped once, any other saved value stays', () => {
  localStorage.setItem('theme', 'dark')
  localStorage.setItem('orbit:style', '3d')
  localStorage.setItem('orbit:nav-style', 'default')
  localStorage.setItem('orbit:font', 'noto-sans')
  localStorage.setItem('orbit:text-size', 'default')
  runIndexScript()
  expect(seen()).toEqual({ dark: false, flat: true, floating: true, font: 'geist', textSize: 'default' })
  expect(localStorage.getItem('orbit:appearance-v2')).toBe('1')
  expect(localStorage.getItem('theme')).toBeNull()

  // after the migration a saved old default is a choice
  localStorage.setItem('theme', 'dark')
  localStorage.setItem('orbit:style', '3d')
  localStorage.setItem('orbit:font', 'inter')
  localStorage.setItem('orbit:text-size', 'large')
  root.className = ''
  runIndexScript()
  expect(seen()).toEqual({ dark: true, flat: false, floating: true, font: 'inter', textSize: 'large' })
})

test('the script and ThemeProvider put the same appearance on the page', () => {
  const cases: Record<string, string>[] = [
    {},
    { theme: 'light', 'orbit:font': 'literata' },
    { theme: 'dark', 'orbit:style': '3d', 'orbit:nav-style': 'default', 'orbit:text-size': 'extra-large' },
    { theme: 'system', 'orbit:style': 'flat', 'orbit:nav-style': 'floating', 'orbit:font': 'mono' },
  ]
  for (const dark of [false, true]) {
    for (const saved of cases) {
      reset()
      systemDark = dark
      localStorage.setItem('orbit:appearance-v2', '1')
      for (const [key, value] of Object.entries(saved)) localStorage.setItem(key, value)
      runIndexScript()
      const fromScript = seen()
      root.className = ''
      for (const name of ['data-flat', 'data-floating', 'data-font', 'data-text-size']) root.removeAttribute(name)
      const view = render(<ThemeProvider>{null}</ThemeProvider>)
      expect(seen()).toEqual(fromScript)
      view.unmount()
    }
  }
})
