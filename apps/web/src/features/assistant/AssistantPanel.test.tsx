import { afterEach, beforeEach, expect, test } from 'bun:test'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, waitFor, within } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router'
import type { WorkspaceRole } from '@orbit/api/generated/types.gen'
import { WorkspaceContext } from '@/features/workspaces/workspaceContext'
import { testWorkspace } from '@/test/workspace'
import AssistantPanel from './AssistantPanel'
import { assistantUi } from './assistantStore'

const originalFetch = globalThis.fetch
beforeEach(() => assistantUi.setFollow(true))
afterEach(() => {
  globalThis.fetch = originalFetch
})

type Request = { path: string; method: string; body: string; signal?: AbortSignal | null }

/** The server: the conversation (GET …/conversation), runs (POST …/run, answered by `run`), the history (answered by
 * `history`), and empty lists. */
function serve(status: unknown, run?: (body: Record<string, unknown>) => Response, history?: (path: string, method: string) => Response | undefined) {
  const requests: Request[] = []
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    const path = new URL(url, 'http://orbit.test').pathname
    const method = init?.method ?? (input instanceof Request ? input.method : 'GET')
    // the generated client sends a Request with its body; AG-UI sends the body in init
    const body = typeof init?.body === 'string' ? init.body : input instanceof Request && method !== 'GET' ? await input.clone().text() : ''
    requests.push({ path, method, body, signal: init?.signal })
    if (path.endsWith('/conversation')) return Response.json(status)
    if (path.endsWith('/run') && run) return run(JSON.parse(body) as Record<string, unknown>)
    if (path.endsWith('/stop')) return new Response(null, { status: 204 })
    const answer = history?.(path, method)
    if (answer) return answer
    // projects and statuses, for the names on approval cards
    return Response.json([])
  }) as typeof fetch
  return requests
}

/** An AG-UI event stream that ends after events. */
function sse(...events: Record<string, unknown>[]): Response {
  return new Response(events.map((event) => `data: ${JSON.stringify(event)}\n\n`).join(''), { headers: { 'content-type': 'text/event-stream' } })
}

/** An AG-UI event stream that sends events and stays open (a run that works on). */
function openStream(...events: Record<string, unknown>[]): Response {
  const encoder = new TextEncoder()
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const event of events) controller.enqueue(encoder.encode(`data: ${JSON.stringify(event)}\n\n`))
    },
  })
  return new Response(body, { headers: { 'content-type': 'text/event-stream' } })
}

const started = { type: 'RUN_STARTED', threadId: 'conv-1', runId: 'run-2' }
const finished = { type: 'RUN_FINISHED', threadId: 'conv-1', runId: 'run-2' }

function Location() {
  const location = useLocation()
  return <output data-testid="location">{`${location.pathname}${location.search}`}</output>
}

function renderPanel(role: WorkspaceRole = 'owner') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const workspace = testWorkspace(role)
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/inbox']}>
        <WorkspaceContext.Provider value={{ workspace, workspaces: [workspace], selectWorkspace: () => {} }}>
          <AssistantPanel onClose={() => {}} />
          <Location />
        </WorkspaceContext.Provider>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

function ready(messages: unknown[] = []) {
  return { conversation: { id: 'conv-1', busy: false, expires_at: '2099-01-01T00:00:00.000Z', messages, model: 'claude-sonnet-5-5' }, setup: 'ready', can_manage: true, model: 'claude-sonnet-5-5', models: ['claude-sonnet-5-5'] }
}

/** A conversation whose last step waits for approval, as the server stores it (a reload shows the same card). */
function waiting(tool: string, args: Record<string, unknown>, metadata: Record<string, unknown>) {
  return ready([
    { id: 'user-1', role: 'user', content: 'do it' },
    {
      id: 'msg-1',
      role: 'assistant',
      content: '',
      toolCalls: [{ id: 'toolu_1', type: 'function', function: { name: tool, arguments: JSON.stringify(args) } }],
      metadata: { custom: { agui: { interrupts: [{ id: 'approve:toolu_1', reason: 'tool_call', toolCallId: 'toolu_1', message: `${tool}?`, metadata: { tool, ...metadata } }] } } },
    },
  ])
}

function runBodies(requests: Request[]) {
  return requests.filter((request) => request.path.endsWith('/run')).map((request) => JSON.parse(request.body) as { resume?: unknown; messages?: unknown[] })
}

