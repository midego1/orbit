import { describe, expect, test } from 'bun:test'

import {
  appRoute,
  applyEvent,
  callOutcome,
  deriveRun,
  droppedNote,
  EMPTY_THREAD,
  fromStored,
  isOpenPrompt,
  runBody,
  sseParser,
  suggestionsFor,
  waitingBatch,
  webPage,
  withAnswer,
  withUserMessage,
  type CallPart,
  type Thread,
} from './assistant'

const interrupt = {
  id: 'approve:call-2:n1',
  reason: 'tool_call',
  toolCallId: 'call-2',
  message: 'Update task',
  expiresAt: '2026-12-14T12:00:00Z',
  metadata: { tool: 'update_task', risk: 'dangerous', allowForConversation: false, targets: [{ label: 'Task', value: 'LCH-1' }] },
}

const stored = [
  { id: 'user-1', role: 'user', content: 'What is assigned to me?', metadata: { mentionsDropped: 2, mentions: [{ kind: 'person', token: 'Ada' }, { kind: 'script', token: 'x' }] } },
  { id: 'msg-1', role: 'assistant', content: 'Let me look.', toolCalls: [{ id: 'call-1', type: 'function', function: { name: 'list_tasks', arguments: '{"assignee":"me"}' } }] },
  { id: 'tool-call-1', role: 'tool', toolCallId: 'call-1', content: '{"items":[]}' },
  {
    id: 'msg-2',
    role: 'assistant',
    content: '',
    toolCalls: [{ id: 'call-2', type: 'function', function: { name: 'update_task', arguments: '{"task_id":"LCH-1","priority":"high"}' } }],
    metadata: { custom: { agui: { interrupts: [interrupt] } } },
  },
]

function events(thread: Thread, list: Record<string, unknown>[]): Thread {
  return list.reduce(applyEvent, thread)
}

function call(thread: Thread, id: string): CallPart {
  for (const message of thread.messages) for (const part of message.parts) if (part.kind === 'call' && part.id === id) return part
  throw new Error(`no call ${id}`)
}

describe('fromStored', () => {
  test('messages, tool calls with their results, and the waiting approval', () => {
    const thread = fromStored(stored)
    expect(thread.messages.map((message) => [message.id, message.role])).toEqual([
      ['user-1', 'user'],
      ['msg-1', 'assistant'],
      ['msg-2', 'assistant'],
    ])
    expect(thread.messages[0]!.mentionsDropped).toBe(2)
    // only the kinds Orbit has: the chips of the message
    expect(thread.messages[0]!.mentions).toEqual([{ kind: 'person', token: 'Ada' }])
    expect(thread.messages[1]!.parts[0]).toEqual({ kind: 'text', text: 'Let me look.' })
    expect(call(thread, 'call-1')).toMatchObject({ tool: 'list_tasks', args: { assignee: 'me' }, result: '{"items":[]}' })
    expect(call(thread, 'call-2').result).toBeUndefined()
    expect(thread.interrupt?.id).toBe('approve:call-2:n1')
    expect(thread.interrupt?.metadata.risk).toBe('dangerous')
    expect(thread.running).toBe(false)
  })

  test('bad entries are left out, and broken arguments read as none', () => {
    const thread = fromStored([
      { id: 'a', role: 'assistant', content: '', toolCalls: [null, { id: 'c', function: { name: 'get_task', arguments: '{oops' } }] },
      { id: 'b', role: 'system', content: 'ignored' },
      { id: 'tool-x', role: 'tool', toolCallId: 'unknown', content: '{}' },
      { id: 'd', role: 'assistant', content: '', toolCalls: [], metadata: { custom: { agui: { interrupts: [{ id: 'no call id' }] } } } },
    ])
    expect(thread.messages).toHaveLength(2)
    expect(call(thread, 'c').args).toEqual({})
    expect(thread.interrupt).toBeNull()
  })
})

