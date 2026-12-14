/**
 * Ask AI's open chat on the phone, without React: the conversation as the screen shows it (messages, tool calls, the
 * change that waits for approval), built from the server's stored AG-UI messages and then from the AG-UI events of each
 * run (`POST …/assistant/run`, server-sent events). The web gets the same from assistant-ui; this is the small part of
 * AG-UI that Orbit's server sends. The server owns the conversation: the client never sends it back, only a new message
 * or its answer to the waiting approval.
 */
import { isTaskKey, readBatch } from './assistant-cards'
import { fallbackRisk, parseToolResult, type StepOutcome } from './assistant-steps'

export type TextPart = { kind: 'text'; text: string }
/** One tool call. `result` is the server's result text (JSON for Orbit's tools); absent while it runs or waits. */
export type CallPart = { kind: 'call'; id: string; tool: string; argsText: string; args: unknown; result?: string }
export type Part = TextPart | CallPart

export type MentionKind = 'task' | 'project' | 'doc' | 'person'
/** A mention as a sent message shows it: its kind and its "@label" text (`token`). */
export type ShownMention = { kind: MentionKind; token: string }

export type ChatMessage = {
  id: string
  role: 'user' | 'assistant'
  parts: Part[]
  /** The "@" mentions of a user message, shown as chips in its text. */
  mentions: ShownMention[]
  /** How many "@" mentions of a user message the server could not open with the member's access. */
  mentionsDropped: number
}

/** The server's interrupt for a change that waits (`approvalInterrupt` in server/internal/assistant/agui.go). */
export type Interrupt = { id: string; toolCallId: string; message: string; expiresAt: string; metadata: Record<string, unknown> }

export type Thread = {
  messages: ChatMessage[]
  /** The change that waits for the member's answer, if any. */
  interrupt: Interrupt | null
  /** The member's answers in this session, by tool call id: shown until the call's result arrives. */
  answers: Record<string, boolean>
  running: boolean
  error: { message: string; code: string } | null
  /** The model this chat used was taken off the workspace's list: the server ran it with `model`. */
  fallback: { model: string; previous: string } | null
}

export const EMPTY_THREAD: Thread = { messages: [], interrupt: null, answers: {}, running: false, error: null, fallback: null }

function record(value: unknown): Record<string, unknown> | null {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : null
}

function text(value: unknown): string {
  return typeof value === 'string' ? value : ''
}

function parseArgs(argsText: string): unknown {
  try {
    return JSON.parse(argsText) as unknown
  } catch {
    return {}
  }
}

/** The server's interrupt, checked; null when it is not one Orbit sends. */
export function readInterrupt(value: unknown): Interrupt | null {
  const raw = record(value)
  if (!raw || typeof raw.id !== 'string' || !raw.id || typeof raw.toolCallId !== 'string' || !raw.toolCallId) return null
  return { id: raw.id, toolCallId: raw.toolCallId, message: text(raw.message), expiresAt: text(raw.expiresAt), metadata: record(raw.metadata) ?? {} }
}

/** The mentions a stored user message carries (`metadata.mentions`, set by the server), read defensively. */
export function readMentions(value: unknown): ShownMention[] {
  if (!Array.isArray(value)) return []
  return value.flatMap((entry) => {
    const raw = record(entry)
    if (!raw || typeof raw.token !== 'string' || !raw.token) return []
    const kind = raw.kind
    if (kind !== 'task' && kind !== 'project' && kind !== 'doc' && kind !== 'person') return []
    return [{ kind, token: raw.token }]
  })
}

function count(value: unknown): number {
  return typeof value === 'number' && Number.isInteger(value) && value > 0 ? value : 0
}

/** The conversation as the server stored it (`conversation.messages`): AG-UI messages, the waiting approval on the
    message that asked for it (`metadata.custom.agui.interrupts`). */
