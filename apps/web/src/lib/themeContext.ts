import { createContext, useContext } from 'react'

export type Theme = 'dark' | 'light'

/** Account settings → Appearance → Font. `geist` is the default; `system` is the operating system's UI font. */
export const FONTS = ['noto-sans', 'geist', 'inter', 'ibm-plex-sans', 'system', 'literata', 'mono'] as const

/** Account settings → Appearance → Text size, smallest first. */
export const TEXT_SIZES = ['small', 'compact', 'default', 'large', 'extra-large'] as const

/** The Account settings → Appearance choices, saved in this browser. */
export interface Appearance {
  /** `system` follows the operating system. */
  theme: Theme | 'system'
  /** `3d` buttons and sidebar icons rest on a raised edge; `flat` has none. */
  style: '3d' | 'flat'
  /** `floating` frames the sidebar and the content as panels on a dotted backdrop (desktop only). */
  navStyle: 'default' | 'floating'
  /** The typeface of the whole interface (`[data-font]` on `<html>`). */
  font: (typeof FONTS)[number]
  /** The root font size: every rem size, text and spacing, follows it (`[data-text-size]` on `<html>`). */
  textSize: (typeof TEXT_SIZES)[number]
}

/** What a browser that has not chosen gets (`index.html` applies the same before the first paint, signed in or not). */
export const DEFAULT_APPEARANCE: Appearance = { theme: 'system', style: 'flat', navStyle: 'floating', font: 'geist', textSize: 'default' }

/** The localStorage key of each choice. A key is there only when the person chose that setting (see `lib/theme.tsx`). */
export const APPEARANCE_KEYS = {
  theme: 'theme',
  style: 'orbit:style',
  navStyle: 'orbit:nav-style',
  font: 'orbit:font',
  textSize: 'orbit:text-size',
} as const satisfies Record<keyof Appearance, string>

/** The browser bar colour per scheme: the page background in light, the dark backdrop of the first-load loader in dark (`index.html`). */
export const THEME_COLORS: Record<Theme, string> = { light: '#ffffff', dark: '#160c0f' }

/** What the first versions saved for everyone, chosen or not: `dark`, `3d`, default navigation, Noto Sans. */
const LEGACY_DEFAULTS: Appearance = { theme: 'dark', style: '3d', navStyle: 'default', font: 'noto-sans', textSize: 'default' }
const MIGRATED_KEY = 'orbit:appearance-v2'

/**
 * Older versions saved all five choices on every visit, so a saved old default cannot tell "chose it" from "never
 * chose". Once per browser, drop the values that equal the old defaults: those people get the new defaults, and any
 * other saved value stays. `index.html` runs the same steps before the first paint; keep them in step.
 */
export function migrateLegacyAppearance(storage: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'> = localStorage) {
  if (storage.getItem(MIGRATED_KEY)) return
  for (const name of Object.keys(APPEARANCE_KEYS) as (keyof Appearance)[]) {
    if (storage.getItem(APPEARANCE_KEYS[name]) === LEGACY_DEFAULTS[name]) storage.removeItem(APPEARANCE_KEYS[name])
  }
  storage.setItem(MIGRATED_KEY, '1')
}

export const ThemeContext = createContext<{
  /** The theme on screen: the chosen one, or the system's. */
  theme: Theme
  appearance: Appearance
  setAppearance: (change: Partial<Appearance>) => void
  toggleTheme: () => void
}>({
  theme: 'dark',
  appearance: DEFAULT_APPEARANCE,
  setAppearance: () => {},
  toggleTheme: () => {},
})

export function useTheme() {
  return useContext(ThemeContext)
}
