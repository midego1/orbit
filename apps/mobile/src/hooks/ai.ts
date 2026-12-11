/** The Settings → AI screen's query and writes, over `data/ai-api.ts`. */
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import * as api from '../data/ai-api'
import { useOrbit } from '../orbit-context'

export function useAiSettings(enabled: boolean) {
  const { client, workspaceId } = useOrbit()
  return useQuery({ queryKey: api.aiKeys.settings(workspaceId), queryFn: () => api.aiSettings(client, workspaceId), enabled })
}

/** Save and remove answer with the settings as stored, which replace the cached ones. */
export function useAiWrites() {
  const { client, workspaceId } = useOrbit()
  const queryClient = useQueryClient()
  const onSuccess = (settings: api.AssistantSettings) => queryClient.setQueryData(api.aiKeys.settings(workspaceId), settings)
  return {
    save: useMutation({ mutationFn: (change: api.AiSettingsChange) => api.saveAiSettings(client, workspaceId, change), onSuccess }),
    remove: useMutation({ mutationFn: () => api.removeAiKey(client, workspaceId), onSuccess }),
    test: useMutation({ mutationFn: (apiKey?: string) => api.testAiKey(client, workspaceId, apiKey) }),
  }
}