export function fromStored(stored: readonly Record<string, unknown>[]): Thread {
  const messages: ChatMessage[] = []
  const calls = new Map<string, CallPart>()
  let interrupt: Interrupt | null = null
  for (const message of stored) {
    const id = text(message.id)
    const metadata = record(message.metadata)
    if (message.role === 'user') {
      messages.push({ id, role: 'user', parts: [{ kind: 'text', text: text(message.content) }], mentions: readMentions(metadata?.mentions), mentionsDropped: count(metadata?.mentionsDropped) })
    } else if (message.role === 'assistant') {
      const parts: Part[] = []
      const content = text(message.content)
      if (content) parts.push({ kind: 'text', text: content })
      for (const entry of Array.isArray(message.toolCalls) ? message.toolCalls : []) {
        const call = record(entry)
        const fn = record(call?.function)
        if (!call || typeof call.id !== 'string' || !fn) continue
        const argsText = text(fn.arguments) || '{}'
        const part: CallPart = { kind: 'call', id: call.id, tool: text(fn.name), argsText, args: parseArgs(argsText) }
        calls.set(part.id, part)
        parts.push(part)
      }
      const waiting = record(record(metadata?.custom)?.agui)?.interrupts
      if (Array.isArray(waiting) && waiting.length) interrupt = readInterrupt(waiting[0]) ?? interrupt
      messages.push({ id, role: 'assistant', parts, mentions: [], mentionsDropped: 0 })
    } else if (message.role === 'tool') {
      const call = calls.get(text(message.toolCallId))
      if (call) call.result = text(message.content)
    }
  }
  return { ...EMPTY_THREAD, messages, interrupt }
}

/** A message the member sends, shown at once (the server stores its own copy for a reload). */
export function withUserMessage(thread: Thread, id: string, message: string, mentions: ShownMention[] = []): Thread {
  return { ...thread, error: null, messages: [...thread.messages, { id, role: 'user', parts: [{ kind: 'text', text: message }], mentions, mentionsDropped: 0 }] }
}

/** The member answered the waiting change: its card goes, and the resumed run takes over. */
export function withAnswer(thread: Thread, approved: boolean): Thread {
  if (!thread.interrupt) return thread
  return { ...thread, error: null, interrupt: null, answers: { ...thread.answers, [thread.interrupt.toolCallId]: approved } }
}

function updateMessage(thread: Thread, id: string, change: (message: ChatMessage) => ChatMessage): Thread {
  const at = thread.messages.findIndex((message) => message.id === id)
  if (at >= 0) return { ...thread, messages: thread.messages.map((message, index) => (index === at ? change(message) : message)) }
  return { ...thread, messages: [...thread.messages, change({ id, role: 'assistant', parts: [], mentions: [], mentionsDropped: 0 })] }
}

function updateCall(thread: Thread, id: string, change: (call: CallPart) => CallPart): Thread {
  for (let index = thread.messages.length - 1; index >= 0; index--) {
    const message = thread.messages[index]!
    if (!message.parts.some((part) => part.kind === 'call' && part.id === id)) continue
    const parts = message.parts.map((part) => (part.kind === 'call' && part.id === id ? change(part) : part))
    return { ...thread, messages: thread.messages.map((entry, at) => (at === index ? { ...entry, parts } : entry)) }
  }
  return thread
}

