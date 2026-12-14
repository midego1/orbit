/**
 * The Ask AI composer's helpers on the phone, without React (the web's `composer.ts` and `history.ts`): the slash
 * commands, the "@" mentions (what the picker looks for, what goes in the text, what is sent), and the history's titles
 * and search. The server resolves each mention again from its id with the member's own access; the label here is only
 * the member's own text.
 */
import type { AssistantConversationSummary } from '@orbit/api/generated/types.gen'

import { type MentionKind, pageKind, type PageKind } from './assistant'

export { type MentionKind, readMentions } from './assistant'

// ---- slash commands ----

export interface SlashCommand {
  name: string
  /** What the menu row says. */
  label: string
  /** The prompt the command writes, or an action of the panel. */
  run: { prompt: (path: string) => string } | { action: 'new_chat' } | { action: 'model' }
}

const THIS_PAGE: Record<PageKind, string> = {
  task: 'this task',
  tasks: 'the open tasks of my projects',
  project: 'this project',
  doc: 'this doc',
  docs: 'my docs',
  chat: 'this chat',
  activity: 'my notifications',
  other: 'the open tasks of my projects',
}

export const SLASH_COMMANDS: SlashCommand[] = [
  { name: 'summarize', label: 'Summarize this page', run: { prompt: (path) => `Summarize ${THIS_PAGE[pageKind(path)]} in a few short points.` } },
  {
    name: 'plan',
    label: 'Plan my week',
    run: { prompt: () => 'Help me plan this week: which open tasks assigned to me come first, what is overdue, and what can wait?' },
  },
  {
    name: 'standup',
    label: 'What changed since yesterday',
    run: { prompt: () => 'Write my standup: what changed in my tasks since yesterday, what I work on next, and what is blocked.' },
  },
  { name: 'model', label: 'Pick the model of this chat', run: { action: 'model' } },
  { name: 'new', label: 'Start a new chat', run: { action: 'new_chat' } },
]

/** The command name being typed: the draft is "/" and letters, with the cursor at its end. Null otherwise. */
export function slashQuery(draft: string, cursor: number): string | null {
  const match = /^\/([a-z]*)$/i.exec(draft)
  if (!match || cursor !== draft.length) return null
  return match[1]!.toLowerCase()
}

/** `/model` shows only when the workspace allows more than one model for a chat. */
export function matchingCommands(query: string, canPickModel = false): SlashCommand[] {
  return SLASH_COMMANDS.filter((command) => command.name.startsWith(query) && (canPickModel || command.name !== 'model'))
}

/** The model being looked for after "/model ": the words typed so far, with the cursor at the end. Null otherwise. */
export function modelQuery(draft: string, cursor: number): string | null {
  const match = /^\/model\s+([\w .-]*)$/i.exec(draft)
  if (!match || cursor !== draft.length) return null
  return match[1]!.trim().toLowerCase()
}

/** The allowed models whose id or name has every typed word ("opus", "haiku 5"). */
export function matchingModels(models: { id: string; name: string }[], query: string): { id: string; name: string }[] {
  const words = query.split(/\s+/).filter(Boolean)
  return models.filter((model) => words.every((word) => model.id.toLowerCase().includes(word) || model.name.toLowerCase().includes(word)))
}

/** The prompt a command writes. Text after the command ("/summarize in Dutch") is added to it. */
export function commandPrompt(command: SlashCommand, path: string, rest = ''): string | null {
  if (!('prompt' in command.run)) return null
  const extra = rest.trim()
  return extra ? `${command.run.prompt(path)} ${extra}` : command.run.prompt(path)
}

/** A sent "/command …": the command and the text after it. Unknown commands are sent as plain text. */
export function parseSlash(text: string, canPickModel = false): { command: SlashCommand; rest: string } | null {
  const match = /^\/([a-z]+)(?:\s+([\s\S]*))?$/i.exec(text.trim())
  if (!match) return null
  const command = matchingCommands(match[1]!.toLowerCase(), canPickModel).find((candidate) => candidate.name === match[1]!.toLowerCase())
  return command ? { command, rest: match[2] ?? '' } : null
}

// ---- mentions ----