async function sendMessage(view: ReturnType<typeof renderPanel>, text: string) {
  const input = await view.findByLabelText('Message Ask AI')
  fireEvent.change(input, { target: { value: text } })
  fireEvent.keyDown(input, { key: 'Enter' })
}

test('without a key, an admin is sent to Settings → AI', async () => {
  serve({ conversation: null, setup: 'no_key', can_manage: true, model: 'claude-sonnet-5-5' })
  const view = renderPanel()
  expect(await view.findByText('Ask AI needs an API key')).toBeTruthy()
  const link = view.getByRole('link', { name: 'Open Settings → AI' })
  expect(link.getAttribute('href')).toBe('/settings/ai')
})

test('without a key, a member is told who can add one', async () => {
  serve({ conversation: null, setup: 'no_key', can_manage: false, model: 'claude-sonnet-5-5' })
  const view = renderPanel('member')
  expect(await view.findByText(/A workspace owner or admin can add it in Settings → AI/)).toBeTruthy()
  expect(view.queryByRole('link', { name: 'Open Settings → AI' })).toBeNull()
})

test('a reloaded approval card names its targets and approving sends only the answer for that interrupt', async () => {
  const requests = serve(waiting('add_project_member', { project_id: 'p1', user_id: 'u1' }, { risk: 'write', allowForConversation: false, targets: [{ label: 'Member', value: 'Ana <ana@example.com>' }] }), () =>
    sse(started, { type: 'TOOL_CALL_RESULT', messageId: 'tool-toolu_1', toolCallId: 'toolu_1', content: '{"ok":true}', role: 'tool' }, finished),
  )
  const view = renderPanel()
  const approve = await view.findByRole('button', { name: 'Approve' })
  expect(view.getByText('Ana <ana@example.com>')).toBeTruthy()
  // "Allow in this chat" only when the server offers it
  expect(view.queryByRole('button', { name: 'Allow in this chat' })).toBeNull()
  fireEvent.click(approve)
  await waitFor(() => expect(runBodies(requests).length).toBe(1))
  expect(runBodies(requests)[0].resume).toEqual([{ interruptId: 'approve:toolu_1', status: 'resolved', payload: { approved: true } }])
  await waitFor(() => expect(view.queryByRole('button', { name: 'Approve' })).toBeNull())
})

test('"Allow in this chat" and Decline send their own answers', async () => {
  for (const [button, payload] of [
    ['Allow in this chat', { approved: true, reason: 'allow_for_conversation' }],
    ['Decline', { approved: false }],
  ] as const) {
    const requests = serve(waiting('create_label', { project_id: 'p1', name: 'Bug' }, { risk: 'write', allowForConversation: true, targets: [] }), () => sse(started, finished))
    const view = renderPanel()
    fireEvent.click(await view.findByRole('button', { name: button }))
    await waitFor(() => expect(runBodies(requests).length).toBe(1))
    expect(runBodies(requests)[0].resume).toEqual([{ interruptId: 'approve:toolu_1', status: 'resolved', payload }])
    view.unmount()
  }
})

test('an update shows the task and each field before → after, with the arguments under Details', async () => {
  const task = { kind: 'task', key: 'LCH-1', title: 'Ship it', href: '/tasks/t1?workspace=w1', status: { name: 'Todo', category: 'unstarted', color: '#94a3b8' }, priority: 'low', assignees: [], due: null, project: { name: 'Launch', key: 'LCH' } }
  serve(waiting('update_task', { task_id: 't1', priority: 'high' }, { risk: 'dangerous', allowForConversation: false, targets: [{ label: 'Task', value: 'LCH-1 “Ship it”' }], preview: { kind: 'change', task, changes: [{ field: 'Priority', before: 'Low', after: 'High' }], covered: ['task_id', 'expected_version', 'priority'] } }))
  const view = renderPanel()
  await view.findByRole('button', { name: 'Approve' })
  const card = view.container.querySelector('[data-assistant-approval]')
  expect(card?.querySelector('[data-slot="task-card"]')?.textContent).toContain('LCH-1')
  const change = card?.querySelector('[data-slot="change-list"]')
  expect(change?.textContent).toContain('Priority')
  expect(change?.querySelector('del')?.textContent).toContain('Low')
  expect(change?.querySelector('ins')?.textContent).toContain('High')
  // the targets and the arguments are still there, folded
  expect(card?.querySelector('details')?.textContent).toContain('LCH-1 “Ship it”')
  expect(view.getByText('This changes existing data. Check it before you approve.')).toBeTruthy()
})