/** One AG-UI event of a run applied to the thread. Events Orbit does not send change nothing. */
export function applyEvent(thread: Thread, event: Record<string, unknown>): Thread {
  switch (event.type) {
    case 'RUN_STARTED':
      return { ...thread, running: true, error: null }
    case 'TEXT_MESSAGE_START':
      return updateMessage(thread, text(event.messageId), (message) => ({ ...message, parts: [...message.parts, { kind: 'text', text: '' }] }))
    case 'TEXT_MESSAGE_CONTENT': {
      const delta = text(event.delta)
      return updateMessage(thread, text(event.messageId), (message) => {
        const last = message.parts.at(-1)
        if (last?.kind === 'text') return { ...message, parts: [...message.parts.slice(0, -1), { kind: 'text', text: last.text + delta }] }
        return { ...message, parts: [...message.parts, { kind: 'text', text: delta }] }
      })
    }
    case 'TOOL_CALL_START': {
      const call: CallPart = { kind: 'call', id: text(event.toolCallId), tool: text(event.toolCallName), argsText: '', args: {} }
      return updateMessage(thread, text(event.parentMessageId), (message) => ({ ...message, parts: [...message.parts, call] }))
    }
    case 'TOOL_CALL_ARGS': {
      const delta = text(event.delta)
      return updateCall(thread, text(event.toolCallId), (call) => ({ ...call, argsText: call.argsText + delta, args: parseArgs(call.argsText + delta) }))
    }
    case 'TOOL_CALL_RESULT':
      return updateCall(thread, text(event.toolCallId), (call) => ({ ...call, result: text(event.content) }))
    case 'RUN_FINISHED': {
      const outcome = record(event.outcome)
      const interrupts = outcome?.type === 'interrupt' && Array.isArray(outcome.interrupts) ? outcome.interrupts : []
      return { ...thread, running: false, interrupt: interrupts.length ? readInterrupt(interrupts[0]) : thread.interrupt }
    }
    case 'RUN_ERROR':
      return { ...thread, running: false, error: { message: text(event.message) || 'Ask AI stopped with an error.', code: text(event.code) } }
    case 'CUSTOM': {
      const value = record(event.value)
      if (event.name === 'orbit.mentions_dropped') {
        const dropped = count(value?.count)
        const at = thread.messages.findLastIndex((message) => message.role === 'user')
        if (!dropped || at < 0) return thread
        return { ...thread, messages: thread.messages.map((message, index) => (index === at ? { ...message, mentionsDropped: dropped } : message)) }
      }
      if (event.name === 'orbit.model_fallback' && typeof value?.model === 'string' && typeof value.previous === 'string') {
        return { ...thread, fallback: { model: value.model, previous: value.previous } }
      }
      return thread
    }
    default:
      return thread
  }
}

/** Server-sent events as they arrive in chunks: each `data:` event, parsed. Comments (keep-alives) are skipped. */
export function sseParser(onEvent: (event: Record<string, unknown>) => void) {
  let buffer = ''
  const flush = (block: string) => {
    const data = block
      .split('\n')
      .filter((line) => line.startsWith('data:'))
      .map((line) => line.slice(line.startsWith('data: ') ? 6 : 5))
      .join('\n')
    if (!data) return
    try {
      const event = record(JSON.parse(data))
      if (event) onEvent(event)
    } catch {
      // not an event of ours
    }
  }
  return {
    push(chunk: string) {
      buffer += chunk.replace(/\r\n?/g, '\n')
      let end = buffer.indexOf('\n\n')
      while (end >= 0) {
        flush(buffer.slice(0, end))
        buffer = buffer.slice(end + 2)
        end = buffer.indexOf('\n\n')
      }
    },
    end() {
      if (buffer.trim()) flush(buffer)
      buffer = ''
    },
  }
}

export type RunAnswer = { approved: boolean; reason?: 'allow_for_conversation'; items?: string[] }

/**
 * The AG-UI RunAgentInput of a run: a new message, or the answer to the waiting change. The page's path, the Follow
 * along switch (off here: the phone shows a link to the page instead of leaving the chat) and the message's mentions go
 * as context; the server reads the rest itself.
 */
export function runBody(threadId: string, runId: string, page: string, send: { message: { id: string; text: string; mentions?: string } } | { answer: { interruptId: string } & RunAnswer }) {
  const context = [
    { description: 'page', value: page },
    { description: 'followAlong', value: 'off' },
    // a message's "@" mentions as kinds and ids (`serializeMentions`); the server reads each again as the member
    { description: 'mentions', value: ('message' in send && send.message.mentions) || '[]' },
  ]
  const base = { threadId, runId, state: {}, tools: [], context, forwardedProps: {} }
  if ('message' in send) return { ...base, messages: [{ id: send.message.id, role: 'user', content: send.message.text }] }
  const { interruptId, ...payload } = send.answer
  return { ...base, messages: [], resume: [{ interruptId, status: 'resolved', payload }] }
}

