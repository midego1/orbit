// Ask AI's server API: the member's current conversation, their history of earlier ones (kept on the server for 30
// days, for that member only), a new chat, Stop, the chat's model, Undo of Ask AI's changes, and the workspace's AI settings (bring your own key,
// the model, the models members may pick per chat, the daily token limit and the usage) for Settings → AI. Runs themselves go over AG-UI (`POST …/assistant/run`,
// AssistantPanel.tsx).
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { apiClient } from '@/api/client'
import {
  continueAssistantConversation,
  createAssistantConversation,
  deleteAssistantConversation,
  deleteAssistantKey,
  getAssistantConversation,
  getAssistantConversationById,
  getAssistantSettings,
  listAssistantConversations,
  renameAssistantConversation,
  setAssistantChatModel,
  stopAssistantRun,
  testAssistantKey,
  undoAssistantChanges,
  updateAssistantSettings,
} from '@orbit/api/generated/sdk.gen'
import type { AssistantConversation, AssistantConversationPage, AssistantConversationSummary, AssistantSettings, AssistantStatus, AssistantUndoResult, AssistantUsage } from '@orbit/api/generated/types.gen'
import { ApiProblem } from '@orbit/api/problem'

export type AiSettings = AssistantSettings
export type UsageView = AssistantUsage
export type { AssistantConversation, AssistantStatus }
/** A conversation as the history lists it. */
export type ConversationSummary = AssistantConversationSummary
export type ConversationPage = AssistantConversationPage

/** The run endpoint (AG-UI over server-sent events). */
export function assistantRunUrl(workspaceId: string): string {
  return `/api/v1/workspaces/${encodeURIComponent(workspaceId)}/assistant/run`
}

export const assistantKeys = {
  status: (workspaceId: string) => ['assistant', workspaceId, 'status'] as const,
  history: (workspaceId: string) => ['assistant', workspaceId, 'history'] as const,
  conversation: (workspaceId: string, id: string) => ['assistant', workspaceId, 'conversation', id] as const,
}

/** The member's current conversation (null when there is none) and whether Ask AI is set up. */
export async function fetchAssistantStatus(workspaceId: string): Promise<AssistantStatus> {
  const { data } = await getAssistantConversation({ client: apiClient, path: { workspace_id: workspaceId }, throwOnError: true })
  return required(data)
}

/** A new chat; the server refuses (409) while a run works on the current one. */
export async function startConversation(workspaceId: string): Promise<AssistantConversation> {
  const { data } = await createAssistantConversation({ client: apiClient, path: { workspace_id: workspaceId }, throwOnError: true })
  return required(data).conversation
}

/** One page of the member's conversations, newest use first; `before` is the previous page's `next_cursor`. */
export async function fetchConversations(workspaceId: string, before?: string | null): Promise<ConversationPage> {
  const { data } = await listAssistantConversations({ client: apiClient, path: { workspace_id: workspaceId }, query: before ? { before } : {}, throwOnError: true })
  return required(data)
}

/** One of the member's conversations with its messages (an earlier one opens read-only). */
export async function openConversation(workspaceId: string, conversationId: string): Promise<AssistantConversation> {
  const { data } = await getAssistantConversationById({ client: apiClient, path: { workspace_id: workspaceId, conversation_id: conversationId }, throwOnError: true })
  return required(data).conversation
}

export async function renameConversation(workspaceId: string, conversationId: string, title: string): Promise<ConversationSummary> {
  const { data } = await renameAssistantConversation({ client: apiClient, path: { workspace_id: workspaceId, conversation_id: conversationId }, body: { title }, throwOnError: true })
  return required(data).conversation
}

export async function deleteConversation(workspaceId: string, conversationId: string): Promise<void> {
  await deleteAssistantConversation({ client: apiClient, path: { workspace_id: workspaceId, conversation_id: conversationId }, throwOnError: true })
}

/** Makes an earlier conversation the open one again; the one that was open moves to the history. */
export async function continueConversation(workspaceId: string, conversationId: string): Promise<AssistantConversation> {
  const { data } = await continueAssistantConversation({ client: apiClient, path: { workspace_id: workspaceId, conversation_id: conversationId }, throwOnError: true })
  return required(data).conversation
}

/** Stops the conversation's run, on whichever server runs it. */
export async function stopConversation(workspaceId: string, conversationId: string): Promise<void> {
  await stopAssistantRun({ client: apiClient, path: { workspace_id: workspaceId, conversation_id: conversationId }, throwOnError: true })
}