/** A mention in the composer: the item's id and the text that names it in the message (`@ENG-12`, `@Roadmap`). */
export interface Mention {
  kind: MentionKind
  id: string
  label: string
}

/** At most this many mentions go with one message; the server keeps the same limit. */
export const MAX_MENTIONS = 10

/**
 * The "@query" before the cursor, or null. "@" starts a mention after a space or at the start only (not in mail@x).
 * A mention already picked (`labels`) is not a query: the menu does not open again behind it.
 */
export function mentionQuery(text: string, cursor: number, labels: readonly string[] = []): { start: number; query: string } | null {
  const before = text.slice(0, cursor)
  const at = before.lastIndexOf('@')
  if (at === -1) return null
  if (at > 0 && !/\s/.test(before[at - 1]!)) return null
  const query = before.slice(at + 1)
  if (labels.some((label) => query.startsWith(label) && /^\s|^$/.test(query.slice(label.length)))) return null
  if (query.includes('\n') || query.length > 48 || /^\s/.test(query) || query.trim().split(/\s+/).length > 4) return null
  return { start: at, query }
}

/** The label a mention gets in the text: a task's key, otherwise its name, on one line. */
export function mentionLabel(kind: MentionKind, name: string, identifier?: string): string {
  const label = kind === 'task' && identifier ? identifier : name
  return label.replace(/\s+/g, ' ').trim().slice(0, 80) || 'Untitled'
}

/** The text with "@label " in place of the typed "@query", and where the cursor goes. */
export function insertMention(text: string, start: number, cursor: number, label: string): { text: string; cursor: number } {
  const insertion = `@${label} `
  return { text: `${text.slice(0, start)}${insertion}${text.slice(cursor)}`, cursor: start + insertion.length }
}

/**
 * Where "@label" stands in the text as a whole mention: after the start or a space, and before a space, the end or a
 * punctuation mark. So "@ENG-1" is not found inside "@ENG-12". -1 when it is not there.
 */
export function findMention(text: string, label: string, from = 0): number {
  const needle = `@${label}`
  for (let index = text.indexOf(needle, from); index !== -1; index = text.indexOf(needle, index + 1)) {
    const before = index === 0 ? '' : text[index - 1]!
    const after = text[index + needle.length] ?? ''
    if ((before === '' || /\s/.test(before)) && (after === '' || /[\s.,!?;:)\]}"']/.test(after))) return index
  }
  return -1
}

/** The text without one "@label" mention (and the space after it); the cursor goes where it stood. */
export function removeMention(text: string, label: string): { text: string; cursor: number } {
  const index = findMention(text, label)
  if (index === -1) return { text, cursor: text.length }
  let end = index + label.length + 1
  if (text[end] === ' ') end += 1
  return { text: `${text.slice(0, index)}${text.slice(end)}`, cursor: index }
}

/** The mentions a message sends: those still named in its text, once each, at most MAX_MENTIONS. */
export function mentionsToSend(text: string, mentions: readonly Mention[]): Mention[] {
  const seen = new Set<string>()
  const kept: Mention[] = []
  for (const mention of mentions) {
    const key = `${mention.kind}:${mention.id}`
    if (seen.has(key) || findMention(text, mention.label) === -1) continue
    seen.add(key)
    kept.push(mention)
    if (kept.length === MAX_MENTIONS) break
  }
  return kept
}

/** What goes to the server: kinds and ids only (it never uses a label from the client for the model). */
export function serializeMentions(mentions: readonly Mention[]): string {
  return JSON.stringify(mentions.map(({ kind, id, label }) => ({ kind, id, token: label })))
}

export type TextSegment = { text: string; mention?: MentionKind }