/** What happened to a call: waiting, declined, running, or from its result. */
export function callOutcome(call: CallPart, thread: Pick<Thread, 'interrupt' | 'answers' | 'running'>): StepOutcome {
  if (thread.interrupt?.toolCallId === call.id) return 'waiting'
  if (call.result === undefined) {
    if (thread.answers[call.id] === false) return 'declined'
    return thread.running ? 'running' : 'skipped'
  }
  const result = record(parseToolResult(call.result))
  if (result?.declined === true) return 'declined'
  if (result?.expired === true || result?.skipped === true) return 'skipped'
  if (typeof result?.error === 'string') return 'failed'
  return 'done'
}

/** The batch of the waiting change, when it is one (`propose_changes`). */
export function waitingBatch(interrupt: Interrupt | null) {
  return interrupt ? readBatch(interrupt.metadata.batch) : null
}

// ---- what Ask AI is doing (the web's assistantRunState.ts) ----

/** idle: nothing runs. thinking: the model thinks or reads. changing: an approved change runs. waiting: a change waits
    for the member's approval. */
export type RunState = 'idle' | 'thinking' | 'changing' | 'waiting'
export type Run = { state: RunState; text: string }
export const IDLE_RUN: Run = { state: 'idle', text: '' }

const READING: Record<string, string> = {
  get_me: 'Checking your account…',
  list_projects: 'Reading your projects…',
  list_tasks: 'Reading your tasks…',
  get_task: 'Reading a task…',
  list_task_statuses: 'Reading your statuses…',
  list_labels: 'Reading your labels…',
  list_milestones: 'Reading your milestones…',
  list_cycles: 'Reading your cycles…',
  list_comments: 'Reading comments…',
  list_members: 'Looking up members…',
  list_docs: 'Reading your docs…',
  search_docs: 'Searching your docs…',
  get_doc: 'Reading a doc…',
  list_conversations: 'Reading your chats…',
  list_messages: 'Reading a chat…',
  get_thread: 'Reading a thread…',
  search_messages: 'Searching your chats…',
  get_database: 'Reading a database…',
  query_database: 'Reading a database…',
  list_views: 'Reading your views…',
  get_view: 'Reading a view…',
  list_notifications: 'Reading your Inbox…',
  open_page: 'Opening a page…',
  navigate: 'Opening a page…',
  load_tools: 'Getting ready…',
}

function clip(value: string, length: number): string {
  const line = value.replace(/\s+/g, ' ').trim()
  return line.length > length ? `${line.slice(0, length)}…` : line
}

/** Task ids to their keys, from the results of this conversation, so the status line says "Changing GEN-3…". */
export function taskKeys(messages: readonly ChatMessage[]): Map<string, string> {
  const keys = new Map<string, string>()
  const visit = (value: unknown, depth: number) => {
    if (depth > 3 || keys.size > 2000) return
    if (Array.isArray(value)) {
      for (const item of value) visit(item, depth + 1)
      return
    }
    const entry = record(value)
    if (!entry) return
    if (typeof entry.id === 'string' && typeof entry.identifier === 'string' && isTaskKey(entry.identifier)) keys.set(entry.id, entry.identifier.toUpperCase())
    for (const child of Object.values(entry)) if (child !== null && typeof child === 'object') visit(child, depth + 1)
  }
  for (const message of messages) for (const part of message.parts) if (part.kind === 'call' && part.result !== undefined) visit(parseToolResult(part.result), 0)
  return keys
}

/** What a call is about, in the member's terms: a task key, or a quoted title or name. '' when unknown. */
export function callSubject(args: unknown, keys?: ReadonlyMap<string, string>): string {
  const entry = record(args) ?? {}
  for (const name of ['task_id', 'identifier', 'key']) {
    const value = entry[name]
    if (typeof value !== 'string') continue
    if (name !== 'key' && isTaskKey(value)) return value.toUpperCase()
    const known = keys?.get(value)
    if (known) return known
  }
  for (const name of ['title', 'name']) {
    const value = entry[name]
    if (typeof value === 'string' && value.trim()) return `“${clip(value, 40)}”`
  }
  return ''
}

