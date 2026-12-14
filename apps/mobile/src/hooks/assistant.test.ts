// The Ask AI hooks with a real React renderer (react-dom on happy-dom's document; only `window` and `document` are
// installed, so fetch, Response and the streams stay Bun's own for the other test files) and a fake Orbit server.
import { afterAll, beforeEach, expect, jest, mock, test } from 'bun:test'
import { createOrbitClient } from '@orbit/api/client'
import type { AssistantConversation, AssistantStatus } from '@orbit/api/generated/types.gen'
import { focusManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { Window } from 'happy-dom'
import { createElement, type ReactNode } from 'react'

const happy = new Window({ url: 'http://localhost/' })
const installed = { window: happy, document: happy.document, navigator: happy.navigator }
for (const [name, value] of Object.entries(installed)) Object.defineProperty(globalThis, name, { configurable: true, writable: true, value })

/** What the fake server answers, and what it was asked. */
const server = {
  status: null as AssistantStatus | null,
  stop: { status: 202, body: undefined as unknown },
  requests: [] as string[],
}

const client = createOrbitClient({
  baseUrl: 'https://orbit.test',
  token: () => 'session-token',
  fetch: async (request: Request) => {
    const path = new URL(request.url).pathname
    server.requests.push(`${request.method} ${path}`)
    if (request.method === 'GET' && path === '/api/v1/workspaces/w1/assistant/conversation') return Response.json(server.status)
    if (request.method === 'POST' && path.endsWith('/stop')) {
      return server.stop.body === undefined ? new Response(null, { status: server.stop.status }) : Response.json(server.stop.body, { status: server.stop.status, headers: { 'content-type': 'application/problem+json' } })
    }
    return new Response(null, { status: 404 })
  },
})

void mock.module('../orbit-context', () => ({
  useOrbit: () => ({ client, session: { server: 'https://orbit.test', token: 'session-token' }, workspaceId: 'w1' }),
}))

const { act, renderHook, waitFor } = await import('@testing-library/react')
const { BUSY_POLL_MS, useAssistantChat, useAssistantStatus } = await import('./assistant')
const { assistantKeys } = await import('../data/assistant-api')

afterAll(() => {
  for (const name of Object.keys(installed)) Reflect.deleteProperty(globalThis, name)
  void happy.happyDOM.close()
})

const realFetch = globalThis.fetch
beforeEach(() => {
  globalThis.fetch = realFetch
  server.requests = []
  server.stop = { status: 202, body: undefined }
})

function conversation(messages: Record<string, unknown>[], extra: Partial<AssistantConversation> = {}): AssistantConversation {
  return {
    id: 'c1',
    title: 'Chat',
    messages,
    message_count: messages.length,
    active: true,
    created_at: '2026-12-14T10:00:00Z',
    updated_at: '2026-12-14T10:00:00Z',
    expires_at: '2027-01-13T10:00:00Z',
    busy: false,
    model: 'claude-sonnet-5-5',
    ...extra,
  }
}

const asked = { id: 'user-1', role: 'user', content: 'What is assigned to me?' }
const answered = { id: 'msg-1', role: 'assistant', content: 'Two tasks.' }
const waiting = {
  id: 'msg-2',
  role: 'assistant',
  content: '',
  toolCalls: [{ id: 'call-1', type: 'function', function: { name: 'create_task', arguments: '{"title":"Ship"}' } }],
  metadata: { custom: { agui: { interrupts: [{ id: 'approve:call-1:n1', toolCallId: 'call-1', message: 'Create task', expiresAt: '2026-12-14T11:00:00Z', metadata: {} }] } } },
}

function setup() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const invalidated: unknown[] = []
  const invalidate = queryClient.invalidateQueries.bind(queryClient)
  queryClient.invalidateQueries = ((filters?: Parameters<typeof invalidate>[0]) => {
    invalidated.push(filters?.queryKey)
    return invalidate(filters)
  }) as typeof queryClient.invalidateQueries
  const wrapper = ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client: queryClient }, children)
  return { queryClient, invalidated, wrapper }
}

/** A run's response: these SSE events, then the end of the body. */
function streamed(events: Record<string, unknown>[], fail = false) {
  const calls: unknown[] = []
  globalThis.fetch = (async (_url: string, init: RequestInit) => {
    calls.push(JSON.parse(String(init.body)))
    if (fail) throw new TypeError('Network request failed')
    const text = events.map((event) => `data: ${JSON.stringify(event)}\n\n`).join('')
    return new Response(text, { headers: { 'Content-Type': 'text/event-stream' } })
  }) as unknown as typeof globalThis.fetch
  return calls
}