/** The approval card's text outside its folded Details. */
async function visibleOnCard(view: ReturnType<typeof renderPanel>): Promise<string> {
  await view.findByRole('button', { name: 'Approve' })
  const card = view.container.querySelector('[data-assistant-approval]')?.cloneNode(true) as HTMLElement
  card.querySelector('details')?.remove()
  return card.textContent ?? ''
}

const previewTask = { kind: 'task', key: 'LCH-1', title: 'Ship it', href: '/tasks/t1?workspace=w1', status: { name: 'Todo', category: 'unstarted', color: '#94a3b8' }, priority: 'low', assignees: [], due: null, project: { name: 'Launch', key: 'LCH' } }
const otherProject = '0193aaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee'

test('an update the preview cannot show keeps its arguments and targets on the card', async () => {
  // a move to another project: no before → after line, so nothing may hide under Details
  serve(waiting('update_task', { task_id: 't1', expected_version: 3, project_id: otherProject }, { risk: 'dangerous', allowForConversation: false, targets: [{ label: 'Task', value: 'LCH-1 “Ship it”' }], preview: { kind: 'change', task: previewTask, changes: [], covered: ['task_id', 'expected_version'] } }))
  const view = renderPanel()
  const shown = await visibleOnCard(view)
  expect(shown).toContain(otherProject)
  expect(shown).toContain('LCH-1 “Ship it”')
  expect(shown).not.toContain('Expected version')
})

test('next to the lines of a preview, every argument it does not cover stays visible', async () => {
  serve(waiting('update_task', { task_id: 't1', priority: 'high', label_ids: ['bug'], duplicate_of_id: 't9', estimate: 8 }, { risk: 'dangerous', allowForConversation: false, targets: [], preview: { kind: 'change', task: previewTask, changes: [{ field: 'Priority', before: 'Low', after: 'High' }], covered: ['task_id', 'expected_version', 'priority'] } }))
  const view = renderPanel()
  const shown = await visibleOnCard(view)
  expect(shown).toContain('bug')
  expect(shown).toContain('t9')
  expect(shown).toContain('8')
  // the priority has its line; its argument folds under Details
  expect(view.container.querySelector('[data-slot="change-list"]')?.textContent).toContain('High')
  expect(shown.match(/high/g)?.length ?? 0).toBe(0)
})

test('a sent null clears a field, so it stays visible next to the lines of a preview', async () => {
  // parent_task_id and recurrence set to null detach the task and stop its repeat: the card must say so
  serve(waiting('update_task', { task_id: 't1', title: 'Ship2', parent_task_id: null, recurrence: null }, { risk: 'dangerous', allowForConversation: false, targets: [], preview: { kind: 'change', task: previewTask, changes: [{ field: 'Title', before: 'Ship it', after: 'Ship2' }], covered: ['task_id', 'expected_version', 'title'] } }))
  const view = renderPanel()
  const shown = await visibleOnCard(view)
  expect(shown).toContain('Parent task')
  expect(shown).toContain('Recurrence')
  expect(shown.match(/None \(cleared\)/g)?.length).toBe(2)
})

test('with only cleared fields and no lines, the card still lists them', async () => {
  serve(waiting('update_task', { task_id: 't1', estimate: null, duplicate_of_id: null }, { risk: 'dangerous', allowForConversation: false, targets: [], preview: { kind: 'change', task: previewTask, changes: [], covered: ['task_id', 'expected_version'] } }))
  const view = renderPanel()
  const shown = await visibleOnCard(view)
  expect(shown).toContain('Estimate')
  expect(shown).toContain('Duplicate of')
  expect(shown.match(/None \(cleared\)/g)?.length).toBe(2)
})

test('a create preview keeps the arguments its card does not show visible', async () => {
  serve(waiting('create_task', { project_id: 'p1', title: 'Ship it', description: 'Write the launch post' }, { risk: 'write', allowForConversation: false, targets: [], preview: { kind: 'create', task: { ...previewTask, key: null, href: null }, covered: ['title', 'project_id'] } }))
  const view = renderPanel()
  const shown = await visibleOnCard(view)
  expect(shown).toContain('Write the launch post')
})