function changeVerb(tool: string): string {
  if (/^create_/.test(tool)) return 'Creating'
  if (/^(delete|trash|purge|empty)_/.test(tool)) return 'Deleting'
  if (/^restore_/.test(tool)) return 'Restoring'
  if (/^move_/.test(tool)) return 'Moving'
  return 'Changing'
}

export function statusText(state: RunState, call?: { tool: string; args: unknown }, keys?: ReadonlyMap<string, string>): string {
  if (state === 'idle') return ''
  if (state === 'waiting') return 'Waiting for your approval'
  const subject = call ? callSubject(call.args, keys) : ''
  if (state === 'changing') return call && subject ? `${changeVerb(call.tool)} ${subject}…` : 'Making a change…'
  if (!call) return 'Thinking…'
  if ((call.tool === 'get_task' || call.tool === 'get_doc') && subject) return `Reading ${subject}…`
  return READING[call.tool] ?? 'Looking things up…'
}

/** The run state: a waiting approval wins, then a change in flight, then any run. */
export function deriveRun(thread: Pick<Thread, 'messages' | 'interrupt' | 'answers' | 'running'>): Run {
  if (thread.interrupt) return { state: 'waiting', text: statusText('waiting') }
  if (!thread.running) return IDLE_RUN
  // an approved change stays in the message that asked for it while the resumed run starts a new one
  const turn = thread.messages.slice(thread.messages.findLastIndex((message) => message.role === 'user') + 1)
  const call = turn
    .flatMap((message) => message.parts)
    .findLast((part): part is CallPart => part.kind === 'call' && part.result === undefined && thread.answers[part.id] !== false)
  if (!call) return { state: 'thinking', text: statusText('thinking') }
  const change = thread.answers[call.id] === true || fallbackRisk(call.tool) !== 'read'
  const state: RunState = change ? 'changing' : 'thinking'
  return { state, text: statusText(state, call, taskKeys(thread.messages)) }
}

// ---- pages ----

/** The web path of a phone route, as the server reads the page (`pageContext`): a project's tasks are
    `/tasks?project=…` there. */