const texts = (thread: { messages: { parts: { kind: string; text?: string }[] }[] }) => thread.messages.map((message) => message.parts.map((part) => part.text ?? '').join(''))

test('a fresher stored conversation (a reopened screen, the app back in front) replaces the thread while idle', () => {
  const { wrapper } = setup()
  const { result, rerender } = renderHook(({ stored }) => useAssistantChat(stored, '/'), { wrapper, initialProps: { stored: conversation([asked]) } })
  expect(texts(result.current.thread)).toEqual(['What is assigned to me?'])
  // the run went on on the server while the screen was closed: its answer and the change it waits for show
  rerender({ stored: conversation([asked, answered, waiting], { updated_at: '2026-12-14T10:05:00Z' }) })
  expect(texts(result.current.thread)).toEqual(['What is assigned to me?', 'Two tasks.', ''])
  expect(result.current.thread.interrupt?.id).toBe('approve:call-1:n1')
  expect(result.current.run.state).toBe('waiting')
})

test('a stream that ends without RUN_FINISHED reads the chat again and says the connection dropped', async () => {
  const { invalidated, wrapper } = setup()
  const stored = conversation([])
  const { result } = renderHook(() => useAssistantChat(stored, '/'), { wrapper })
  streamed([{ type: 'RUN_STARTED' }, { type: 'TEXT_MESSAGE_START', messageId: 'm1', role: 'assistant' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'Let me' }])
  act(() => void result.current.send('Plan my week'))
  await waitFor(() => expect(result.current.thread.running).toBe(false))
  expect(result.current.thread.error?.message).toBe('The connection to Ask AI dropped. The chat was loaded again.')
  expect(invalidated).toContainEqual(assistantKeys.status('w1'))
})

test('a stream that fails reads the chat again and shows the error', async () => {
  const { invalidated, wrapper } = setup()
  const stored = conversation([])
  const { result } = renderHook(() => useAssistantChat(stored, '/'), { wrapper })
  streamed([], true)
  act(() => void result.current.send('Plan my week'))
  await waitFor(() => expect(result.current.thread.running).toBe(false))
  expect(result.current.thread.error).toEqual({ message: 'Network request failed', code: 'network' })
  expect(invalidated).toContainEqual(assistantKeys.status('w1'))
})

test('a finished run reads the chat again without an error, and the stored copy then replaces the thread', async () => {
  const { invalidated, wrapper } = setup()
  const { result, rerender } = renderHook(({ stored }) => useAssistantChat(stored, '/'), { wrapper, initialProps: { stored: conversation([]) } })
  streamed([{ type: 'RUN_STARTED' }, { type: 'TEXT_MESSAGE_START', messageId: 'msg-1', role: 'assistant' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'msg-1', delta: 'Two tasks.' }, { type: 'RUN_FINISHED' }])
  act(() => void result.current.send('What is assigned to me?'))
  await waitFor(() => expect(result.current.thread.running).toBe(false))
  expect(result.current.thread.error).toBeNull()
  expect(invalidated).toContainEqual(assistantKeys.status('w1'))
  rerender({ stored: conversation([asked, answered], { updated_at: '2026-12-14T10:01:00Z' }) })
  expect(texts(result.current.thread)).toEqual(['What is assigned to me?', 'Two tasks.'])
})

test('a chat the server still runs without a stream here shows as running and is read again until it ends', async () => {
  jest.useFakeTimers()
  try {
    const { invalidated, wrapper } = setup()
    const { result, rerender } = renderHook(({ stored }) => useAssistantChat(stored, '/'), { wrapper, initialProps: { stored: conversation([asked], { busy: true }) } })
    expect(result.current.thread.running).toBe(true)
    expect(result.current.run.state).toBe('thinking')
    act(() => jest.advanceTimersByTime(BUSY_POLL_MS))
    await act(async () => await Promise.resolve())
    expect(invalidated).toEqual([assistantKeys.status('w1')])
    rerender({ stored: conversation([asked, answered, waiting], { updated_at: '2026-12-14T10:02:00Z' }) })
    expect(result.current.thread.running).toBe(false)
    expect(result.current.thread.interrupt?.toolCallId).toBe('call-1')
    act(() => jest.advanceTimersByTime(BUSY_POLL_MS * 2))
    expect(invalidated).toHaveLength(1)
  } finally {
    jest.useRealTimers()
  }
})

