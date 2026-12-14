/**
 * Ask AI's server API on the phone, as on the web (`apps/web/src/features/assistant/api.ts`): the member's open chat,
 * a new chat, Stop and Undo over the generated SDK, and a run over AG-UI (`POST …/assistant/run`, server-sent events),
 * streamed with `fetch` (expo/fetch reads the body as it arrives). No React.
 */
import { CONTRACT_ID } from '@orbit/api/generated/contract'
import { createAssistantConversation, getAssistantConversation, stopAssistantRun, undoAssistantChanges } from '@orbit/api/generated/sdk.gen'
import type { AssistantConversation, AssistantStatus, AssistantUndoResult } from '@orbit/api/generated/types.gen'
import { ApiProblem, parseProblem } from '@orbit/api/problem'

import { sseParser } from './assistant'
import type { OrbitClient } from './orbit'

export type { AssistantConversation, AssistantStatus }
/** What one undo did: `undone`, or why not, with a message to show as plain text. */
export type UndoResult = AssistantUndoResult

export const assistantKeys = {
  status: (workspaceId: string) => ['assistant', workspaceId, 'status'] as const,
}

/** The member's open chat (null when there is none) and whether Ask AI is set up. */
export async function assistantStatus(client: OrbitClient, workspaceId: string): Promise<AssistantStatus> {
  return (await getAssistantConversation({ client, path: { workspace_id: workspaceId }, throwOnError: true })).data
}

/** A new chat; the server refuses (409) while a run works on the open one. */
export async function startConversation(client: OrbitClient, workspaceId: string): Promise<AssistantConversation> {
  return (await createAssistantConversation({ client, path: { workspace_id: workspaceId }, throwOnError: true })).data.conversation
}

/** Stops the chat's run, on whichever server runs it. */
export async function stopConversation(client: OrbitClient, workspaceId: string, conversationId: string): Promise<void> {
  await stopAssistantRun({ client, path: { workspace_id: workspaceId, conversation_id: conversationId }, throwOnError: true })
}

/** Undoes changes Ask AI made in the member's open chat (the server checks they are the member's own and unchanged
    since). A refusal of the whole request (a busy or earlier chat) says why in its own words. */
export async function undoChanges(client: OrbitClient, workspaceId: string, conversationId: string, ids: string[]): Promise<UndoResult[]> {
  try {
    return (await undoAssistantChanges({ client, path: { workspace_id: workspaceId, conversation_id: conversationId }, body: { ids }, throwOnError: true })).data.results
  } catch (error) {
    throw new Error(assistantProblem(error, 'Not undone. Try again.'))
  }
}

/** The server's own text for the errors it explains, else fallback. */
export function assistantProblem(error: unknown, fallback: string): string {
  return error instanceof ApiProblem && error.status < 500 && error.detail ? error.detail : fallback
}

export type RunRequest = {
  server: string
  token: string
  workspaceId: string
  body: unknown
  signal: AbortSignal
  onEvent: (event: Record<string, unknown>) => void
  /** Only for tests: the app uses the global fetch (expo/fetch on a phone). */
  fetch?: typeof globalThis.fetch
}

/** One run: posts the input and hands each AG-UI event to `onEvent` as it arrives. A refused request throws the
    server's text. */
export async function streamRun({ server, token, workspaceId, body, signal, onEvent, fetch: send = globalThis.fetch }: RunRequest): Promise<void> {
  const response = await send(`${server.replace(/\/+$/, '')}/api/v1/workspaces/${encodeURIComponent(workspaceId)}/assistant/run`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream', Authorization: `Bearer ${token}`, 'X-Orbit-Contract': CONTRACT_ID },
    body: JSON.stringify(body),
    signal,
  })
  if (!response.ok) throw new Error(assistantProblem(await parseProblem(response), 'Ask AI could not start. Try again.'))
  const parser = sseParser(onEvent)
  const reader = response.body?.getReader()
  if (!reader) {
    parser.push(await response.text())
    parser.end()
    return
  }
  const decoder = new TextDecoder()
  for (;;) {
    const { done, value } = await reader.read()
    if (done) break
    parser.push(decoder.decode(value, { stream: true }))
  }
  parser.push(decoder.decode())
  parser.end()
}