/** Picks the model of the member's open chat; the server refuses a model the workspace does not allow. */
export async function setChatModel(workspaceId: string, conversationId: string, model: string): Promise<{ model: string; models: string[] }> {
  const { data } = await setAssistantChatModel({ client: apiClient, path: { workspace_id: workspaceId, conversation_id: conversationId }, body: { model }, throwOnError: true })
  return required(data)
}

/** What one undo did: `undone`, or why not (`conflict`, `expired`, `already_undone`, `not_found`, `uncertain`,
    `failed`), with a message to show as plain text. */
export type UndoResult = AssistantUndoResult

/** Undoes changes Ask AI made in the member's open chat (the server checks they are the member's own and unchanged
    since). */
export async function undoChanges(workspaceId: string, conversationId: string, ids: string[]): Promise<{ results: UndoResult[] }> {
  try {
    const { data } = await undoAssistantChanges({ client: apiClient, path: { workspace_id: workspaceId, conversation_id: conversationId }, body: { ids }, throwOnError: true })
    return required(data)
  } catch (error) {
    // a busy chat or an earlier one says why in its own words
    throw new Error(assistantProblem(error, 'Not undone. Try again.'))
  }
}

/** The problem's own text for the errors this API explains (a bad key, a limit too high), else fallback. */
export function assistantProblem(error: unknown, fallback: string): string {
  return error instanceof ApiProblem && error.status < 500 && error.detail ? error.detail : fallback
}

const settingsKey = (workspaceId: string) => ['assistant', workspaceId, 'settings'] as const

function required<T>(data: T | undefined): T {
  if (data === undefined) throw new Error('Ask AI response was empty.')
  return data
}

export function useAiSettings(workspaceId: string, enabled: boolean) {
  return useQuery({
    queryKey: settingsKey(workspaceId),
    queryFn: async () => {
      const { data } = await getAssistantSettings({ client: apiClient, path: { workspace_id: workspaceId }, throwOnError: true })
      return required(data)
    },
    enabled,
  })
}

export function useSaveAiSettings(workspaceId: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: async (body: { model: string; apiKey?: string; dailyTokenCap?: number; allowedModels?: string[] }) => {
      const { data } = await updateAssistantSettings({
        client: apiClient,
        path: { workspace_id: workspaceId },
        body: { model: body.model, api_key: body.apiKey ?? null, daily_token_cap: body.dailyTokenCap ?? null, allowed_models: body.allowedModels ?? null },
        throwOnError: true,
      })
      return required(data)
    },
    onSuccess: (settings) => {
      client.setQueryData(settingsKey(workspaceId), settings)
      // the panel's setup state follows the key
      void client.invalidateQueries({ queryKey: assistantKeys.status(workspaceId) })
    },
  })
}

export function useRemoveAiKey(workspaceId: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: async () => {
      const { data } = await deleteAssistantKey({ client: apiClient, path: { workspace_id: workspaceId }, throwOnError: true })
      return required(data)
    },
    onSuccess: (settings) => {
      client.setQueryData(settingsKey(workspaceId), settings)
      // the panel's setup state follows the key
      void client.invalidateQueries({ queryKey: assistantKeys.status(workspaceId) })
    },
  })
}

export function useTestAiKey(workspaceId: string) {
  return useMutation({
    mutationFn: async (apiKey?: string) => {
      const { data } = await testAssistantKey({
        client: apiClient,
        path: { workspace_id: workspaceId },
        body: apiKey ? { api_key: apiKey } : {},
        throwOnError: true,
      })
      return required(data)
    },
  })
}

export const MODEL_LABELS: Record<string, string> = {
  'claude-sonnet-5-5': 'Claude Sonnet 5.5 (recommended)',
  'claude-opus-5-5': 'Claude Opus 5.5 (most capable, about twice the price)',
  'claude-haiku-5-5': 'Claude Haiku 5.5 (fastest and cheapest)',
}

/** The short name the panel shows ("Sonnet 5.5"). */
export const MODEL_NAMES: Record<string, string> = {
  'claude-sonnet-5-5': 'Sonnet 5.5',
  'claude-opus-5-5': 'Opus 5.5',
  'claude-haiku-5-5': 'Haiku 5.5',
}

export function modelName(model: string): string {
  return MODEL_NAMES[model] ?? model
}
