import { useCallback, useEffect, useState, useSyncExternalStore } from 'react'
import { customThemeVariables, customThemeScheme, setCustomTheme, useCustomTheme } from '@/lib/customTheme'
import { APPEARANCE_KEYS, DEFAULT_APPEARANCE, FONTS, TEXT_SIZES, THEME_COLORS, ThemeContext, migrateLegacyAppearance, type Appearance, type Theme } from './themeContext'

/** The stored value when it is one of `values`, else `fallback`. */
function storedChoice<T extends string>(key: string, values: readonly T[], fallback: T): T {
  const value = localStorage.getItem(key)
  return values.find((choice) => choice === value) ?? fallback
}

// index.html reads the same keys before the first paint. A key is saved only when the person chooses that setting, so a
// setting they never touched follows DEFAULT_APPEARANCE, also after the default changes.
function storedAppearance(): Appearance {
  migrateLegacyAppearance()
  const theme = localStorage.getItem(APPEARANCE_KEYS.theme)
  const style = localStorage.getItem(APPEARANCE_KEYS.style)
  const navStyle = localStorage.getItem(APPEARANCE_KEYS.navStyle)
  return {
    theme: theme === 'light' || theme === 'dark' || theme === 'system' ? theme : DEFAULT_APPEARANCE.theme,
    style: style === 'flat' || style === '3d' ? style : DEFAULT_APPEARANCE.style,
    navStyle: navStyle === 'floating' || navStyle === 'default' ? navStyle : DEFAULT_APPEARANCE.navStyle,
    font: storedChoice(APPEARANCE_KEYS.font, FONTS, DEFAULT_APPEARANCE.font),
    textSize: storedChoice(APPEARANCE_KEYS.textSize, TEXT_SIZES, DEFAULT_APPEARANCE.textSize),
  }
}

const darkQuery = () => window.matchMedia('(prefers-color-scheme: dark)')

function subscribeSystemTheme(listener: () => void) {
  const query = darkQuery()
  query.addEventListener('change', listener)
  return () => query.removeEventListener('change', listener)
}

export function ThemeProvider({ children }: { children: React.ReactNode }) {
  const [appearance, setStored] = useState<Appearance>(storedAppearance)
  const systemTheme = useSyncExternalStore<Theme>(subscribeSystemTheme, () => (darkQuery().matches ? 'dark' : 'light'))
  // Account settings → Appearance → Custom replaces the chosen theme: its message colour decides dark or light.
  const customTheme = useCustomTheme()
  const theme = customTheme ? customThemeScheme(customTheme) : appearance.theme === 'system' ? systemTheme : appearance.theme

  useEffect(() => {
    const root = document.documentElement
    root.classList.toggle('dark', theme === 'dark')
    root.toggleAttribute('data-flat', appearance.style === 'flat')
    root.toggleAttribute('data-floating', appearance.navStyle === 'floating')
    root.dataset.font = appearance.font
    root.dataset.textSize = appearance.textSize
  }, [theme, appearance])

  useEffect(() => {
    // index.html has a theme-color per system scheme; with a chosen theme (or a custom one) the system no longer decides
    const followsSystem = appearance.theme === 'system' && !customTheme
    for (const meta of document.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]')) {
      const scheme: Theme = (meta.getAttribute('media') ?? '').includes('dark') ? 'dark' : 'light'
      meta.content = THEME_COLORS[followsSystem ? scheme : theme]
    }
  }, [theme, appearance.theme, customTheme])

  useEffect(() => {
    if (!customTheme) return
    const root = document.documentElement
    const variables = Object.entries(customThemeVariables(customTheme)) as [string, string][]
    for (const [name, value] of variables) root.style.setProperty(name, value)
    return () => {
      for (const [name] of variables) root.style.removeProperty(name)
    }
  }, [customTheme])

  const setAppearance = useCallback((change: Partial<Appearance>) => {
    // saved when chosen, not when applied: a visit alone must not turn a default into a choice
    for (const [name, value] of Object.entries(change) as [keyof Appearance, string][]) localStorage.setItem(APPEARANCE_KEYS[name], value)
    setStored((current) => ({ ...current, ...change }))
  }, [])

  const toggleTheme = useCallback(() => {
    setCustomTheme(null)
    setAppearance({ theme: theme === 'dark' ? 'light' : 'dark' })
  }, [theme, setAppearance])

  return <ThemeContext value={{ theme, appearance, setAppearance, toggleTheme }}>{children}</ThemeContext>
}
