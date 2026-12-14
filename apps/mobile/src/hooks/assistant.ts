/** Ask AI on the phone: the member's open chat (`data/assistant-api.ts`) and the runs on it (`data/assistant.ts`). */
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'

import { applyEvent, deriveRun, fromStored, runBody, withAnswer, withUserMessage, type RunAnswer, type Thread } from '../data/assistant'
import * as api from '../data/assistant-api'
import { type Mention, serializeMentions } from '../data/assistant-composer'
import { useOrbit } from '../orbit-context'

/**
 * The member's open chat, read again whenever the screen opens and whenever the app comes back to the front (the app
 * wires `focusManager` to AppState): a run goes on on the server while the screen is closed or the phone is elsewhere.
 */
export function useAssistantStatus() {
  const { client, workspaceId } = useOrbit()
  return useQuery({ queryKey: api.assistantKeys.status(workspaceId), queryFn: () => api.assistantStatus(client, workspaceId), staleTime: 0 })
}

/** How often a chat that the server still runs (a stream that dropped, a run started on another device) is read again. */
export const BUSY_POLL_MS = 3000

/** The stored conversation as a thread; `running` while the server still works on it (no stream here shows it). */
function storedThread(conversation: api.AssistantConversation): Thread {
  return { ...fromStored(conversation.messages), running: conversation.busy }
}