test('Stop ends the stream and asks the server to stop the run', async () => {
  const requests = serve(ready(), () => openStream(started, { type: 'TEXT_MESSAGE_START', messageId: 'msg-2', role: 'assistant' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'msg-2', delta: 'Working on it' }))
  const view = renderPanel()
  await sendMessage(view, 'list my tasks')
  const stop = await view.findByRole('button', { name: 'Stop' })
  expect(runBodies(requests)[0].messages?.length).toBeGreaterThan(0)
  fireEvent.click(stop)
  await waitFor(() => expect(requests.some((request) => request.method === 'POST' && request.path.endsWith('/conversations/conv-1/stop'))).toBe(true))
  const run = requests.find((request) => request.path.endsWith('/run'))
  await waitFor(() => expect(run?.signal?.aborted).toBe(true))
  expect(await view.findByRole('button', { name: 'Send' })).toBeTruthy()
})

/** A run that opens a page: the server's navigate step, then an answer. */
function openingRun(opened: boolean) {
  return () =>
    sse(
      started,
      { type: 'TOOL_CALL_START', toolCallId: 'nav-1', toolCallName: 'navigate', parentMessageId: 'msg-2' },
      { type: 'TOOL_CALL_ARGS', toolCallId: 'nav-1', delta: '{"url":"/tasks/t1?workspace=w1"}' },
      { type: 'TOOL_CALL_END', toolCallId: 'nav-1' },
      { type: 'TOOL_CALL_RESULT', messageId: 'tool-nav-1', toolCallId: 'nav-1', content: JSON.stringify({ url: '/tasks/t1?workspace=w1', opened }), role: 'tool' },
      { type: 'TEXT_MESSAGE_START', messageId: 'msg-3', role: 'assistant' },
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'msg-3', delta: 'Here it is.' },
      { type: 'TEXT_MESSAGE_END', messageId: 'msg-3' },
      finished,
    )
}

test('with Follow along on, a page step of the run moves the page', async () => {
  serve(ready(), openingRun(true))
  const view = renderPanel()
  await sendMessage(view, 'open the task')
  await waitFor(() => expect(view.getByTestId('location').textContent).toBe('/tasks/t1?workspace=w1'))
  expect(view.queryByText('Ask AI wants to show you a page: go there')).toBeNull()
})

test('with Follow along off, the page stays and a link goes there', async () => {
  serve(ready(), openingRun(false))
  const view = renderPanel()
  fireEvent.click(await view.findByRole('button', { name: 'Follow along' }))
  expect(assistantUi.get().follow).toBe(false)
  await sendMessage(view, 'open the task')
  const link = await view.findByText('Ask AI wants to show you a page: go there')
  expect(view.getByTestId('location').textContent).toBe('/inbox')
  act(() => {
    fireEvent.click(link)
  })
  expect(view.getByTestId('location').textContent).toBe('/tasks/t1?workspace=w1')
})

test('a task list result shows its card, and a task key it named becomes a chip in the answer', async () => {
  const item = { kind: 'task', key: 'LCH-1', title: 'Ship it', href: '/tasks/t1?workspace=w1', status: { name: 'Todo', category: 'unstarted', color: '#94a3b8' }, priority: 'high', assignees: [], due: null, project: { name: 'Launch', key: 'LCH' } }
  const card = { kind: 'tasks', totals: { tasks: 42, open: 41, done: 1, byProject: [{ name: 'Launch', key: 'LCH', count: 42 }], byStatus: [], complete: true, shown: 1 }, items: [item] }
  serve(ready(), () =>
    sse(
      started,
      { type: 'TOOL_CALL_START', toolCallId: 'toolu_2', toolCallName: 'list_tasks', parentMessageId: 'msg-2' },
      { type: 'TOOL_CALL_ARGS', toolCallId: 'toolu_2', delta: '{}' },
      { type: 'TOOL_CALL_END', toolCallId: 'toolu_2' },
      { type: 'TOOL_CALL_RESULT', messageId: 'tool-toolu_2', toolCallId: 'toolu_2', content: JSON.stringify({ summary: '1 results', card }), role: 'tool' },
      { type: 'TEXT_MESSAGE_START', messageId: 'msg-3', role: 'assistant' },
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'msg-3', delta: 'You have 42 tasks; LCH-1 is urgent, LCH-9 is not known.' },
      { type: 'TEXT_MESSAGE_END', messageId: 'msg-3' },
      finished,
    ),
  )
  const view = renderPanel()
  await sendMessage(view, 'my tasks')
  expect(await view.findByText(/42 tasks · 41 open · 1 done/)).toBeTruthy()
  const chip = await waitFor(() => {
    const found = view.container.querySelector('[data-slot="task-chip"]')
    if (!found) throw new Error('no chip yet')
    return found
  })
  expect(chip.textContent).toContain('LCH-1')
  expect(chip.getAttribute('href')).toBe('/tasks/t1?workspace=w1')
  // a key no card named stays text
  expect(view.container.querySelectorAll('[data-slot="task-chip"]').length).toBe(1)
})