test('a refused Stop says so, and the chat is read again', async () => {
  const { invalidated, wrapper } = setup()
  server.stop = { status: 409, body: { type: 'about:blank', title: 'Conflict', status: 409, code: 'not_running', detail: 'Nothing runs in this chat.', instance: '/x', request_id: 'r' } }
  const stored = conversation([asked], { busy: true })
  const { result } = renderHook(() => useAssistantChat(stored, '/'), { wrapper })
  act(() => result.current.stop())
  await waitFor(() => expect(result.current.thread.error?.code).toBe('stop_failed'))
  expect(result.current.thread.error?.message).toBe('Nothing runs in this chat.')
  expect(server.requests).toContain('POST /api/v1/workspaces/w1/assistant/conversations/c1/stop')
  expect(invalidated).toContainEqual(assistantKeys.status('w1'))
})

test('the open chat is read again when the app comes back to the front', async () => {
  const { wrapper } = setup()
  server.status = { conversation: conversation([asked]), setup: 'ready', can_manage: true, model: 'claude-sonnet-5-5', models: ['claude-sonnet-5-5'] }
  const { result } = renderHook(() => useAssistantStatus(), { wrapper })
  await waitFor(() => expect(result.current.data?.conversation?.messages).toHaveLength(1))
  const reads = () => server.requests.filter((request) => request === 'GET /api/v1/workspaces/w1/assistant/conversation').length
  expect(reads()).toBe(1)
  server.status = { ...server.status, conversation: conversation([asked, answered]) }
  act(() => {
    focusManager.setFocused(false)
    focusManager.setFocused(true)
  })
  await waitFor(() => expect(result.current.data?.conversation?.messages).toHaveLength(2))
  expect(reads()).toBe(2)
  focusManager.setFocused(undefined)
})

test('a message with mentions sends their kinds and ids, and shows them as chips at once', async () => {
  const { wrapper } = setup()
  const stored = conversation([])
  const { result } = renderHook(() => useAssistantChat(stored, '/'), { wrapper })
  const calls = streamed([{ type: 'RUN_STARTED' }, { type: 'RUN_FINISHED' }])
  act(() => void result.current.send('Compare @ENG-1 with @Ada', [{ kind: 'task', id: 't1', label: 'ENG-1' }, { kind: 'person', id: 'u1', label: 'Ada' }]))
  await waitFor(() => expect(result.current.thread.running).toBe(false))
  const body = calls[0] as { context: { description: string; value: string }[] }
  expect(JSON.parse(body.context.find((entry) => entry.description === 'mentions')!.value)).toEqual([
    { kind: 'task', id: 't1', token: 'ENG-1' },
    { kind: 'person', id: 'u1', token: 'Ada' },
  ])
  expect(result.current.thread.messages[0]!.mentions).toEqual([
    { kind: 'task', token: 'ENG-1' },
    { kind: 'person', token: 'Ada' },
  ])
})

test('a busy chat is read every few seconds even when a read brings nothing new, until the run waits', async () => {
  jest.useFakeTimers()
  try {
    const { queryClient, wrapper } = setup()
    // the server answers the same busy chat (between two of its saves) until the run waits for an approval
    const busyChat = conversation([asked], { busy: true })
    server.status = { conversation: busyChat, setup: 'ready', can_manage: true, model: 'claude-sonnet-5-5', models: ['claude-sonnet-5-5'] }
    queryClient.setQueryData(assistantKeys.status('w1'), server.status)
    const reads = () => server.requests.filter((request) => request === 'GET /api/v1/workspaces/w1/assistant/conversation').length
    // what a read answers is settled by its fetch (promises), not by timers
    const settle = async () => {
      for (let i = 0; i < 50; i++) await act(async () => await Promise.resolve())
    }
    const { result } = renderHook(
      () => {
        const status = useAssistantStatus()
        return useAssistantChat(status.data!.conversation!, '/')
      },
      { wrapper },
    )
    await settle()
    const start = reads()
    for (const round of [1, 2, 3]) {
      act(() => jest.advanceTimersByTime(BUSY_POLL_MS))
      await settle()
      expect(reads()).toBe(start + round)
      expect(result.current.thread.running).toBe(true)
    }
    server.status = { ...server.status, conversation: conversation([asked, answered, waiting], { updated_at: '2026-12-14T10:02:00Z' }) }
    act(() => jest.advanceTimersByTime(BUSY_POLL_MS))
    await settle()
    expect(result.current.thread.running).toBe(false)
    expect(result.current.thread.interrupt?.toolCallId).toBe('call-1')
    const done = reads()
    act(() => jest.advanceTimersByTime(BUSY_POLL_MS * 3))
    await settle()
    expect(reads()).toBe(done)
  } finally {
    jest.useRealTimers()
  }
})