function newId(prefix: string): string {
  return `${prefix}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

/**
 * The open chat: its messages from the server, then each run's events. `page` is the web path of the screen Ask AI
 * was opened from (the server reads what it shows itself). Mount it again (a React key) for another conversation.
 *
 * The server's copy wins whenever no stream runs here: a fresher `conversation` (the screen opened from a cached one,
 * the app came back, a stream dropped) rebuilds the thread. After every run the conversation is read again, and while
 * the server still works on it without a stream here, it is read every few seconds until the run ends or waits.
 */
export function useAssistantChat(conversation: api.AssistantConversation, page: string) {
  const { client, session, workspaceId } = useOrbit()
  const queryClient = useQueryClient()
  const [thread, setThread] = useState<Thread>(() => storedThread(conversation))
  const abort = useRef<AbortController | null>(null)
  const busy = useRef(false)
  const applied = useRef(conversation)

  // a screen that closes mid-run stops reading it (the run goes on, on the server)
  useEffect(() => () => abort.current?.abort(), [])

  const refresh = useCallback(() => void queryClient.invalidateQueries({ queryKey: api.assistantKeys.status(workspaceId) }), [queryClient, workspaceId])

  // a fresher copy from the server replaces the thread while no stream runs here (one that runs is the newer one);
  // the note of a model fallback and the last error stay
  useEffect(() => {
    if (applied.current === conversation || busy.current) return
    applied.current = conversation
    setThread((old) => ({ ...storedThread(conversation), error: old.error, fallback: old.fallback }))
  }, [conversation])

  // the server still runs the chat and no stream here shows it: read it again until the run ends or waits. The next
  // read is set after each read has answered (`polls`), not when the data changes: between two of the server's saves
  // a read returns the same conversation, and React Query then keeps the same object
  const remote = conversation.busy && !busy.current
  const [polls, setPolls] = useState(0)
  useEffect(() => {
    if (!remote) return
    const timer = setTimeout(() => {
      void queryClient.invalidateQueries({ queryKey: api.assistantKeys.status(workspaceId) }).finally(() => setPolls((count) => count + 1))
    }, BUSY_POLL_MS)
    return () => clearTimeout(timer)
  }, [remote, conversation, polls, queryClient, workspaceId])

  const start = useCallback(
    async (body: unknown, before: (thread: Thread) => Thread): Promise<void> => {
      if (busy.current) return
      busy.current = true
      const controller = new AbortController()
      abort.current = controller
      setThread((old) => ({ ...before(old), running: true }))
      let failed: unknown = null
      let ended = false
      try {
        await api.streamRun({
          server: session.server,
          token: session.token,
          workspaceId,
          body,
          signal: controller.signal,
          onEvent: (event) => {
            if (event.type === 'RUN_FINISHED' || event.type === 'RUN_ERROR') ended = true
            setThread((old) => applyEvent(old, event))
          },
        })
      } catch (error) {
        if (!controller.signal.aborted) failed = error
      } finally {
        busy.current = false
        if (abort.current === controller) abort.current = null
        const dropped = !failed && !ended && !controller.signal.aborted
        setThread((old) => {
          const next = old.running ? { ...old, running: false } : old
          if (failed) return { ...next, error: { message: failed instanceof Error && failed.message ? failed.message : 'Ask AI stopped with an error.', code: 'network' } }
          if (dropped) return { ...next, error: { message: 'The connection to Ask AI dropped. The chat was loaded again.', code: 'network' } }
          return next
        })
        // the server's copy is the truth: what the run did after a drop (an answer, a change that waits) shows; after
        // Stop it is read once the server's stop answered, and a screen that closed mid-run reads it when it opens again
        if (!controller.signal.aborted) refresh()
      }
    },
    [session.server, session.token, workspaceId, refresh],
  )

  // a chat that ended elsewhere, or a model that changed, is read again from the server
  useEffect(() => {
    if (thread.error?.code === 'conversation_gone' || thread.fallback) refresh()
  }, [thread.error?.code, thread.fallback, refresh])

  /** Sends a message with the mentions still named in it (`mentionsToSend`); false when the chat cannot take one now. */
  const send = useCallback(
    (text: string, mentions: readonly Mention[] = []): boolean => {
      const message = text.trim()
      if (!message || busy.current || thread.interrupt) return false
      const id = newId('user')
      const shown = mentions.map((mention) => ({ kind: mention.kind, token: mention.label }))
      void start(runBody(conversation.id, newId('run'), page, { message: { id, text: message, mentions: serializeMentions(mentions) } }), (old) => withUserMessage(old, id, message, shown))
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

  // Stop: the stream here ends at once; the server's stop follows, and a refusal shows (the run then goes on there)
  const stop = useCallback(() => {
    abort.current?.abort()
    api
      .stopConversation(client, workspaceId, conversation.id)
      .catch((error: unknown) => setThread((old) => ({ ...old, error: { message: api.assistantProblem(error, 'Ask AI could not be stopped. It may still be working: try Stop again.'), code: 'stop_failed' } })))
      .finally(refresh)
  }, [client, workspaceId, conversation.id, refresh])

  const undo = useCallback((ids: string[]) => api.undoChanges(client, workspaceId, conversation.id, ids), [client, workspaceId, conversation.id])

  const run = useMemo(() => deriveRun(thread), [thread])
  const clearError = useCallback(() => setThread((old) => ({ ...old, error: null })), [])
  return { thread, run, send, answer, stop, undo, clearError }
}

/** The member's earlier chats, newest use first, a page at a time. */
export function useAssistantHistory() {
  const { client, workspaceId } = useOrbit()
  return useInfiniteQuery({
    queryKey: api.assistantKeys.history(workspaceId),
    queryFn: ({ pageParam }) => api.listConversations(client, workspaceId, pageParam),
    initialPageParam: null as string | null,
    getNextPageParam: (page) => page.next_cursor,
    refetchOnWindowFocus: false,
  })
}

/** An earlier chat with its stored messages, read again each time it opens. */
export function useEarlierChat(id: string) {
  const { client, workspaceId } = useOrbit()
  return useQuery({ queryKey: api.assistantKeys.conversation(workspaceId, id), queryFn: () => api.openConversation(client, workspaceId, id), refetchOnWindowFocus: false, gcTime: 0 })
}

/** Makes `conversation` the open chat on this screen and the next (the history lists it as the current one). */
export function useShowConversation() {
  const { workspaceId } = useOrbit()
  const queryClient = useQueryClient()
  return useCallback(
    (conversation: api.AssistantConversation) => {
      queryClient.setQueryData<api.AssistantStatus>(api.assistantKeys.status(workspaceId), (old) => (old ? { ...old, conversation } : old))
      void queryClient.invalidateQueries({ queryKey: api.assistantKeys.history(workspaceId) })
    },
    [queryClient, workspaceId],
  )
}

/** Starts a new chat; the open one moves to the history. */
export function useNewChat() {
  const { client, workspaceId } = useOrbit()
  const show = useShowConversation()
  const [error, setError] = useState<string | null>(null)
  const [pending, setPending] = useState(false)
  const start = useCallback(async () => {
    if (pending) return
    setPending(true)
    setError(null)
    try {
      show(await api.startConversation(client, workspaceId))
    } catch (failure) {
      setError(api.assistantProblem(failure, 'A new chat could not be started.'))
    } finally {
      setPending(false)
    }
  }, [client, workspaceId, show, pending])
  return { start, error, pending, clearError: () => setError(null) }
}
