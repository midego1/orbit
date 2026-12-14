/** Ask AI on the phone: the member's open chat (`data/assistant-api.ts`) and the runs on it (`data/assistant.ts`). */
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'

import { applyEvent, deriveRun, fromStored, runBody, withAnswer, withUserMessage, type RunAnswer, type Thread } from '../data/assistant'
import * as api from '../data/assistant-api'
import { useOrbit } from '../orbit-context'

export function useAssistantStatus() {
  const { client, workspaceId } = useOrbit()
  return useQuery({ queryKey: api.assistantKeys.status(workspaceId), queryFn: () => api.assistantStatus(client, workspaceId), refetchOnWindowFocus: false })
}

function newId(prefix: string): string {
  return `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

/**
 * The open chat: its messages from the server, then each run's events. `page` is the web path of the screen Ask AI
 * was opened from (the server reads what it shows itself). Mount it again (a React key) for another conversation.
 */
export function useAssistantChat(conversation: api.AssistantConversation, page: string) {
  const { client, session, workspaceId } = useOrbit()
  const queryClient = useQueryClient()
  const [thread, setThread] = useState<Thread>(() => fromStored(conversation.messages))
  const abort = useRef<AbortController | null>(null)
  const busy = useRef(false)

  // a screen that closes mid-run stops reading it (the run goes on, on the server)
  useEffect(() => () => abort.current?.abort(), [])

  const refresh = useCallback(() => void queryClient.invalidateQueries({ queryKey: api.assistantKeys.status(workspaceId) }), [queryClient, workspaceId])

  const start = useCallback(
    async (body: unknown, before: (thread: Thread) => Thread): Promise<void> => {
      if (busy.current) return
      busy.current = true
      const controller = new AbortController()
      abort.current = controller
      setThread((old) => ({ ...before(old), running: true }))
      let failed: unknown = null
      try {
        await api.streamRun({ server: session.server, token: session.token, workspaceId, body, signal: controller.signal, onEvent: (event) => setThread((old) => applyEvent(old, event)) })
      } catch (error) {
        if (!controller.signal.aborted) failed = error
      } finally {
        busy.current = false
        if (abort.current === controller) abort.current = null
        setThread((old) => {
          const next = old.running ? { ...old, running: false } : old
          if (!failed) return next
          return { ...next, error: { message: failed instanceof Error && failed.message ? failed.message : 'Ask AI stopped with an error.', code: 'network' } }
        })
      }
    },
    [session.server, session.token, workspaceId],
  )

  // a chat that ended elsewhere, or a model that changed, is read again from the server
  useEffect(() => {
    if (thread.error?.code === 'conversation_gone' || thread.fallback) refresh()
  }, [thread.error?.code, thread.fallback, refresh])

  /** Sends a message; false when the chat cannot take one now. */
  const send = useCallback(
    (text: string): boolean => {
      const message = text.trim()
      if (!message || busy.current || thread.interrupt) return false
      const id = newId('user')
      void start(runBody(conversation.id, newId('run'), page, { message: { id, text: message } }), (old) => withUserMessage(old, id, message))
      return true
    },
    [conversation.id, page, start, thread.interrupt],
  )

  /** Answers the waiting change: the resumed run makes it (or not) and goes on. */
  const answer = useCallback(
    async (decision: RunAnswer): Promise<void> => {
      const interrupt = thread.interrupt
      if (!interrupt || busy.current) return
      await start(runBody(conversation.id, newId('run'), page, { answer: { interruptId: interrupt.id, ...decision } }), (old) => withAnswer(old, decision.approved))
    },
    [conversation.id, page, start, thread.interrupt],
  )

  const stop = useCallback(() => {
    abort.current?.abort()
    void api.stopConversation(client, workspaceId, conversation.id).catch(() => {})
  }, [client, workspaceId, conversation.id])

  const undo = useCallback((ids: string[]) => api.undoChanges(client, workspaceId, conversation.id, ids), [client, workspaceId, conversation.id])

  const run = useMemo(() => deriveRun(thread), [thread])
  const clearError = useCallback(() => setThread((old) => ({ ...old, error: null })), [])
  return { thread, run, send, answer, stop, undo, clearError }
}

/** Starts a new chat; the open one moves to the history. */
export function useNewChat() {
  const { client, workspaceId } = useOrbit()
  const queryClient = useQueryClient()
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)
  const start = useCallback(async () => {
    if (pending) return
    setPending(true)
    setError(null)
    try {
      const conversation = await api.startConversation(client, workspaceId)
      queryClient.setQueryData<api.AssistantStatus>(api.assistantKeys.status(workspaceId), (old) => (old ? { ...old, conversation } : old))
    } catch (failure) {
      setError(api.assistantProblem(failure, 'A new chat could not be started.'))
    } finally {
      setPending(false)
    }
  }, [client, workspaceId, queryClient, pending])
  return { start, error, pending, clearError: () => setError(null) }
}