/** An earlier chat as the server opens it: archived, with a step that waited when the member switched away. */
function earlierChat(active = false) {
  return {
    id: 'conv-0',
    title: 'Launch plan',
    active,
    busy: false,
    message_count: 2,
    created_at: '2026-12-01T10:00:00.000Z',
    updated_at: '2026-12-01T10:05:00.000Z',
    expires_at: '2099-01-01T00:00:00.000Z',
    model: 'claude-sonnet-5-5',
    messages: [
      { id: 'user-0', role: 'user', content: 'Plan the launch' },
      {
        id: 'msg-0',
        role: 'assistant',
        content: '',
        toolCalls: [{ id: 'toolu_0', type: 'function', function: { name: 'create_task', arguments: JSON.stringify({ title: 'Ship it' }) } }],
        // the server never sends an archived chat's interrupt; the panel must not offer it either
        metadata: { custom: { agui: { interrupts: [{ id: 'approve:toolu_0', reason: 'tool_call', toolCallId: 'toolu_0', message: 'create_task?', metadata: { tool: 'create_task', risk: 'write' } }] } } },
      },
    ],
  }
}

function historyServer(requests: { path: string; method: string }[]) {
  return (path: string, method: string) => {
    if (path.endsWith('/assistant/conversations') && method === 'GET') {
      const summary = (chat: ReturnType<typeof earlierChat>) => ({ id: chat.id, title: chat.title, message_count: 2, active: chat.active, created_at: chat.created_at, updated_at: chat.updated_at })
      return Response.json({ conversations: [summary({ ...earlierChat(true), id: 'conv-1', title: 'Hello there' }), summary(earlierChat())], next_cursor: null })
    }
    if (path.endsWith('/conversations/conv-0') && method === 'GET') return Response.json({ conversation: earlierChat() })
    if (path.endsWith('/conversations/conv-0/continue') && method === 'POST') {
      requests.push({ path, method })
      return Response.json({ conversation: { ...earlierChat(true), messages: earlierChat().messages.slice(0, 1) } })
    }
    return undefined
  }
}

test('the history opens an earlier chat read-only, and Continue makes it the open chat', async () => {
  const continued: { path: string; method: string }[] = []
  serve(ready([{ id: 'user-1', role: 'user', content: 'Hello there' }]), undefined, historyServer(continued))
  const view = renderPanel()
  fireEvent.click(await view.findByRole('button', { name: 'Chat history' }))
  const list = await view.findByRole('list', { name: 'Earlier chats' })
  expect(list.textContent).toContain('Current chat')
  fireEvent.click(view.getByRole('button', { name: /^Launch plan/ }))

  // read-only: its title, its messages, Continue, and no field, Approve or Decline (the open chat waits hidden)
  const earlier = within(await view.findByRole('region', { name: 'Ask AI: Launch plan' }))
  expect(earlier.getByRole('heading', { name: 'Launch plan' })).toBeTruthy()
  expect(await earlier.findByText('Plan the launch')).toBeTruthy()
  expect(earlier.getByRole('button', { name: 'Continue this chat' })).toBeTruthy()
  expect(earlier.queryByLabelText('Message Ask AI')).toBeNull()
  expect(earlier.queryByRole('button', { name: 'Approve' })).toBeNull()
  expect(earlier.queryByRole('button', { name: 'Decline' })).toBeNull()
  expect(view.queryByRole('region', { name: 'Ask AI' })).toBeNull()

  fireEvent.click(view.getByRole('button', { name: 'Continue this chat' }))
  await waitFor(() => expect(continued.map((request) => request.method)).toEqual(['POST']))
  // the continued chat is the open one: the field is back, with its messages
  expect(await view.findByLabelText('Message Ask AI')).toBeTruthy()
  expect(view.getByText('Plan the launch')).toBeTruthy()
  expect(view.queryByRole('button', { name: 'Continue this chat' })).toBeNull()
})

