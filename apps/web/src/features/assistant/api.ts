// Ask AI's workspace settings (bring your own Anthropic key, the model, the daily token limit and the usage), for
// Settings → AI.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { apiClient } from '@/api/client'
import { deleteAssistantKey, getAssistantSettings, testAssistantKey, updateAssistantSettings } from '@orbit/api/generated/sdk.gen'
import type { AssistantSettings, AssistantUsage } from '@orbit/api/generated/types.gen'
import { ApiProblem } from '@orbit/api/problem'

export type AiSettings = AssistantSettings
export type UsageView = AssistantUsage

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
    mutationFn: async (body: { model: string; apiKey?: string; dailyTokenCap?: number }) => {
      const { data } = await updateAssistantSettings({
        client: apiClient,
        path: { workspace_id: workspaceId },
        body: { model: body.model, api_key: body.apiKey ?? null, daily_token_cap: body.dailyTokenCap ?? null },
        throwOnError: true,
      })
      return required(data)
    },
    onSuccess: (settings) => client.setQueryData(settingsKey(workspaceId), settings),
  })
}

export function useRemoveAiKey(workspaceId: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: async () => {
      const { data } = await deleteAssistantKey({ client: apiClient, path: { workspace_id: workspaceId }, throwOnError: true })
      return required(data)
    },
    onSuccess: (settings) => client.setQueryData(settingsKey(workspaceId), settings),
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
