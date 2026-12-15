import { expect, test } from 'bun:test'

import { DEFAULT_APPEARANCE, resolveAppearance } from './appearance-defaults'

const nothing = { scheme: null, style: null, font: null, textSize: null }

test('a device that has not chosen follows the system and gets Flat, Geist and the default text size', () => {
  expect(DEFAULT_APPEARANCE).toEqual({ scheme: null, style: 'flat', font: 'geist', textSize: 'default' })
  expect(resolveAppearance(nothing)).toEqual(DEFAULT_APPEARANCE)
})

test('every saved choice is kept, also one that equals an old default', () => {
  expect(resolveAppearance({ scheme: 'dark', style: '3d', font: 'noto-sans', textSize: 'large' })).toEqual({ scheme: 'dark', style: '3d', font: 'noto-sans', textSize: 'large' })
  expect(resolveAppearance({ scheme: 'light', style: 'flat', font: 'literata', textSize: 'small' })).toEqual({ scheme: 'light', style: 'flat', font: 'literata', textSize: 'small' })
})

test('a saved value that is not a choice falls back to the default', () => {
  expect(resolveAppearance({ scheme: 'system', style: 'raised', font: 'comic-sans', textSize: 'huge' })).toEqual(DEFAULT_APPEARANCE)
})
