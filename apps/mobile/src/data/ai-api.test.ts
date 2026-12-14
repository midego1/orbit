import { expect, test } from 'bun:test'
import { ApiProblem } from '@orbit/api/problem'

import { aiFailure, type AssistantSettings, chatModelsToSave, formatCost, keyLine, MAX_DAILY_TOKEN_CAP, parseDailyCap, providerTexts, settingsChange, testResult } from './ai-api'

const usage = { total: { requests: 0, input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0 }, estimated_cost_usd: 0, unpriced_requests: 0 }
const settings = (fields: Partial<AssistantSettings> = {}): AssistantSettings => ({
  provider: 'anthropic',
  model: 'claude-sonnet-5-5',
  models: ['claude-sonnet-5-5', 'claude-opus-5-5', 'claude-haiku-5-5'],
  allowed_models: ['claude-sonnet-5-5'],
  key: { set: false, last4: null, source: null },
  app_key: true,
  gateway: false,
  usage: { today: usage, last_30_days: usage } as AssistantSettings['usage'],
  daily_token_cap: 2_000_000,
  max_daily_token_cap: 2_000_000,
  tokens_today: 0,
  ...fields,
})

test('the daily limit is a whole number up to the maximum, which a typed key lifts', () => {
  expect(parseDailyCap('1,500,000', settings(), false)).toEqual({ cap: 1_500_000 })
  expect(parseDailyCap('500 000', settings(), false)).toEqual({ cap: 500_000 })
  for (const bad of ['', '0', '-5', '1.5x', 'many']) expect('error' in parseDailyCap(bad, settings(), false)).toBe(true)
  expect('error' in parseDailyCap('3000000', settings(), false)).toBe(true)
  expect(parseDailyCap('3000000', settings(), true)).toEqual({ cap: 3_000_000 })
  expect('error' in parseDailyCap(String(MAX_DAILY_TOKEN_CAP + 1), settings(), true)).toBe(true)
})

test('a save sends the limit only when it changed, and the key only when one was typed', () => {
  expect(settingsChange(settings(), 'claude-opus-5-5', 2_000_000, '')).toEqual({ model: 'claude-opus-5-5' })
  expect(settingsChange(settings(), 'claude-sonnet-5-5', 100, 'sk-ant-x')).toEqual({ model: 'claude-sonnet-5-5', dailyTokenCap: 100, apiKey: 'sk-ant-x' })
})

test('a save sends the models members may pick per chat, without the workspace model or repeats', () => {
  expect(chatModelsToSave(['claude-sonnet-5-5', 'claude-opus-5-5', 'claude-opus-5-5'], 'claude-sonnet-5-5')).toEqual(['claude-opus-5-5'])
  expect(chatModelsToSave(['claude-opus-5-5'], 'claude-opus-5-5')).toEqual([])
  expect(settingsChange(settings(), 'claude-sonnet-5-5', 2_000_000, '', ['claude-haiku-5-5'])).toEqual({ model: 'claude-sonnet-5-5', allowedModels: ['claude-haiku-5-5'] })
  // an emptied list is sent, so the server clears it
  expect(settingsChange(settings(), 'claude-sonnet-5-5', 2_000_000, '', [])).toEqual({ model: 'claude-sonnet-5-5', allowedModels: [] })
})

test('the key line says which key Ask AI uses', () => {
  expect(keyLine(settings({ key: { set: true, last4: 'wxyz', source: 'workspace' } }))).toBe('A key ending in …wxyz is set.')
  expect(keyLine(settings({ key: { set: true, last4: null, source: 'server' } }))).toContain('ORBIT_AI_ANTHROPIC_KEY')
  expect(keyLine(settings())).toBe('No key is set: Ask AI does not work in this workspace yet.')
})

test('a key test names the picked model when the key cannot use it', () => {
  expect(testResult({ ok: true, available: ['claude-sonnet-5-5'] }, 'claude-sonnet-5-5')).toBe('The key works.')
  expect(testResult({ ok: true, available: ['claude-haiku-5-5'] }, 'claude-opus-5-5')).toContain('cannot use Claude Opus 5.5')
  expect(testResult({ ok: false, error: 'The key was refused.' }, 'claude-sonnet-5-5')).toBe('The key was refused.')
})

test('a client error shows its own text, anything else the fallback', () => {
  expect(aiFailure(new ApiProblem({ status: 422, code: 'invalid', title: 'Invalid', detail: 'The limit is too high.', instance: '', request_id: '' }), 'x')).toBe('The limit is too high.')
  expect(aiFailure(new ApiProblem({ status: 503, code: 'unavailable', title: 'Unavailable', detail: 'Down.', instance: '', request_id: '' }), 'x')).toBe('x')
  expect(aiFailure(new Error('boom'), 'x')).toBe('x')
  expect(formatCost(0)).toBe('$0.00')
  expect(formatCost(0.004)).toBe('< $0.01')
  expect(formatCost(1.234)).toBe('$1.23')
})

test('behind a gateway the texts ask for the gateway key and call the costs estimates', () => {
  const direct = providerTexts(settings())
  expect(direct.keyPlaceholder).toBe('sk-ant-…')
  expect(direct.gatewayNote).toBeNull()
  const gateway = providerTexts(settings({ gateway: true }))
  expect(gateway.keyPlaceholder).toBe('sk-…')
  expect(gateway.provider).toContain('gateway')
  expect(gateway.costLabel).toBe('Cost (estimate)')
  expect(gateway.gatewayNote).toContain('only estimates')
})
