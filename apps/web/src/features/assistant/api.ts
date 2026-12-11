// Ask AI's server API: the current conversation (kept server-side for a few hours), a new chat, Stop, and the
// workspace's AI settings (bring your own Anthropic key). Runs themselves go over AG-UI (`POST …/assistant/run`).
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { apiClient } from '@/api/client'
import {
  createAssistantConversation,
  deleteAssistantKey,
  getAssistantConversation,
  getAssistantSettings,
  stopAssistantRun,
  testAssistantKey,
  updateAssistantSettings,
} from '@orbit/api/generated/sdk.gen'
import type {
  AssistantConversation,
  AssistantKeyTest,
  AssistantSettings,
  AssistantStatus,
  AssistantUsage,
} from '@orbit/api/generated/types.gen'
import { ApiProblem } from '@orbit/api/problem'

export type { AssistantConversation, AssistantStatus }
export type AiSettings = AssistantSettings
export type UsageView = AssistantUsage
export type KeyTest = AssistantKeyTest

/** The problem's own text for the errors this API explains (a bad key, a limit too high), else fallback. */
export function assistantProblem(error: unknown, fallback: string): string {
  return error instanceof ApiProblem && error.status < 500 && error.detail ? error.detail : fallback
}

/** The AG-UI run endpoint (POST, server-sent events). */
export function assistantRunUrl(workspaceId: string): string {
  return `/api/v1/workspaces/${encodeURIComponent(workspaceId)}/assistant/run`
}

export const assistantKeys = {
  status: (workspaceId: string) => ['assistant', workspaceId, 'status'] as const,
  settings: (workspaceId: string) => ['assistant', workspaceId, 'settings'] as const,
}

function required<T>(data: T | undefined): T {
  if (data === undefined) throw new Error('Ask AI response was empty.')
  return data
}

export async function fetchAssistantStatus(workspaceId: string): Promise<AssistantStatus> {
  const { data } = await getAssistantConversation({ client: apiClient, path: { workspace_id: workspaceId }, throwOnError: true })
  return required(data)
}

export async function startConversation(workspaceId: string): Promise<{ conversation: AssistantConversation }> {
  const { data } = await createAssistantConversation({ client: apiClient, path: { workspace_id: workspaceId }, throwOnError: true })
  return required(data)
}

export async function stopConversation(workspaceId: string, conversationId: string): Promise<void> {
  await stopAssistantRun({ client: apiClient, path: { workspace_id: workspaceId, conversation_id: conversationId }, throwOnError: true })
}

export function useAiSettings(workspaceId: string, enabled: boolean) {
  return useQuery({
    queryKey: assistantKeys.settings(workspaceId),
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
    mutationFn: async (body: { model: string; apiKey?: string; dailyTokenCap?: number }) => {
      const { data } = await updateAssistantSettings({
        client: apiClient,
        path: { workspace_id: workspaceId },
        body: { model: body.model, api_key: body.apiKey ?? null, daily_token_cap: body.dailyTokenCap ?? null },
        throwOnError: true,
      })
      return required(data)
    },
    onSuccess: (settings) => {
      client.setQueryData(assistantKeys.settings(workspaceId), settings)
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
      client.setQueryData(assistantKeys.settings(workspaceId), settings)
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