describe('applyEvent', () => {
  test('a run streams text, a step and its result into one answer', () => {
    const thread = events(withUserMessage(EMPTY_THREAD, 'u1', 'Hi'), [
      { type: 'RUN_STARTED', threadId: 't', runId: 'r' },
      { type: 'TEXT_MESSAGE_START', messageId: 'm1', role: 'assistant' },
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'Look' },
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'ing.' },
      { type: 'TEXT_MESSAGE_END', messageId: 'm1' },
      { type: 'TOOL_CALL_START', toolCallId: 'c1', toolCallName: 'get_task', parentMessageId: 'm1' },
      { type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: '{"task_id":' },
      { type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: '"LCH-1"}' },
      { type: 'TOOL_CALL_END', toolCallId: 'c1' },
    ])
    expect(thread.running).toBe(true)
    expect(deriveRun(thread)).toEqual({ state: 'thinking', text: 'Reading LCH-1…' })
    const done = events(thread, [
      { type: 'TOOL_CALL_RESULT', messageId: 'tool-c1', toolCallId: 'c1', content: '{"title":"Launch"}', role: 'tool' },
      { type: 'TEXT_MESSAGE_START', messageId: 'm1', role: 'assistant' },
      { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'Done.' },
      { type: 'RUN_FINISHED', threadId: 't', runId: 'r' },
    ])
    const answer = done.messages[1]!
    expect(answer.parts.map((part) => (part.kind === 'text' ? part.text : part.tool))).toEqual(['Looking.', 'get_task', 'Done.'])
    expect(call(done, 'c1')).toMatchObject({ args: { task_id: 'LCH-1' }, result: '{"title":"Launch"}' })
    expect(done.running).toBe(false)
    expect(deriveRun(done).state).toBe('idle')
  })

  test('a run that pauses for approval keeps the interrupt; the answer and the resumed run settle it', () => {
    const paused = events(EMPTY_THREAD, [
      { type: 'RUN_STARTED' },
      { type: 'TOOL_CALL_START', toolCallId: 'call-2', toolCallName: 'update_task', parentMessageId: 'm' },
      { type: 'TOOL_CALL_ARGS', toolCallId: 'call-2', delta: '{"task_id":"LCH-1"}' },
      { type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts: [interrupt] } },
    ])
    expect(paused.interrupt?.toolCallId).toBe('call-2')
    expect(callOutcome(call(paused, 'call-2'), paused)).toBe('waiting')
    expect(deriveRun(paused)).toEqual({ state: 'waiting', text: 'Waiting for your approval' })

    const approved = { ...withAnswer(paused, true), running: true }
    expect(approved.interrupt).toBeNull()
    expect(callOutcome(call(approved, 'call-2'), approved)).toBe('running')
    expect(deriveRun(approved)).toEqual({ state: 'changing', text: 'Changing LCH-1…' })
    const finished = events(approved, [{ type: 'TOOL_CALL_RESULT', toolCallId: 'call-2', content: '{"key":"LCH-1"}' }, { type: 'RUN_FINISHED' }])
    expect(callOutcome(call(finished, 'call-2'), finished)).toBe('done')

    const declined = withAnswer(paused, false)
    expect(callOutcome(call(declined, 'call-2'), declined)).toBe('declined')
  })

  test('an error ends the run with the server’s words and code', () => {
    const thread = events(EMPTY_THREAD, [{ type: 'RUN_STARTED' }, { type: 'RUN_ERROR', message: 'This conversation has ended.', code: 'conversation_gone' }])
    expect(thread.running).toBe(false)
    expect(thread.error).toEqual({ message: 'This conversation has ended.', code: 'conversation_gone' })
    expect(applyEvent(EMPTY_THREAD, { type: 'RUN_ERROR' }).error?.message).toBe('Ask AI stopped with an error.')
  })

  test('the dropped-mentions event marks the member’s last message; the model fallback is kept', () => {
    const thread = events(withUserMessage(withUserMessage(EMPTY_THREAD, 'u1', 'a'), 'u2', 'b'), [
      { type: 'RUN_STARTED' },
      { type: 'CUSTOM', name: 'orbit.mentions_dropped', value: { count: 3 } },
      { type: 'CUSTOM', name: 'orbit.model_fallback', value: { model: 'claude-sonnet-5-5', previous: 'claude-opus-5-5' } },
      { type: 'CUSTOM', name: 'orbit.mentions_dropped', value: { count: 'many' } },
      { type: 'CUSTOM', name: 'something.else', value: {} },
    ])
    expect(thread.messages.map((message) => message.mentionsDropped)).toEqual([0, 3])
    expect(thread.fallback).toEqual({ model: 'claude-sonnet-5-5', previous: 'claude-opus-5-5' })
    expect(droppedNote(1)).toBe('Ask AI could not open 1 mention with your access, so it was left out.')
    expect(droppedNote(3)).toBe('Ask AI could not open 3 mentions with your access, so they were left out.')
  })
})

describe('callOutcome', () => {
  const base = { interrupt: null, answers: {}, running: false }
  const of = (result: string | undefined, thread = base) => callOutcome({ kind: 'call', id: 'c', tool: 'update_task', argsText: '{}', args: {}, result }, thread)
  test('from the result the server sent', () => {
    expect(of('{"declined":true}')).toBe('declined')
    expect(of('{"expired":true}')).toBe('skipped')
    expect(of('{"skipped":true}')).toBe('skipped')
    expect(of('{"error":"Not allowed"}')).toBe('failed')
    expect(of('{"key":"LCH-1"}')).toBe('done')
    expect(of('plain text')).toBe('done')
  })
  test('without a result: running while the run goes on, else not done', () => {
    expect(of(undefined, { ...base, running: true })).toBe('running')
    expect(of(undefined)).toBe('skipped')
  })
})