export function webPage(pathname: string): string {
  const project = /^\/tasks\/project\/([^/?#]+)/.exec(pathname)
  if (project) return `/tasks?project=${project[1]}`
  return pathname.startsWith('/') && !pathname.startsWith('//') ? pathname.split('#')[0]! : '/'
}

const ID = '[A-Za-z0-9_-]{1,64}'

/** The phone route of a link the server sent (a card or a page step), or null when the phone has no such screen.
    Only in-app paths count, never another site. */
export function appRoute(link: unknown): string | null {
  if (typeof link !== 'string' || !link.startsWith('/') || link.startsWith('//') || /[\\\u0000-\u001f\u007f-\u009f]/.test(link)) return null
  const [path = '', query = ''] = link.split('#')[0]!.split('?')
  const params = new URLSearchParams(query)
  const project = params.get('project')
  if (path === '/tasks' && project && new RegExp(`^${ID}$`).test(project)) return `/tasks/project/${project}`
  for (const section of ['tasks', 'docs', 'chat']) {
    if (new RegExp(`^/${section}/${ID}$`).test(path)) return path
  }
  if (['/', '/tasks', '/docs', '/chat', '/activity', '/mail'].includes(path)) return path
  return null
}

// ---- suggested prompts (the web's composer.ts) ----

export type Suggestion = { label: string; prompt: string }
export type PageKind = 'task' | 'tasks' | 'project' | 'doc' | 'docs' | 'chat' | 'activity' | 'other'

/** What kind of page a web path shows (only the path, never the page's content). */
export function pageKind(path: string): PageKind {
  const [route = ''] = path.split(/[?#]/)
  const parts = route.split('/').filter(Boolean)
  const query = new URLSearchParams(path.includes('?') ? path.slice(path.indexOf('?') + 1).split('#')[0] : '')
  const [first, second, third] = parts
  if (first === 'tasks') {
    if (second === 'projects') return 'project'
    if (second && second !== 'pulls') return 'task'
    return query.get('project') ? 'project' : 'tasks'
  }
  if (first === 'views') return third ? 'task' : 'tasks'
  if (first === 'docs') return second && !['trash', 'import'].includes(second) ? 'doc' : 'docs'
  if (first === 'chat') return 'chat'
  if (first === 'activity' || first === 'inbox') return 'activity'
  return 'other'
}

const SUGGESTIONS: Record<PageKind, Suggestion[]> = {
  task: [
    { label: 'Summarize this task', prompt: 'Summarize this task: what it is about, where it stands and what is left.' },
    { label: 'What is blocking this?', prompt: 'What is blocking this task? Check its relations, comments and sub-issues.' },
    { label: 'Draft next steps as sub-issues', prompt: 'Draft the next steps for this task as sub-issues. Show them to me before you create anything.' },
  ],
  tasks: [
    { label: 'Summarize open tasks', prompt: 'Summarize the open tasks of my projects.' },
    { label: 'What is overdue?', prompt: 'Which open tasks are overdue? List them with their due dates and assignees.' },
    { label: 'Plan this week', prompt: 'Help me plan this week: which open tasks should I pick up first, and why?' },
    { label: 'What is assigned to me?', prompt: 'What is assigned to me?' },
  ],
  project: [
    { label: 'Summarize this project', prompt: 'Summarize the open tasks of this project.' },
    { label: 'What is overdue?', prompt: 'Which open tasks of this project are overdue? List them with their due dates and assignees.' },
    { label: 'Plan this week', prompt: 'Help me plan this week for this project: which open tasks come first, and why?' },
  ],
  doc: [
    { label: 'Summarize this doc', prompt: 'Summarize this doc in a few short points.' },
    { label: 'Turn this into tasks', prompt: 'Turn the action points of this doc into tasks. Show them to me before you create anything.' },
    { label: 'What is still open here?', prompt: 'Which questions or decisions in this doc are still open?' },
  ],
  docs: [
    { label: 'Open my recent docs', prompt: 'List the docs I can see, the most recently updated first.' },
    { label: 'Find a doc', prompt: 'Help me find a doc about ' },
    { label: 'Draft a new doc', prompt: 'Draft a new doc about ' },
  ],
  chat: [
    { label: 'Search the chat', prompt: 'Search the chat for messages about ' },
    { label: 'What is assigned to me?', prompt: 'What is assigned to me?' },
    { label: 'Summarize open tasks', prompt: 'Summarize the open tasks of my projects.' },
  ],
  activity: [
    { label: 'What needs my attention?', prompt: 'What needs my attention today? Look at my notifications and the tasks assigned to me.' },
    { label: 'What is assigned to me?', prompt: 'What is assigned to me?' },
    { label: 'What is overdue?', prompt: 'Which of my open tasks are overdue?' },
  ],
  other: [
    { label: 'What is assigned to me?', prompt: 'What is assigned to me?' },
    { label: 'Summarize open tasks', prompt: 'Summarize the open tasks of my projects.' },
    { label: 'Create a task', prompt: 'Create a task: ' },
    { label: 'Open my docs', prompt: 'Open my docs' },
  ],
}

/** The 3–4 prompts that fit the page (a web path). */
export function suggestionsFor(path: string): Suggestion[] {
  return SUGGESTIONS[pageKind(path)]
}

/** A prompt that ends in a space waits for the member to finish it; the others are sent as they are. */
export function isOpenPrompt(prompt: string): boolean {
  return prompt.endsWith(' ')
}

/** The note under a message whose mentions the server could not open. */
export function droppedNote(dropped: number): string {
  return dropped === 1 ? 'Ask AI could not open 1 mention with your access, so it was left out.' : `Ask AI could not open ${dropped} mentions with your access, so they were left out.`
}
