import { expect, test } from 'bun:test'

import { streamRun } from './assistant-api'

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