test('a batch is read from the waiting interrupt only', () => {
  const batch = { items: [{ id: 'i1', tool: 'create_task', risk: 'write', args: { title: 'A' }, freeText: false }] }
  expect(waitingBatch({ id: 'x', toolCallId: 'c', message: '', expiresAt: '', metadata: { batch } })?.map((item) => item.id)).toEqual(['i1'])
  expect(waitingBatch({ id: 'x', toolCallId: 'c', message: '', expiresAt: '', metadata: {} })).toBeNull()
  expect(waitingBatch(null)).toBeNull()
})

describe('sseParser', () => {
  test('events split across chunks, keep-alives and CRLF', () => {
    const seen: unknown[] = []
    const parser = sseParser((event) => seen.push(event))
    parser.push(': keep-alive\n\ndata: {"type":"RUN_')
    parser.push('STARTED"}\r\n\r\ndata: {"type":"TEXT_MESSAGE_CONTENT","delta":"a\\nb"}\n')
    expect(seen).toEqual([{ type: 'RUN_STARTED' }])
    parser.push('\ndata: not json\n\ndata: [1]\n\ndata: {"type":"RUN_FINISHED"}')
    parser.end()
    expect(seen).toEqual([{ type: 'RUN_STARTED' }, { type: 'TEXT_MESSAGE_CONTENT', delta: 'a\nb' }, { type: 'RUN_FINISHED' }])
  })
})

describe('runBody', () => {
  test('a new message: its text, the page, Follow along off, no mentions', () => {
    const body = runBody('conv', 'run', '/tasks/abc', { message: { id: 'u1', text: 'Hi' } })
    expect(body).toMatchObject({ threadId: 'conv', runId: 'run', messages: [{ id: 'u1', role: 'user', content: 'Hi' }] })
    expect(body.context).toEqual([
      { description: 'page', value: '/tasks/abc' },
      { description: 'followAlong', value: 'off' },
      { description: 'mentions', value: '[]' },
    ])
    expect('resume' in body).toBe(false)
  })
  test('a message with mentions sends them as the composer serialized them; an answer sends none', () => {
    const mentions = JSON.stringify([{ kind: 'task', id: 't1', token: 'ENG-1' }])
    expect(runBody('conv', 'run', '/', { message: { id: 'u1', text: 'See @ENG-1', mentions } }).context[2]).toEqual({ description: 'mentions', value: mentions })
    expect(runBody('conv', 'run', '/', { answer: { interruptId: 'i', approved: false } }).context[2]).toEqual({ description: 'mentions', value: '[]' })
  })
  test('an answer: only the interrupt id and the decision, never values', () => {
    expect(runBody('conv', 'run', '/', { answer: { interruptId: 'i', approved: true, items: ['a', 'b'] } })).toMatchObject({
      messages: [],
      resume: [{ interruptId: 'i', status: 'resolved', payload: { approved: true, items: ['a', 'b'] } }],
    })
    expect(runBody('conv', 'run', '/', { answer: { interruptId: 'i', approved: true, reason: 'allow_for_conversation' } })).toMatchObject({
      resume: [{ payload: { approved: true, reason: 'allow_for_conversation' } }],
    })
  })
})

describe('pages', () => {
  test('a phone route as the web path the server reads', () => {
    expect(webPage('/tasks/abc')).toBe('/tasks/abc')
    expect(webPage('/tasks/project/p1')).toBe('/tasks?project=p1')
    expect(webPage('/docs/d1')).toBe('/docs/d1')
    expect(webPage('//evil.test')).toBe('/')
    expect(webPage('settings')).toBe('/')
  })
  test('a server link opens its phone screen; anything else is no link', () => {
    expect(appRoute('/tasks/t1?workspace=w1')).toBe('/tasks/t1')
    expect(appRoute('/docs/d1?workspace=w1')).toBe('/docs/d1')
    expect(appRoute('/tasks?project=p1&workspace=w1')).toBe('/tasks/project/p1')
    expect(appRoute('/chat/c1')).toBe('/chat/c1')
    expect(appRoute('/tasks')).toBe('/tasks')
    for (const bad of ['https://evil.test/tasks/t1', '//evil.test', '/\\evil.test', '/tasks/t1/../../x', '/settings/members', 'javascript:alert(1)', null, 42]) expect(appRoute(bad)).toBeNull()
  })
  test('suggestions fit the page', () => {
    expect(suggestionsFor('/tasks/abc')[0]!.label).toBe('Summarize this task')
    expect(suggestionsFor('/tasks?project=p1')[0]!.label).toBe('Summarize this project')
    expect(suggestionsFor('/docs/d1')[0]!.label).toBe('Summarize this doc')
    expect(suggestionsFor('/').map((suggestion) => suggestion.label)).toContain('Create a task')
    expect(isOpenPrompt('Create a task: ')).toBe(true)
    expect(isOpenPrompt('What is assigned to me?')).toBe(false)
  })
})
