/**
 * The Ask AI composer on the phone (the web's `AssistantComposer.tsx`): the message field with its "/" command menu and
 * "@" mention picker above it, the mentions as chips, and Send or Stop. A command only writes a prompt (or starts a
 * new chat, or picks the chat's model among the ones the server allows); a mention only names an item by its id, which
 * the server reads again with the member's own access. Every label is plain text.
 */
import { type RefObject, useState } from 'react'
import { Pressable, ScrollView, type TextInputInstance, View } from 'react-native'

import { modelName } from '../../data/ai-api'
import {
  commandPrompt,
  GROUP,
  insertMention,
  matchingCommands,
  matchingModels,
  MAX_MENTIONS,
  type Mention,
  type MentionKind,
  type MentionOption,
  mentionQuery,
  mentionsToSend,
  modelQuery,
  parseSlash,
  removeMention,
  type SlashCommand,
  slashQuery,
} from '../../data/assistant-composer'
import { useMentionOptions } from '../../hooks/assistant-mentions'
import { useTheme } from '../../theme'
import { Icon, type IconName, IconButton, Spinner, Text } from '../../ui'
import { TextInput } from '../../ui/scaled'

/** The open chat's model, the models the workspace allows (its own model first), and what a pick does. */
export type ChatModels = { model: string; models: string[]; onPick: (model: string) => void }

type Menu =
  | { type: 'slash'; items: SlashCommand[] }
  | { type: 'model'; items: { id: string; name: string }[] }
  | { type: 'mention'; start: number; items: MentionOption[]; loading: boolean }

const KIND_ICON: Record<MentionKind, IconName> = { task: 'tasks', project: 'folder', doc: 'docs', person: 'user' }
const KIND_NAME: Record<MentionKind, string> = { task: 'Task', project: 'Project', doc: 'Doc', person: 'Person' }