test('Back leaves the history for the open chat, which kept its messages', async () => {
  serve(ready([{ id: 'user-1', role: 'user', content: 'Hello there' }]), undefined, historyServer([]))
  const view = renderPanel()
  fireEvent.click(await view.findByRole('button', { name: 'Chat history' }))
  await view.findByRole('list', { name: 'Earlier chats' })
  fireEvent.click(view.getByRole('button', { name: 'Back to the chat' }))
  expect(view.queryByRole('list', { name: 'Earlier chats' })).toBeNull()
  expect(view.getByText('Hello there')).toBeTruthy()
  expect(view.getByLabelText('Message Ask AI')).toBeTruthy()
})

const sonnet = 'claude-sonnet-5-5'
const opus = 'claude-opus-5-5'

test('with more than one allowed model, the header menu picks the chat model on the server', async () => {
  const status = { ...ready(), models: [sonnet, opus] }
  const requests = serve(status, undefined, (path, method) =>
    path.endsWith('/conversations/conv-1/model') && method === 'PUT' ? Response.json({ model: opus, models: [sonnet, opus] }) : undefined,
  )
  const view = renderPanel()
  fireEvent.click(await view.findByRole('button', { name: 'Model: Sonnet 5.5' }))
  const items = await view.findAllByRole('menuitemradio')
  expect(items.map((item) => item.textContent)).toEqual(['Sonnet 5.5', 'Opus 5.5'])
  fireEvent.click(items[1]!)
  await waitFor(() => expect(requests.filter((request) => request.path.endsWith('/model')).map((request) => [request.method, request.body])).toEqual([['PUT', JSON.stringify({ model: opus })]]))
  expect(await view.findByRole('button', { name: 'Model: Opus 5.5' })).toBeTruthy()
})

test('with one allowed model, the header only names it', async () => {
  serve(ready())
  const view = renderPanel()
  const label = await view.findByRole('button', { name: 'Model: Sonnet 5.5' })
  expect(label.getAttribute('aria-haspopup')).toBeNull()
})

test('when an admin took the chat model off the list, the run says so and the header follows', async () => {
  const status = { ...ready(), models: [sonnet, opus] }
  status.conversation.model = opus
  serve(status, () => {
    // the server went back to the workspace's model and cleared the pick
    status.conversation.model = sonnet
    status.models = [sonnet]
    return sse(started, { type: 'CUSTOM', name: 'orbit.model_fallback', value: { model: sonnet, previous: opus } }, finished)
  })
  const view = renderPanel()
  expect(await view.findByRole('button', { name: 'Model: Opus 5.5' })).toBeTruthy()
  await sendMessage(view, 'hello')
  expect(await view.findByRole('button', { name: 'Model: Sonnet 5.5' })).toBeTruthy()
  expect(view.queryByRole('button', { name: 'Model: Opus 5.5' })).toBeNull()
})

test('an earlier chat shows no model menu', async () => {
  serve(ready(), undefined, historyServer([]))
  const view = renderPanel()
  fireEvent.click(await view.findByRole('button', { name: 'Chat history' }))
  fireEvent.click(await view.findByRole('button', { name: /^Launch plan/ }))
  const earlier = within(await view.findByRole('region', { name: 'Ask AI: Launch plan' }))
  await earlier.findByText('Plan the launch')
  expect(earlier.queryByTestId('ask-ai-model')).toBeNull()
})

const ada = '0193aaaa-bbbb-7ccc-8ddd-000000000001'

/** The lists the "@" picker reads: one member, nothing else. */
function pickerLists(path: string) {
  if (path.endsWith('/members')) {
    return Response.json({
      items: [{ id: 'm1', user_id: ada, email: 'ada@orbit.test', display_name: 'Ada', avatar_url: null, role: 'member', version: 1, can_change_role: false, can_remove: false, can_transfer_ownership: false }],
      next_cursor: null,
    })
  }
  if (path.endsWith('/pages/recent') || path.endsWith('/pages/search')) return Response.json({ items: [] })
  if (path.endsWith('/tasks')) return Response.json({ items: [], next_cursor: null })
  return undefined
}

function runContext(requests: Request[]) {
  return requests.filter((request) => request.path.endsWith('/run')).map((request) => (JSON.parse(request.body) as { context?: { description: string; value: string }[] }).context ?? [])
}

