import { afterEach, expect, test } from 'bun:test'
import { act, fireEvent, render } from '@testing-library/react'
import { DEFAULT_APP_LOOKS, setAppLook, setCustomTheme, setOpenPage } from '@/lib/customTheme'
import { ThemeProvider } from './theme'
import { useTheme } from './themeContext'

function Controls() {
  const { theme, appearance, setAppearance } = useTheme()
  return (
    <>
      <output data-testid="theme">{theme}</output>
      <output data-testid="appearance">{JSON.stringify(appearance)}</output>
      <button type="button" onClick={() => setAppearance({ theme: 'light', style: '3d', navStyle: 'default', font: 'literata', textSize: 'large' })}>change</button>
      <button type="button" onClick={() => setAppearance({ theme: 'system', style: 'flat', font: 'geist' })}>pick defaults</button>
    </>
  )
}

afterEach(() => {
  localStorage.clear()
  document.documentElement.className = ''
  document.documentElement.removeAttribute('style')
  document.documentElement.removeAttribute('data-flat')
  document.documentElement.removeAttribute('data-floating')
  document.documentElement.removeAttribute('data-font')
  document.documentElement.removeAttribute('data-text-size')
  setCustomTheme(null)
  setOpenPage(null)
})

test('a browser that has not chosen gets System, Floating, Flat, Geist and the default text size, and saves nothing', () => {
  const view = render(<ThemeProvider><Controls /></ThemeProvider>)
  expect(view.getByTestId('appearance').textContent).toBe('{"theme":"system","style":"flat","navStyle":"floating","font":"geist","textSize":"default"}')
  expect(document.documentElement.hasAttribute('data-flat')).toBe(true)
  expect(document.documentElement.hasAttribute('data-floating')).toBe(true)
  expect(document.documentElement.dataset.font).toBe('geist')
  expect(document.documentElement.dataset.textSize).toBe('default')
  // a visit alone is not a choice: the stored values stay empty, so a later change of the default reaches this browser
  expect(['theme', 'orbit:style', 'orbit:nav-style', 'orbit:font', 'orbit:text-size'].map((key) => localStorage.getItem(key))).toEqual([null, null, null, null, null])
})

test('a choice is saved and applied to the page', () => {
  const view = render(<ThemeProvider><Controls /></ThemeProvider>)

  fireEvent.click(view.getByRole('button', { name: 'change' }))

  expect(view.getByTestId('theme').textContent).toBe('light')
  expect(document.documentElement.classList.contains('dark')).toBe(false)
  expect(document.documentElement.hasAttribute('data-flat')).toBe(false)
  expect(document.documentElement.hasAttribute('data-floating')).toBe(false)
  expect(document.documentElement.dataset.font).toBe('literata')
  expect([localStorage.getItem('theme'), localStorage.getItem('orbit:style'), localStorage.getItem('orbit:nav-style')]).toEqual(['light', '3d', 'default'])
  expect([localStorage.getItem('orbit:font'), localStorage.getItem('orbit:text-size')]).toEqual(['literata', 'large'])
})

test('a choice that equals a default stays saved, so it survives a change of the default', () => {
  const view = render(<ThemeProvider><Controls /></ThemeProvider>)
  fireEvent.click(view.getByRole('button', { name: 'pick defaults' }))
  expect([localStorage.getItem('theme'), localStorage.getItem('orbit:style'), localStorage.getItem('orbit:font')]).toEqual(['system', 'flat', 'geist'])
})

test('the choices of the older versions are kept, except the values they saved for everyone', () => {
  // an old browser saved all five values on every visit: dark, 3D, default navigation, Noto Sans, default size
  localStorage.setItem('theme', 'dark')
  localStorage.setItem('orbit:style', '3d')
  localStorage.setItem('orbit:nav-style', 'default')
  localStorage.setItem('orbit:font', 'noto-sans')
  localStorage.setItem('orbit:text-size', 'default')
  const untouched = render(<ThemeProvider><Controls /></ThemeProvider>)
  expect(untouched.getByTestId('appearance').textContent).toBe('{"theme":"system","style":"flat","navStyle":"floating","font":"geist","textSize":"default"}')
  untouched.unmount()

  // a choice other than the old default is a choice: it stays, and the migration runs only once
  localStorage.clear()
  localStorage.setItem('theme', 'light')
  localStorage.setItem('orbit:font', 'inter')
  localStorage.setItem('orbit:text-size', 'large')
  const chosen = render(<ThemeProvider><Controls /></ThemeProvider>)
  expect(JSON.parse(chosen.getByTestId('appearance').textContent ?? '')).toEqual({ theme: 'light', style: 'flat', navStyle: 'floating', font: 'inter', textSize: 'large' })
  chosen.unmount()

  // once migrated, a saved old default is a choice: 3D picked now stays 3D
  localStorage.setItem('theme', 'dark')
  localStorage.setItem('orbit:style', '3d')
  const afterwards = render(<ThemeProvider><Controls /></ThemeProvider>)
  expect(JSON.parse(afterwards.getByTestId('appearance').textContent ?? '')).toMatchObject({ theme: 'dark', style: '3d' })
})