/** A sent message split into plain text and its "@label" mentions (all plain text: the renderer adds no markup). */
export function mentionSegments(text: string, mentions: readonly { kind: MentionKind; token: string }[]): TextSegment[] {
  const tokens = mentions
    .filter((mention) => mention.token)
    .map((mention) => ({ kind: mention.kind, needle: `@${mention.token}` }))
    // the longer label first, so "@Roadmap 2027" is not cut at "@Roadmap"
    .sort((a, b) => b.needle.length - a.needle.length)
  const segments: TextSegment[] = []
  let rest = text
  while (rest) {
    let best: { index: number; kind: MentionKind; needle: string } | null = null
    for (const token of tokens) {
      const index = findMention(rest, token.needle.slice(1))
      if (index !== -1 && (best === null || index < best.index)) best = { index, ...token }
    }
    if (!best) {
      segments.push({ text: rest })
      break
    }
    if (best.index > 0) segments.push({ text: rest.slice(0, best.index) })
    segments.push({ text: best.needle, mention: best.kind })
    rest = rest.slice(best.index + best.needle.length)
  }
  return segments
}

// ---- history ----

export const UNTITLED = 'Untitled chat'

export function chatTitle(conversation: { title: string | null }): string {
  return conversation.title?.trim() || UNTITLED
}

/** The conversations whose title holds every word of `filter` (any case). */
export function filterConversations<T extends Pick<AssistantConversationSummary, 'title'>>(conversations: T[], filter: string): T[] {
  const words = filter.toLocaleLowerCase().split(/\s+/).filter(Boolean)
  if (!words.length) return conversations
  return conversations.filter((conversation) => {
    const title = chatTitle(conversation).toLocaleLowerCase()
    return words.every((word) => title.includes(word))
  })
}

// ---- the "@" picker's rows (the web's mentionOptions.ts) ----

/** One row of the "@" picker. */
export interface MentionOption {
  mention: Mention
  /** The item's own name (a task's title), shown next to the label. */
  title: string
  detail?: string
}

export const GROUP: Record<MentionKind, string> = { task: 'Tasks', project: 'Projects', doc: 'Docs', person: 'People' }
const PER_GROUP = 4
const MAX_OPTIONS = 12

/** `ENG-12`, `eng-`, `#12` or `12`: the member is typing a task's key, so tasks lead the rows. */
export function looksLikeTaskId(query: string): boolean {
  const text = query.trim()
  return (/^[A-Za-z0-9_]{1,20}-\d*$/.test(text) && /[A-Za-z_]/.test(text)) || /^#?\d+$/.test(text)
}

const matches = (query: string, ...values: (string | undefined)[]) => {
  const needle = query.trim().toLowerCase()
  return !needle || values.some((value) => value?.toLowerCase().includes(needle))
}

/**
 * The picker's rows for "@query": at most 4 of each group and 12 in all; people first, or tasks first while a key is
 * typed. Tasks and docs come from the server's searches (already filtered); projects and people are filtered here.
 */
export function mentionOptions(
  query: string,
  found: {
    tasks: readonly { id: string; title: string; key: string; project?: string }[]
    projects: readonly { id: string; name: string; key: string }[]
    docs: readonly { id: string; title: string; database_title?: string | null }[]
    people: readonly { id: string; name: string; handle?: string }[]
  },
): MentionOption[] {
  const q = query.trim()
  const tasks: MentionOption[] = found.tasks.slice(0, PER_GROUP).map((task) => ({ mention: { kind: 'task', id: task.id, label: mentionLabel('task', task.title, task.key) }, title: task.title, detail: task.project }))
  const projects: MentionOption[] = found.projects
    .filter((project) => matches(q, project.name, project.key))
    .slice(0, PER_GROUP)
    .map((project) => ({ mention: { kind: 'project', id: project.id, label: mentionLabel('project', project.name) }, title: project.name, detail: project.key }))
  const docs: MentionOption[] = found.docs
    .slice(0, PER_GROUP)
    .map((page) => ({ mention: { kind: 'doc', id: page.id, label: mentionLabel('doc', page.title || 'Untitled') }, title: page.title || 'Untitled', detail: page.database_title ?? undefined }))
  const people: MentionOption[] = found.people
    .filter((person) => matches(q, person.name, person.handle))
    .slice(0, PER_GROUP)
    .map((person) => ({ mention: { kind: 'person', id: person.id, label: mentionLabel('person', person.name) }, title: person.name, detail: person.handle }))
  const groups = looksLikeTaskId(q) ? [tasks, projects, docs, people] : [people, tasks, projects, docs]
  return groups.flat().slice(0, MAX_OPTIONS)
}
