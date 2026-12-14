import { expect, test } from 'bun:test'

import {
  chatTitle,
  commandPrompt,
  filterConversations,
  findMention,
  insertMention,
  looksLikeTaskId,
  matchingCommands,
  matchingModels,
  MAX_MENTIONS,
  type Mention,
  mentionLabel,
  mentionOptions,
  mentionQuery,
  mentionSegments,
  mentionsToSend,
  modelQuery,
  parseSlash,
  readMentions,
  removeMention,
  serializeMentions,
  SLASH_COMMANDS,
  slashQuery,
  UNTITLED,
} from './assistant-composer'

// the web's composer.test.ts (its suggestion tests are in assistant.test.ts)
test('the slash menu opens for "/" and letters at the end of the draft only', () => {
  expect(slashQuery('/', 1)).toBe('')
  expect(slashQuery('/su', 3)).toBe('su')
  expect(slashQuery('/su', 1)).toBeNull()
  expect(slashQuery('/summarize now', 14)).toBeNull()
  expect(slashQuery('see /su', 7)).toBeNull()
  expect(matchingCommands('').map((command) => command.name)).toEqual(['summarize', 'plan', 'standup', 'new'])
  expect(matchingCommands('s').map((command) => command.name)).toEqual(['summarize', 'standup'])
  expect(matchingCommands('x')).toEqual([])
  // no /model unless an admin allowed more than one model for a chat
  expect(matchingCommands('model')).toEqual([])
})

test('commands write a clear prompt for the page; /new is an action', () => {
  const summarize = SLASH_COMMANDS.find((command) => command.name === 'summarize')!
  expect(commandPrompt(summarize, '/tasks/ENG-1')).toBe('Summarize this task in a few short points.')
  expect(commandPrompt(summarize, '/docs/abc', 'in Dutch')).toBe('Summarize this doc in a few short points. in Dutch')
  expect(commandPrompt(SLASH_COMMANDS.find((command) => command.name === 'new')!, '/')).toBeNull()
  expect(parseSlash('/standup')?.command.name).toBe('standup')
  expect(parseSlash('/plan  for the launch')?.rest).toBe('for the launch')
  expect(parseSlash('/unknown thing')).toBeNull()
  expect(parseSlash('not /plan')).toBeNull()
})

test('"@" starts a mention at the start or after a space only', () => {
  expect(mentionQuery('@', 1)).toEqual({ start: 0, query: '' })
  expect(mentionQuery('ask @ENG', 8)).toEqual({ start: 4, query: 'ENG' })
  expect(mentionQuery('mail me@example.com', 19)).toBeNull()
  expect(mentionQuery('@ x', 3)).toBeNull()
  expect(mentionQuery('@a\nb', 4)).toBeNull()
  // a picked mention does not open the menu again
  expect(mentionQuery('see @ENG-12 ', 12, ['ENG-12'])).toBeNull()
  expect(mentionQuery('see @ENG-12', 11, ['ENG-12'])).toBeNull()
  expect(mentionQuery('see @ENG-1', 10, ['ENG-12'])).toEqual({ start: 4, query: 'ENG-1' })
})

test('a picked mention replaces the typed query with its label', () => {
  expect(insertMention('ask @en please', 4, 7, 'ENG-12')).toEqual({ text: 'ask @ENG-12  please', cursor: 12 })
  expect(mentionLabel('task', 'Fix login', 'ENG-12')).toBe('ENG-12')
  expect(mentionLabel('doc', '  Roadmap\n2027 ')).toBe('Roadmap 2027')
  expect(mentionLabel('doc', '   ')).toBe('Untitled')
})

test('only mentions still named in the text are sent, once each, with ids and no titles', () => {
  const mentions: Mention[] = [
    { kind: 'task', id: 't1', label: 'ENG-12' },
    { kind: 'doc', id: 'd1', label: 'Roadmap' },
    { kind: 'task', id: 't1', label: 'ENG-12' },
  ]
  const sent = mentionsToSend('Compare @ENG-12 with the plan', mentions)
  expect(sent).toEqual([{ kind: 'task', id: 't1', label: 'ENG-12' }])
  expect(JSON.parse(serializeMentions(sent))).toEqual([{ kind: 'task', id: 't1', token: 'ENG-12' }])
  const many = Array.from({ length: 15 }, (_, index): Mention => ({ kind: 'person', id: `u${index}`, label: `P${index}` }))
  expect(mentionsToSend(many.map((mention) => `@${mention.label}`).join(' '), many)).toHaveLength(MAX_MENTIONS)
})

test('a sent message splits into text and mention chips, longest label first', () => {
  expect(mentionSegments('See @Roadmap 2027 and @Roadmap', [
    { kind: 'doc', token: 'Roadmap' },
    { kind: 'doc', token: 'Roadmap 2027' },
  ])).toEqual([
    { text: 'See ' },
    { text: '@Roadmap 2027', mention: 'doc' },
    { text: ' and ' },
    { text: '@Roadmap', mention: 'doc' },
  ])
  expect(mentionSegments('no mentions', [])).toEqual([{ text: 'no mentions' }])
})

