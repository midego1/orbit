/** The workspace's Ask AI settings (the web's Settings → AI) over the generated SDK, with the web's labels and checks. No React. */
import { deleteAssistantKey, getAssistantSettings, testAssistantKey, updateAssistantSettings } from '@orbit/api/generated/sdk.gen'
import type { AssistantKeyTest, AssistantSettings, AssistantUsage } from '@orbit/api/generated/types.gen'
import { ApiProblem } from '@orbit/api/problem'

import type { OrbitClient } from './orbit'

export type { AssistantKeyTest, AssistantSettings, AssistantUsage }

export const aiKeys = {
  settings: (workspaceId: string) => ['assistant', workspaceId, 'settings'] as const,
}

export async function aiSettings(client: OrbitClient, workspaceId: string): Promise<AssistantSettings> {
  return (await getAssistantSettings({ client, path: { workspace_id: workspaceId }, throwOnError: true })).data
}

export type AiSettingsChange = { model: string; apiKey?: string; dailyTokenCap?: number; allowedModels?: string[] }

export async function saveAiSettings(client: OrbitClient, workspaceId: string, change: AiSettingsChange): Promise<AssistantSettings> {
  const body = { model: change.model, api_key: change.apiKey ?? null, daily_token_cap: change.dailyTokenCap ?? null, allowed_models: change.allowedModels ?? null }
  return (await updateAssistantSettings({ client, path: { workspace_id: workspaceId }, body, throwOnError: true })).data
}

export async function removeAiKey(client: OrbitClient, workspaceId: string): Promise<AssistantSettings> {
  return (await deleteAssistantKey({ client, path: { workspace_id: workspaceId }, throwOnError: true })).data
}

/** Tests the typed key, or the stored one without it. */
export async function testAiKey(client: OrbitClient, workspaceId: string, apiKey?: string): Promise<AssistantKeyTest> {
  return (await testAssistantKey({ client, path: { workspace_id: workspaceId }, body: apiKey ? { api_key: apiKey } : {}, throwOnError: true })).data
}

export const MODEL_LABELS: Record<string, string> = {
  'claude-sonnet-5-5': 'Claude Sonnet 5.5 (recommended)',
  'claude-opus-5-5': 'Claude Opus 5.5 (most capable, about twice the price)',
  'claude-haiku-5-5': 'Claude Haiku 5.5 (fastest and cheapest)',
}

/** The short name of a model ("Sonnet 5.5"), as the web's chat model menu shows it. */
export const MODEL_NAMES: Record<string, string> = {
  'claude-sonnet-5-5': 'Sonnet 5.5',
  'claude-opus-5-5': 'Opus 5.5',
  'claude-haiku-5-5': 'Haiku 5.5',
}

export const modelName = (model: string) => MODEL_NAMES[model] ?? model

/** The models members may pick per chat besides the workspace's model (always allowed), each once. */
export function chatModelsToSave(models: string[], workspaceModel: string): string[] {
  return models.filter((model, index) => model !== workspaceModel && models.indexOf(model) === index)
}

export const modelOptions = (settings: AssistantSettings) => settings.models.map((value) => ({ value, label: MODEL_LABELS[value] ?? value }))

/** The server's absolute limit (MaxDailyTokenCap in server/internal/assistant/settings.go). */
export const MAX_DAILY_TOKEN_CAP = 1_000_000_000

/** The web's `assistantProblem`: the server's text for the errors it explains (a bad key, a limit too high), else fallback. */
export function aiFailure(error: unknown, fallback: string): string {
  return error instanceof ApiProblem && error.status < 500 && error.detail ? error.detail : fallback
}

const numberFormat = new Intl.NumberFormat('en-US')
export const formatCount = (value: number) => numberFormat.format(value)

/**
 * The daily limit as typed (spaces, commas, dots and underscores between digits are ignored), or why it is refused.
 * A typed key lifts the server key's maximum; the server checks the limit again.
 */
export function parseDailyCap(text: string, settings: AssistantSettings, keyTyped: boolean): { cap: number } | { error: string } {
  const cap = Number(text.replace(/[\s,._]/g, ''))
  const highest = keyTyped ? MAX_DAILY_TOKEN_CAP : settings.max_daily_token_cap
  if (text.trim() === '' || !Number.isInteger(cap) || cap < 1 || cap > highest) {
    return { error: `The daily token limit must be a whole number between 1 and ${formatCount(highest)}.` }
  }
  return { cap }
}

/** What a save sends: an unchanged limit is left out, so a workspace on the default keeps following the server's default.
 * `allowed` (the models members may pick per chat) is sent whole when given. */
export function settingsChange(settings: AssistantSettings, model: string, cap: number, typedKey: string, allowed?: string[]): AiSettingsChange {
  return {
    model,
    ...(allowed ? { allowedModels: chatModelsToSave(allowed, model) } : {}),
    ...(cap !== settings.daily_token_cap ? { dailyTokenCap: cap } : {}),
    ...(typedKey ? { apiKey: typedKey } : {}),
  }
}

/** The line above the form: which key Ask AI uses. */
export function keyLine(settings: AssistantSettings): string {
  if (settings.key.source === 'workspace') return `A key ending in …${settings.key.last4} is set.`
  if (settings.key.source === 'server') return 'The server provides a key (ORBIT_AI_ANTHROPIC_KEY). A key set here replaces it for this workspace.'
  return 'No key is set: Ask AI does not work in this workspace yet.'
}

/** The texts that depend on whether the server sends Ask AI through a gateway (the web's AiPage has the same). */
export function providerTexts(settings: AssistantSettings) {
  if (!settings.gateway) {
    return {
      description: "Ask AI uses Anthropic's Claude models with this workspace's own API key. Each request is billed to that key, and what Ask AI reads for a request (tasks, docs, chat, your name and email) is sent to Anthropic. The key is stored encrypted and is never shown again; only its last four characters are.",
      provider: 'Anthropic',
      keyHelp: 'Create a key in the Anthropic Console (console.anthropic.com → API keys). It starts with sk-ant-.',
      keyPlaceholder: 'sk-ant-…',
      costLabel: 'Cost (rough)',
      gatewayNote: null,
    }
  }
  return {
    description: "Ask AI uses Anthropic's Claude models through this server's gateway, with the key the gateway gave this workspace. Each request is billed to that key, and what Ask AI reads for a request (tasks, docs, chat, your name and email) is sent to the gateway and from there to Anthropic. The key is stored encrypted and is never shown again; only its last four characters are.",
    provider: "Anthropic, through this server's gateway",
    keyHelp: 'This server sends Ask AI through a gateway: enter the key the gateway gave this workspace. It starts with sk-.',
    keyPlaceholder: 'sk-…',
    costLabel: 'Cost (estimate)',
    gatewayNote: "This server sends Ask AI through a gateway, so these costs are only estimates: the gateway reports the tokens, they are priced at Anthropic's list prices below, and the gateway's own bill is what counts.",
  }
}

/** What a key test says, for the model that is picked. */
export function testResult(result: AssistantKeyTest, model: string): string {
  if (!result.ok) return result.error ?? 'The key could not be tested.'
  return (result.available ?? []).includes(model) ? 'The key works.' : `The key works, but it cannot use ${MODEL_LABELS[model] ?? model}.`
}

export function formatCost(dollars: number): string {
  if (dollars === 0) return '$0.00'
  if (dollars < 0.01) return '< $0.01'
  return `$${dollars.toFixed(2)}`
}
