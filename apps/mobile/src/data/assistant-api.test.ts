import { createOrbitClient } from '@orbit/api/client'
import { expect, test } from 'bun:test'

import { continueConversation, deleteConversation, listConversations, renameConversation, setChatModel, streamRun } from './assistant-api'

function streamed(chunks: string[]): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder()
  return new ReadableStream({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk))
      controller.close()
    },
  })
}

test('a run posts the input with the member’s token and hands on each event as it arrives', async () => {
  const sent: { url: string; init: RequestInit }[] = []
  const fetch = (async (url: string, init: RequestInit) => {
    sent.push({ url, init })
    return new Response(streamed(['data: {"type":"RUN_STARTED"}\n\nda', 'ta: {"type":"RUN_FINISHED"}\n\n']), { headers: { 'Content-Type': 'text/event-stream' } })
  }) as unknown as typeof globalThis.fetch
  const events: unknown[] = []
  await streamRun({ server: 'https://orbit.example/', token: 'tok', workspaceId: 'w 1', body: { threadId: 't' }, signal: new AbortController().signal, onEvent: (event) => events.push(event), fetch })
  expect(sent[0]!.url).toBe('https://orbit.example/api/v1/workspaces/w%201/assistant/run')
  const headers = sent[0]!.init.headers as Record<string, string>
  expect(headers.Authorization).toBe('Bearer tok')
  expect(headers['X-Orbit-Contract']).toBe('orbit-api-v1')
  expect(sent[0]!.init.body).toBe('{"threadId":"t"}')
  expect(events).toEqual([{ type: 'RUN_STARTED' }, { type: 'RUN_FINISHED' }])
})

test('a refused run throws the server’s own text', async () => {
  const fetch = (async () =>
    new Response(JSON.stringify({ type: 'about:blank', title: 'Conflict', status: 409, code: 'busy', detail: 'Ask AI is still working on this conversation.', instance: '/x', request_id: 'r' }), {
      status: 409,
      headers: { 'Content-Type': 'application/problem+json' },
    })) as unknown as typeof globalThis.fetch
  const run = streamRun({ server: 'https://orbit.example', token: 'tok', workspaceId: 'w', body: {}, signal: new AbortController().signal, onEvent: () => {}, fetch })
  await expect(run).rejects.toThrow('Ask AI is still working on this conversation.')
})

/** A client whose fetch records each request and answers with `body` (JSON). */
function server(status: number, body?: unknown) {
  const sent: { method: string; url: string; body: unknown }[] = []
  const client = createOrbitClient({
    baseUrl: 'https://orbit.test',
    token: () => 'session-token',
    fetch: async (request) => {
      const text = await request.text()
      sent.push({ method: request.method, url: request.url, body: text ? JSON.parse(text) : undefined })
      return body === undefined ? new Response(null, { status }) : new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })
    },
  })
  return { client, sent }
}

const summary = { id: 'c1', title: 'Plan', message_count: 2, active: false, created_at: '2026-12-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z' }

test('the history pages with the previous next_cursor, and the first page sends none', async () => {
  const first = server(200, { conversations: [summary], next_cursor: 'cur' })
  expect((await listConversations(first.client, 'w1')).next_cursor).toBe('cur')
  expect(first.sent[0]!.url).toBe('https://orbit.test/api/v1/workspaces/w1/assistant/conversations')
  const next = server(200, { conversations: [], next_cursor: null })
  await listConversations(next.client, 'w1', 'cur')
  expect(next.sent[0]!.url).toBe('https://orbit.test/api/v1/workspaces/w1/assistant/conversations?before=cur')
})

test('rename, delete, continue and the chat model go to the chat’s own routes', async () => {
  const rename = server(200, { conversation: { ...summary, title: 'Launch' } })
  expect((await renameConversation(rename.client, 'w1', 'c1', '  Launch ')).title).toBe('Launch')
  expect(rename.sent).toEqual([{ method: 'PATCH', url: 'https://orbit.test/api/v1/workspaces/w1/assistant/conversations/c1', body: { title: 'Launch' } }])
  const remove = server(204)
  await deleteConversation(remove.client, 'w1', 'c1')
  expect(remove.sent[0]).toMatchObject({ method: 'DELETE', url: 'https://orbit.test/api/v1/workspaces/w1/assistant/conversations/c1' })
  const resume = server(200, { conversation: { ...summary, active: true, messages: [], expires_at: '', busy: false, model: 'm' } })
  expect((await continueConversation(resume.client, 'w1', 'c1')).active).toBe(true)
  expect(resume.sent[0]).toMatchObject({ method: 'POST', url: 'https://orbit.test/api/v1/workspaces/w1/assistant/conversations/c1/continue' })
  const model = server(200, { model: 'claude-haiku-5-5', models: ['claude-sonnet-5-5', 'claude-haiku-5-5'] })
  expect((await setChatModel(model.client, 'w1', 'c1', 'claude-haiku-5-5')).model).toBe('claude-haiku-5-5')
  expect(model.sent[0]).toMatchObject({ method: 'PUT', body: { model: 'claude-haiku-5-5' } })
})