test('stored mentions are read defensively', () => {
  expect(readMentions([{ kind: 'task', token: 'ENG-1' }, { kind: 'script', token: 'x' }, { kind: 'doc' }, null, 'x'])).toEqual([{ kind: 'task', token: 'ENG-1' }])
  expect(readMentions(undefined)).toEqual([])
})

test('a mention is found and removed only as a whole label, never inside a longer one', () => {
  expect(findMention('see @ENG-12 now', 'ENG-1')).toBe(-1)
  expect(findMention('see @ENG-12 and @ENG-1.', 'ENG-1')).toBe(16)
  expect(findMention('mail x@ENG-1', 'ENG-1')).toBe(-1)
  expect(removeMention('@ENG-1 @ENG-12 go', 'ENG-1')).toEqual({ text: '@ENG-12 go', cursor: 0 })
  expect(removeMention('@ENG-12 and @ENG-1', 'ENG-1')).toEqual({ text: '@ENG-12 and ', cursor: 12 })
  // only one occurrence goes
  expect(removeMention('@Ada and @Ada', 'Ada').text).toBe('and @Ada')
  expect(removeMention('nothing here', 'Ada')).toEqual({ text: 'nothing here', cursor: 12 })
})

test('a shorter label inside a longer mention is neither sent nor shown as a chip', () => {
  const mentions: Mention[] = [
    { kind: 'task', id: 't1', label: 'ENG-1' },
    { kind: 'task', id: 't12', label: 'ENG-12' },
  ]
  expect(mentionsToSend('only @ENG-12 here', mentions).map((mention) => mention.id)).toEqual(['t12'])
  expect(mentionSegments('only @ENG-12 here', [{ kind: 'task', token: 'ENG-1' }])).toEqual([{ text: 'only @ENG-12 here' }])
})

test('/model is a command only with a choice of models; "/model …" filters the allowed models', () => {
  expect(matchingCommands('m').map((command) => command.name)).toEqual([])
  expect(matchingCommands('m', true).map((command) => command.name)).toEqual(['model'])
  expect(parseSlash('/model opus')).toBeNull()
  expect(parseSlash('/model opus', true)?.rest).toBe('opus')
  expect(modelQuery('/model ', 7)).toBe('')
  expect(modelQuery('/model Haiku 5', 14)).toBe('haiku 5')
  expect(modelQuery('/model haiku', 3)).toBeNull()
  expect(modelQuery('/modelx', 7)).toBeNull()
  const models = [
    { id: 'claude-sonnet-5-5', name: 'Sonnet 5.5' },
    { id: 'claude-haiku-5-5', name: 'Haiku 5.5' },
  ]
  expect(matchingModels(models, 'haiku 5').map((model) => model.id)).toEqual(['claude-haiku-5-5'])
  expect(matchingModels(models, '').length).toBe(2)
  expect(matchingModels(models, 'opus')).toEqual([])
})

test('the history shows a title for every chat and filters by every word', () => {
  expect(chatTitle({ title: null })).toBe(UNTITLED)
  expect(chatTitle({ title: '  ' })).toBe(UNTITLED)
  expect(chatTitle({ title: ' Plan the launch ' })).toBe('Plan the launch')
  const chats = [{ title: 'Plan the launch' }, { title: 'Overdue tasks' }, { title: null }]
  expect(filterConversations(chats, 'LAUNCH plan')).toEqual([{ title: 'Plan the launch' }])
  expect(filterConversations(chats, 'untitled')).toEqual([{ title: null }])
  expect(filterConversations(chats, '  ')).toBe(chats)
  expect(filterConversations(chats, 'launch overdue')).toEqual([])
})

test('the "@" picker: people first, tasks first while a key is typed, at most 4 per group', () => {
  const found = {
    tasks: Array.from({ length: 6 }, (_, index) => ({ id: `t${index}`, title: `Task ${index}`, key: `ENG-${index}`, project: 'Engineering' })),
    projects: [
      { id: 'p1', name: 'Engineering', key: 'ENG' },
      { id: 'p2', name: 'Design', key: 'DES' },
    ],
    docs: [{ id: 'd1', title: '', database_title: null }],
    people: [
      { id: 'u1', name: 'Ada Lovelace', handle: 'ada' },
      { id: 'u2', name: 'Grace Hopper', handle: 'grace' },
    ],
  }
  const all = mentionOptions('', found)
  expect(all.map((option) => option.mention.kind)).toEqual(['person', 'person', 'task', 'task', 'task', 'task', 'project', 'project', 'doc'])
  expect(all.find((option) => option.mention.kind === 'task')!.mention.label).toBe('ENG-0')
  expect(all.at(-1)!.mention).toEqual({ kind: 'doc', id: 'd1', label: 'Untitled' })
  const keyed = mentionOptions('eng-', found)
  expect(keyed[0]!.mention.kind).toBe('task')
  // projects and people are filtered here; tasks and docs come from the server's search
  expect(keyed.filter((option) => option.mention.kind === 'project').map((option) => option.title)).toEqual([])
  expect(mentionOptions('ada', found).filter((option) => option.mention.kind === 'person').map((option) => option.mention.label)).toEqual(['Ada Lovelace'])
  expect(looksLikeTaskId('#12')).toBe(true)
  expect(looksLikeTaskId('roadmap')).toBe(false)
})