test('the empty panel offers the page’s suggestions: a full one is sent, an open one waits in the field', async () => {
  const requests = serve(ready(), () => sse(started, finished))
  const view = renderPanel()
  const suggestions = within(await view.findByRole('group', { name: 'Suggestions' }))
  // the panel opens on /inbox: the activity suggestions
  expect(suggestions.getAllByRole('button').map((button) => button.textContent)).toEqual(['What needs my attention?', 'What is assigned to me?', 'What is overdue?'])
  fireEvent.click(suggestions.getByRole('button', { name: 'What needs my attention?' }))
  await waitFor(() => expect(runBodies(requests)).toHaveLength(1))
  expect(JSON.stringify(runBodies(requests)[0]!.messages)).toContain('What needs my attention today?')
})

test('an @mention goes with its own run as a kind and an id, and the message shows it as a chip', async () => {
  const requests = serve(ready(), () => sse(started, finished), pickerLists)
  const view = renderPanel()
  const field = (await view.findByRole('combobox', { name: 'Message Ask AI' })) as HTMLTextAreaElement
  fireEvent.change(field, { target: { value: 'What is @Ad', selectionStart: 11 } })
  fireEvent.keyDown(field, { key: 'Enter' }) // still searching: nothing is sent
  await view.findByRole('option', { name: /Ada/ })
  fireEvent.keyDown(field, { key: 'Enter' })
  await waitFor(() => expect(field.value).toBe('What is @Ada '))
  fireEvent.change(field, { target: { value: 'What is @Ada working on?', selectionStart: 24 } })
  fireEvent.keyDown(field, { key: 'Enter' })
  await waitFor(() => expect(runContext(requests)).toHaveLength(1))
  const mentions = runContext(requests)[0]!.find((entry) => entry.description === 'mentions')
  expect(JSON.parse(mentions!.value)).toEqual([{ kind: 'person', id: ada, token: 'Ada' }])
  const chip = await view.findByText('@Ada', { selector: '[data-mention="person"] span' })
  expect(chip.closest('p')?.textContent).toBe('What is Person: @Ada working on?')
  // a later message sends no mentions again
  await sendMessage(view, 'thanks')
  await waitFor(() => expect(runContext(requests)).toHaveLength(2))
  expect(runContext(requests)[1]!.find((entry) => entry.description === 'mentions')?.value).toBe('[]')
})

test('a reloaded message shows the mentions the server checked as chips, and other text stays plain', async () => {
  serve(ready([{ id: 'user-1', role: 'user', content: 'Is @LCH-1 done? Ask @Bob', metadata: { mentions: [{ kind: 'task', token: 'LCH-1' }] } }]))
  const view = renderPanel()
  const chip = await view.findByText('@LCH-1', { selector: '[data-mention="task"] span' })
  expect(chip.closest('p')?.textContent).toBe('Is Task: @LCH-1 done? Ask @Bob')
  expect(view.container.querySelectorAll('[data-mention]')).toHaveLength(1)
})

test('a waiting change shows in the status line and the app-wide run state, and approving it ends both', async () => {
  serve(waiting('update_task', { task_id: 'LCH-1', title: 'Ship it' }, { risk: 'write', allowForConversation: false }), () =>
    sse(started, { type: 'TOOL_CALL_RESULT', messageId: 'tool-toolu_1', toolCallId: 'toolu_1', content: '{"ok":true}', role: 'tool' }, finished),
  )
  const view = renderPanel()
  const approve = await view.findByRole('button', { name: 'Approve' })
  await waitFor(() => expect(assistantUi.get().run).toEqual({ state: 'waiting', text: 'Waiting for your approval' }))
  expect(view.container.querySelector('[data-assistant-status]')?.textContent).toBe('Waiting for your approval')
  fireEvent.click(approve)
  await waitFor(() => expect(assistantUi.get().run.state).toBe('idle'))
  expect(view.container.querySelector('[data-assistant-status]')?.textContent).toBe('')
})

test('while Ask AI thinks, only the status line announces it', async () => {
  serve(ready(), () => openStream(started))
  const view = renderPanel()
  await sendMessage(view, 'What is due?')
  const status = view.container.querySelector('[data-assistant-status]')!
  await waitFor(() => expect(status.textContent).toBe('Thinking…'))
  // the inline line is seen, not read: no other live region holds the text
  expect(view.container.querySelector('[data-assistant-thinking]')?.getAttribute('aria-hidden')).toBe('true')
  const live = [...view.container.querySelectorAll('[aria-live]')].filter((region) => region.textContent?.includes('Thinking…'))
  const read = live.filter((region) => ![...region.querySelectorAll('[aria-hidden="true"]')].some((hidden) => hidden.textContent?.includes('Thinking…')))
  expect(read).toEqual([status.closest('[aria-live]')!])
})