test('a stored font and text size are read back, and unknown ones fall back to the defaults', () => {
  localStorage.setItem('orbit:font', 'inter')
  localStorage.setItem('orbit:text-size', 'compact')
  const view = render(<ThemeProvider><Controls /></ThemeProvider>)
  expect(JSON.parse(view.getByTestId('appearance').textContent ?? '')).toMatchObject({ font: 'inter', textSize: 'compact' })
  view.unmount()

  localStorage.setItem('orbit:font', 'comic-sans')
  localStorage.setItem('orbit:text-size', 'huge')
  const fallback = render(<ThemeProvider><Controls /></ThemeProvider>)
  expect(JSON.parse(fallback.getByTestId('appearance').textContent ?? '')).toMatchObject({ font: 'geist', textSize: 'default' })
  expect(document.documentElement.dataset.font).toBe('geist')
})

test('the system theme follows the operating system', () => {
  const listeners = new Set<() => void>()
  let dark = true
  const original = window.matchMedia
  window.matchMedia = (() => ({
    get matches() { return dark },
    addEventListener: (_: string, listener: () => void) => listeners.add(listener),
    removeEventListener: (_: string, listener: () => void) => listeners.delete(listener),
  })) as unknown as typeof window.matchMedia
  try {
    localStorage.setItem('theme', 'system')
    const view = render(<ThemeProvider><Controls /></ThemeProvider>)
    expect(view.getByTestId('theme').textContent).toBe('dark')

    dark = false
    act(() => listeners.forEach((listener) => listener()))

    expect(view.getByTestId('theme').textContent).toBe('light')
    expect(document.documentElement.classList.contains('dark')).toBe(false)
    expect(localStorage.getItem('theme')).toBe('system')
  } finally {
    window.matchMedia = original
  }
})

test('a custom theme replaces the chosen theme on every page, and turning it off restores the theme', () => {
  const root = document.documentElement
  // Dark chosen after the one-time migration of the older saved values
  localStorage.setItem('orbit:appearance-v2', '1')
  localStorage.setItem('theme', 'dark')
  const view = render(<ThemeProvider><Controls /></ThemeProvider>)

  act(() => setCustomTheme({ sidebar: '#ebe6da', selected: '#d9d1bf', accent: '#c2410c', chat: '#f7f4ec' }))
  expect(view.getByTestId('theme').textContent).toBe('light')
  expect(root.classList.contains('dark')).toBe(false)
  expect(root.style.getPropertyValue('--background')).toBe('#f7f4ec')

  act(() => setCustomTheme(null))
  expect(view.getByTestId('theme').textContent).toBe('dark')
  expect(root.classList.contains('dark')).toBe(true)
  expect(root.style.getPropertyValue('--background')).toBe('')
})

test('per app colours docs, chat and tasks each in their own way, and other pages keep the chosen theme', () => {
  const root = document.documentElement
  localStorage.setItem('theme', 'light')
  const view = render(<ThemeProvider><Controls /></ThemeProvider>)
  act(() => setCustomTheme({ apps: DEFAULT_APP_LOOKS }))

  const page = (pathname: string) => {
    act(() => setOpenPage(pathname))
    return [view.getByTestId('theme').textContent, root.style.getPropertyValue('--background')]
  }
  expect(page('/tasks/ORB-1')).toEqual(['dark', '#16171a'])
  expect(page('/views/abc')).toEqual(['dark', '#16171a'])
  expect(page('/docs/page-1')).toEqual(['light', '#ffffff'])
  expect(page('/chat/general')).toEqual(['light', '#ffffff'])
  expect(page('/profile/appearance')).toEqual(['light', ''])
  expect(page('/tasks-trash')).toEqual(['light', ''])
})

test('each part of the app can take other colours, or the chosen theme, and the mix is saved', () => {
  localStorage.setItem('theme', 'light')
  const view = render(<ThemeProvider><Controls /></ThemeProvider>)
  act(() => setAppLook('docs', { sidebar: '#0e0f11', selected: '#24252a', accent: '#5e6ad2', chat: '#16171a' }))
  act(() => setAppLook('chat', null))

  expect(JSON.parse(localStorage.getItem('orbit:chat:theme')!.slice('apps:'.length))).toEqual({
    docs: '#0e0f11,#24252a,#5e6ad2,#16171a',
    chat: null,
    tasks: '#0e0f11,#24252a,#5e6ad2,#16171a',
    mail: '#f6f8fc,#d3e3fd,#0b57d0,#ffffff',
  })
  act(() => setOpenPage('/docs'))
  expect([view.getByTestId('theme').textContent, document.documentElement.style.getPropertyValue('--background')]).toEqual(['dark', '#16171a'])
  act(() => setOpenPage('/chat'))
  expect([view.getByTestId('theme').textContent, document.documentElement.style.getPropertyValue('--background')]).toEqual(['light', ''])
})

test('the browser bar follows the system scheme, and a chosen theme sets both colours', () => {
  document.head.insertAdjacentHTML('beforeend', '<meta name="theme-color" content="#000" media="(prefers-color-scheme: light)"><meta name="theme-color" content="#000" media="(prefers-color-scheme: dark)">')
  try {
    const colors = () => [...document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]')].map((meta) => meta.content)
    const view = render(<ThemeProvider><Controls /></ThemeProvider>)
    expect(colors()).toEqual(['#ffffff', '#160c0f'])

    fireEvent.click(view.getByRole('button', { name: 'change' }))
    expect(colors()).toEqual(['#ffffff', '#ffffff'])
  } finally {
    document.head.querySelectorAll('meta[name="theme-color"]').forEach((meta) => meta.remove())
  }
})
