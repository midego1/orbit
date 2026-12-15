import { FONTS, type FontChoice, TEXT_SIZES, type TextSize } from './typography'

/** Settings → Appearance on the device. `scheme: null` follows the system. Navigation style is desktop-only, so it is not here. */
export interface AppearanceChoices {
  scheme: 'light' | 'dark' | null
  style: '3d' | 'flat'
  font: FontChoice
  textSize: TextSize
}

/** What a device that has not chosen gets, as on the web (`DEFAULT_APPEARANCE` in `apps/web/src/lib/themeContext.ts`). */
export const DEFAULT_APPEARANCE: AppearanceChoices = { scheme: null, style: 'flat', font: 'geist', textSize: 'default' }

/** The saved choices (`null` where nothing is saved), each falling back to its default. Every saved value is a choice. */
export function resolveAppearance(saved: { scheme: string | null; style: string | null; font: string | null; textSize: string | null }): AppearanceChoices {
  return {
    scheme: saved.scheme === 'light' || saved.scheme === 'dark' ? saved.scheme : DEFAULT_APPEARANCE.scheme,
    style: saved.style === '3d' || saved.style === 'flat' ? saved.style : DEFAULT_APPEARANCE.style,
    font: FONTS.find((choice) => choice === saved.font) ?? DEFAULT_APPEARANCE.font,
    textSize: TEXT_SIZES.find((choice) => choice === saved.textSize) ?? DEFAULT_APPEARANCE.textSize,
  }
}