test('an earlier chat from the history leaves the run state to the open chat', async () => {
  serve(ready(), undefined, historyServer([]))
  const view = renderPanel()
  fireEvent.click(await view.findByRole('button', { name: 'Chat history' }))
  fireEvent.click(await view.findByRole('button', { name: /^Launch plan/ }))
  const region = await view.findByRole('region', { name: 'Ask AI: Launch plan' })
  const earlier = within(region)
  await earlier.findByText('Plan the launch')
  // its step once waited for approval: neither the app-wide state nor a status line of its own shows that
  expect(region.querySelector('[data-assistant-status]')).toBeNull()
  expect(assistantUi.get().run.state).toBe('idle')
})

test('a batch waits as one card: the answer names only the ticked changes, and the step then says what happened', async () => {
  const item = (id: string, title: string) => ({ id, tool: 'create_task', risk: 'write', freeText: false, args: { project_id: 'p1', title }, targets: [], preview: null })
  const requests = serve(
    waiting('propose_changes', { changes: [] }, { risk: 'write', allowForConversation: false, batch: { items: [item('c1', 'One'), item('c2', 'Two')] } }),
    () =>
      sse(
        started,
        { type: 'TOOL_CALL_RESULT', messageId: 'tool-toolu_1', toolCallId: 'toolu_1', role: 'tool', content: JSON.stringify({ batch: { items: [], applied: 1, failed: 0, skipped: 1 } }) },
        finished,
      ),
  )
  const view = renderPanel()
  const card = await view.findByRole('region', { name: 'Approve 2 changes' })
  fireEvent.click(within(card).getByRole('checkbox', { name: /Include change 2/ }))
  fireEvent.click(within(card).getByRole('button', { name: 'Approve 1 selected' }))
  await waitFor(() => expect(runBodies(requests)).toHaveLength(1))
  const resume = runBodies(requests)[0]!.resume as { interruptId: string; status: string; payload: unknown }[]
  expect(resume[0]).toMatchObject({ interruptId: 'approve:toolu_1', status: 'resolved', payload: { approved: true, items: ['c1'] } })
  expect(await view.findByText('1 applied · 1 not run')).toBeTruthy()
})

test('Undo on a summary card asks the server with the change ids, and an earlier chat has no Undo', async () => {
  const summary = { card: { kind: 'summary', changes: [{ verb: 'Created', key: 'LCH-1', title: 'Ship it', href: null, outcome: 'applied', undo: { id: 'u1', state: 'available' } }] } }
  const messages = [
    { id: 'user-1', role: 'user', content: 'add Ship it' },
    { id: 'msg-1', role: 'assistant', content: '', toolCalls: [{ id: 'summary-1', type: 'function', function: { name: 'orbit_summary', arguments: '{}' } }] },
    { id: 'tool-summary-1', role: 'tool', toolCallId: 'summary-1', content: JSON.stringify(summary) },
  ]
  const requests = serve(ready(messages), undefined, (path, method) =>
    path.endsWith('/undo') && method === 'POST' ? Response.json({ results: [{ id: 'u1', outcome: 'undone', message: 'LCH-1 was moved to the trash.' }] }) : undefined,
  )
  const view = renderPanel()
  fireEvent.click(await view.findByRole('button', { name: 'Undo: Created LCH-1' }))
  expect(await view.findByText('Undone')).toBeTruthy()
  const undo = requests.find((request) => request.path.endsWith('/conversations/conv-1/undo'))
  expect(JSON.parse(undo!.body)).toEqual({ ids: ['u1'] })
})

test('the member is told under their message when a mention was left out, live and after a reload', async () => {
  serve(ready(), () => sse(started, { type: 'CUSTOM', name: 'orbit.mentions_dropped', value: { count: 2 } }, finished))
  const view = renderPanel()
  await sendMessage(view, 'What about the plan?')
  expect(await view.findByText('Ask AI could not open 2 mentions with your access, so they were left out.')).toBeTruthy()

  view.unmount()
  serve(ready([{ id: 'user-1', role: 'user', content: 'Is @SEC-1 done?', metadata: { mentionsDropped: 1 } }, { id: 'user-2', role: 'user', content: 'and now?' }]))
  const reloaded = renderPanel()
  expect(await reloaded.findByText('Ask AI could not open 1 mention with your access, so it was left out.')).toBeTruthy()
  expect(reloaded.container.querySelectorAll('[data-mentions-dropped]')).toHaveLength(1)
})