export function AssistantComposer({
  page,
  draft,
  setDraft,
  mentions,
  setMentions,
  inputRef,
  running,
  waiting,
  onSend,
  onStop,
  onNewChat,
  newChatDisabled,
  chatModels,
}: {
  /** The web path of the screen Ask AI was opened from: what "/summarize" summarizes. */
  page: string
  draft: string
  setDraft: (text: string) => void
  mentions: Mention[]
  setMentions: (mentions: Mention[]) => void
  inputRef: RefObject<TextInputInstance | null>
  running: boolean
  waiting: boolean
  /** Sends the message; false when it could not go (a run is busy). */
  onSend: (text: string, mentions: Mention[]) => boolean
  onStop: () => void
  onNewChat: () => void
  newChatDisabled: boolean
  chatModels?: ChatModels
}) {
  const { colors, scheme } = useTheme()
  const [cursor, setCursor] = useState(draft.length)
  // a selection the composer sets (after a pick); the field's own one otherwise
  const [selection, setSelection] = useState<{ start: number; end: number } | undefined>(undefined)
  // closing the menu keeps it closed until the text or the cursor moves again
  const [dismissed, setDismissed] = useState<string | null>(null)
  const where = `${draft}\u0000${cursor}`

  const canPickModel = (chatModels?.models.length ?? 0) > 1
  const slash = slashQuery(draft, cursor)
  const commands = slash === null ? [] : matchingCommands(slash, canPickModel)
  const modelAt = canPickModel ? modelQuery(draft, cursor) : null
  const allowed = chatModels ? chatModels.models.map((id) => ({ id, name: modelName(id) })) : []
  const models = modelAt === null ? [] : matchingModels(allowed, modelAt)
  const mentionAt = slash === null && modelAt === null ? mentionQuery(draft, cursor, mentions.map((mention) => mention.label)) : null
  const named = mentionsToSend(draft, mentions)
  const full = named.length >= MAX_MENTIONS
  const picker = useMentionOptions(mentionAt && !full && dismissed !== where ? mentionAt.query : null)
  const menu: Menu | null =
    dismissed === where
      ? null
      : commands.length > 0
        ? { type: 'slash', items: commands }
        : models.length > 0
          ? { type: 'model', items: models }
          : mentionAt && !full && (picker.options.length > 0 || picker.loading)
            ? { type: 'mention', start: mentionAt.start, items: picker.options, loading: picker.loading }
            : null

  function place(text: string, at: number) {
    setDraft(text)
    setCursor(at)
    setSelection({ start: at, end: at })
    inputRef.current?.focus()
  }

  function pickModel(model: string) {
    place('', 0)
    chatModels?.onPick(model)
  }

  function runCommand(command: SlashCommand, rest = '') {
    if ('action' in command.run && command.run.action === 'model') {
      // "/model haiku" picks at once; "/model" lists the allowed models
      const found = rest.trim() ? matchingModels(allowed, rest.trim().toLowerCase()) : []
      if (found.length === 1) pickModel(found[0]!.id)
      else place('/model ', '/model '.length)
      return
    }
    if ('action' in command.run) {
      // while a run goes on there is no new chat: the draft stays as it is
      if (newChatDisabled) return
      place('', 0)
      setMentions([])
      onNewChat()
      return
    }
    const prompt = commandPrompt(command, page, rest) ?? ''
    place(prompt, prompt.length)
  }

  function pickMention(option: MentionOption, start: number) {
    const next = insertMention(draft, start, cursor, option.mention.label)
    if (!mentions.some((mention) => mention.kind === option.mention.kind && mention.id === option.mention.id)) setMentions([...mentions, option.mention])
    place(next.text, next.cursor)
  }

  function send() {
    const text = draft.trim()
    if (!text || running || waiting) return
    const slashed = parseSlash(text, canPickModel)
    if (slashed && 'action' in slashed.command.run) {
      runCommand(slashed.command, slashed.rest)
      return
    }
    const message = slashed ? (commandPrompt(slashed.command, page, slashed.rest) ?? text) : text
    if (onSend(message, mentionsToSend(message, mentions))) {
      place('', 0)
      setMentions([])
    }
  }

  return (
    <View className="border-t border-border bg-card px-3 pt-2 pb-2">
      {menu ? (
        <View className="mb-2 rounded-lg border border-border bg-popover">
          <View className="flex-row items-center justify-between border-b border-border py-1 pr-1 pl-3">
            <Text className="text-[11px] font-noto-semibold tracking-wider text-muted-foreground uppercase">
              {menu.type === 'slash' ? 'Commands' : menu.type === 'model' ? 'Model of this chat' : 'Mention'}
            </Text>
            <IconButton icon="close" label="Close the menu" size={28} iconSize={14} onPress={() => setDismissed(where)} />
          </View>
          <ScrollView style={{ maxHeight: 216 }} keyboardShouldPersistTaps="always" accessibilityRole="menu" accessibilityLabel={menu.type === 'slash' ? 'Commands' : menu.type === 'model' ? 'Models' : 'Mention a task, project, doc or person'}>
            {menu.type === 'slash'
              ? menu.items.map((command) => (
                  <MenuRow key={command.name} label={`/${command.name}: ${command.label}`} onPress={() => runCommand(command)}>
                    <Text className="font-mono text-[13px] text-foreground">/{command.name}</Text>
                    <Text numberOfLines={1} className="min-w-0 flex-1 text-[13px] text-muted-foreground">
                      {command.label}
                    </Text>
                  </MenuRow>
                ))
              : menu.type === 'model'
                ? menu.items.map((model) => (
                    <MenuRow key={model.id} label={model.name} selected={model.id === chatModels?.model} onPress={() => pickModel(model.id)}>
                      <Text numberOfLines={1} className="min-w-0 flex-1 text-[13px] font-noto-medium text-foreground">
                        {model.name}
                      </Text>
                      {model.id === chatModels?.model ? <Text className="text-[12px] text-muted-foreground">this chat</Text> : null}
                    </MenuRow>
                  ))
                : menu.items.map((option, index) => (
                    <View key={`${option.mention.kind}:${option.mention.id}`}>
                      {index === 0 || menu.items[index - 1]!.mention.kind !== option.mention.kind ? (
                        <Text className={`px-3 pb-0.5 text-[11px] font-noto-semibold tracking-wider text-muted-foreground uppercase ${index > 0 ? 'mt-1.5' : 'mt-1'}`}>{GROUP[option.mention.kind]}</Text>
                      ) : null}
                      <MenuRow label={`${KIND_NAME[option.mention.kind]}: ${option.mention.kind === 'task' ? `${option.mention.label} ` : ''}${option.title}`} onPress={() => pickMention(option, menu.start)}>
                        <Icon name={KIND_ICON[option.mention.kind]} size={14} color={colors.mutedForeground} />
                        {option.mention.kind === 'task' ? <Text className="text-[12px] font-noto-medium text-muted-foreground">{option.mention.label}</Text> : null}
                        <Text numberOfLines={1} className="min-w-0 flex-1 text-[13px] text-foreground">
                          {option.title}
                        </Text>
                        {option.detail ? (
                          <Text numberOfLines={1} className="max-w-[35%] text-[12px] text-muted-foreground">
                            {option.detail}
                          </Text>
                        ) : null}
                      </MenuRow>
                    </View>
                  ))}
            {menu.type === 'mention' && menu.items.length === 0 ? (
              <View className="flex-row items-center gap-2 px-3 py-2">
                <Spinner color={colors.mutedForeground} />
                <Text className="text-[12px] text-muted-foreground">Searching…</Text>
              </View>
            ) : null}
          </ScrollView>
        </View>
      ) : null}
      <View className="rounded-xl border border-border bg-background">
        {named.length > 0 ? (
          <View accessibilityLabel="Mentioned" className="flex-row flex-wrap gap-1 px-2 pt-2">
            {named.map((mention) => (
              <MentionChip key={`${mention.kind}:${mention.id}`} kind={mention.kind} label={mention.label}>
                <Pressable
                  accessibilityRole="button"
                  accessibilityLabel={`Remove ${mention.label}`}
                  hitSlop={8}
                  onPress={() => {
                    setMentions(mentions.filter((other) => other !== mention))
                    // only this mention's own "@label", not a longer one that starts the same (@ENG-1 in @ENG-12)
                    const next = removeMention(draft, mention.label)
                    place(next.text, next.cursor)
                  }}
                >
                  <Icon name="close" size={12} color={colors.primary} />
                </Pressable>
              </MentionChip>
            ))}
          </View>
        ) : null}
        <View className="flex-row items-end gap-2 pr-1.5">
          <TextInput
            ref={inputRef}
            value={draft}
            selection={selection}
            onChangeText={(text) => {
              setDraft(text)
              setDismissed(null)
            }}
            onSelectionChange={(event) => {
              setCursor(event.nativeEvent.selection.end)
              if (selection) setSelection(undefined)
            }}
            placeholder={waiting ? 'Answer the change above first' : 'Ask, or type / or @…'}
            placeholderTextColor={colors.mutedForeground}
            selectionColor={colors.primary}
            keyboardAppearance={scheme}
            editable={!waiting}
            multiline
            accessibilityLabel="Message to Ask AI"
            className="max-h-40 min-h-10 flex-1 px-3 py-2 font-noto text-[16px] leading-[24px] text-foreground"
          />
          <View className="pb-1.5">
            {running ? (
              <IconButton icon="square" label="Stop" variant="ghost" size={32} iconSize={18} onPress={onStop} />
            ) : (
              <IconButton icon="arrowUp" label="Send" variant="primary" size={32} iconSize={18} disabled={!draft.trim() || waiting} onPress={send} />
            )}
          </View>
        </View>
      </View>
      <Text className="mt-1.5 text-center text-[11px] text-muted-foreground">Changes wait for your approval. Answers can be wrong.</Text>
    </View>
  )
}

function MenuRow({ label, selected, onPress, children }: { label: string; selected?: boolean; onPress: () => void; children: React.ReactNode }) {
  return (
    <Pressable accessibilityRole="menuitem" accessibilityLabel={label} accessibilityState={{ selected }} onPress={onPress} className="min-h-10 flex-row items-center gap-2 px-3 py-2 active:bg-muted">
      {children}
    </Pressable>
  )
}

/** A mention as a chip: its kind's icon and its label, as plain text. */
export function MentionChip({ kind, label, children }: { kind: MentionKind; label: string; children?: React.ReactNode }) {
  const { colors } = useTheme()
  return (
    <View accessibilityLabel={`${KIND_NAME[kind]}: ${label}`} className="max-w-full flex-row items-center gap-1 rounded-md bg-primary/10 px-1.5 py-0.5">
      <Icon name={KIND_ICON[kind]} size={12} color={colors.primary} />
      <Text numberOfLines={1} className="shrink text-[12px] font-noto-medium text-primary">
        {label}
      </Text>
      {children}
    </View>
  )
}
