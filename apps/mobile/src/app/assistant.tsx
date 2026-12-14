import { useQueryClient } from '@tanstack/react-query'
import { router, useFocusEffect, useLocalSearchParams } from 'expo-router'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { AccessibilityInfo, Animated, Platform, Pressable, ScrollView, type ScrollViewInstance, type TextInputInstance, View } from 'react-native'

import { AssistantComposer, type ChatModels } from '../components/assistant/AssistantComposer'
import { Step, useNames } from '../components/assistant/AssistantSteps'
import { Header, MessageView } from '../components/assistant/AssistantView'
import { appRoute, isOpenPrompt, suggestionsFor, webPage, type ChatMessage, type Run, type Suggestion } from '../data/assistant'
import { modelName } from '../data/ai-api'
import { type AssistantConversation, type AssistantStatus, assistantKeys, assistantProblem, setChatModel } from '../data/assistant-api'
import type { Mention } from '../data/assistant-composer'
import { parseToolResult } from '../data/assistant-steps'
import { useAssistantChat, useAssistantStatus, useNewChat } from '../hooks/assistant'
import { useOrbit } from '../orbit-context'
import { assistantColors, useTheme } from '../theme'
import { Button, HelpTip, Icon, IconButton, KeyboardSpace, LoadingView, PickerSheet, SafeAreaView, Spinner, Text, useReduceMotion } from '../ui'

/**
 * Ask AI at phone size: the member's open chat, as the web's panel shows it. Answers stream in over AG-UI; each change
 * waits for the member's approval (one card, or one card per change of a batch), and the changes a message made end in
 * a summary with Undo. The screen opens over the one it came from (`from`, its route), whose page the server reads for
 * "this task" or "this doc". The composer has the web's "/" commands and "@" mentions; the header has the chat's model
 * and the history of earlier chats.
 */
export default function AssistantScreen() {
  const { from } = useLocalSearchParams<{ from?: string }>()
  const page = webPage(typeof from === 'string' ? from : '/')
  const { client, workspaceId } = useOrbit()
  const queryClient = useQueryClient()
  const status = useAssistantStatus()
  const newChat = useNewChat()
  const ready = status.data?.setup === 'ready'
  const conversation = status.data?.conversation ?? null
  // what the last model pick did, under the chat (the web shows it as a toast)
  const [modelNote, setModelNote] = useState<string | null>(null)

  // back on this screen (from a page Ask AI showed): read the chat again; the app's return to the front does the same
  const { refetch } = status
  useFocusEffect(
    useCallback(() => {
      void refetch()
    }, [refetch]),
  )

  // no chat yet (first use, or the last one expired): start one
  useEffect(() => {
    if (ready && !conversation && !newChat.error && !newChat.pending) void newChat.start()
    // once per state
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ready, conversation, newChat.error])

  let body
  if (status.isPending || (ready && !conversation && !newChat.error)) body = <LoadingView />
  else if (status.isError || newChat.error)
    body = (
      <View className="flex-1 justify-end gap-3 p-4">
        <Text className="font-noto-semibold text-[14px]">Ask AI is not available right now</Text>
        <Text className="text-[13px] text-muted-foreground">{newChat.error ?? 'The conversation could not be loaded.'}</Text>
        <View className="flex-row">
          <Button
            label="Try again"
            variant="outline"
            size="sm"
            onPress={() => {
              newChat.clearError()
              void status.refetch()
            }}
          />
        </View>
      </View>
    )
  else if (!ready || !conversation) body = <NeedsKey setup={status.data.setup} canManage={status.data.can_manage} />
  else {
    const open = conversation
    const key = assistantKeys.status(workspaceId)
    // the chat's model, as the server stored it (a pick it refuses changes nothing)
    const chatModels: ChatModels = {
      model: open.model,
      models: status.data.models,
      onPick: (model) => {
        if (model === open.model) return
        setChatModel(client, workspaceId, open.id, model)
          .then((picked) => {
            queryClient.setQueryData<AssistantStatus>(key, (old) => (old ? { ...old, models: picked.models, conversation: old.conversation ? { ...old.conversation, model: picked.model } : null } : old))
            setModelNote(`This chat now uses ${modelName(picked.model)}.`)
          })
          .catch((error: unknown) => {
            setModelNote(assistantProblem(error, 'The model could not be changed.'))
            void status.refetch()
          })
      },
    }
    return (
      <Chat
        key={conversation.id}
        conversation={conversation}
        page={page}
        chatModels={chatModels}
        modelNote={modelNote}
        setModelNote={setModelNote}
        onNewChat={() => {
          setModelNote(null)
          void newChat.start()
        }}
        newChatPending={newChat.pending}
      />
    )
  }
  return (
    <SafeAreaView edges={['top', 'left', 'right', 'bottom']} className="flex-1 bg-background">
      <Header />
      {body}
    </SafeAreaView>
  )
}

/** The chat's model in the header: a sheet of the allowed models, or a plain label (a tap says why) when only one is. */
function ModelButton({ chatModels, disabled }: { chatModels: ChatModels; disabled: boolean }) {
  const { colors } = useTheme()
  const [open, setOpen] = useState(false)
  const name = modelName(chatModels.model)
  const label = (
    <View className="h-8 max-w-28 flex-row items-center gap-0.5 rounded-md px-1.5">
      <Text numberOfLines={1} className="shrink text-[12px] text-muted-foreground">
        {name}
      </Text>
      {chatModels.models.length > 1 ? <Icon name="arrowDown2" size={12} color={colors.mutedForeground} /> : null}
    </View>
  )
  if (chatModels.models.length < 2)
    return (
      <HelpTip text={`This chat uses ${name}. A workspace owner or admin can allow other models in Settings → AI.`} label={`Model: ${name}`}>
        {label}
      </HelpTip>
    )
  return (
    <>
      <Pressable accessibilityRole="button" accessibilityLabel={`Model: ${name}`} accessibilityHint={disabled ? 'The model can change when Ask AI is done' : undefined} disabled={disabled} onPress={() => setOpen(true)} className={`rounded-md active:bg-muted ${disabled ? 'opacity-50' : ''}`}>
        {label}
      </Pressable>
      <PickerSheet
        visible={open}
        title="Model of this chat"
        options={chatModels.models.map((model) => ({ key: model, label: modelName(model), selected: model === chatModels.model }))}
        onSelect={(model) => {
          setOpen(false)
          chatModels.onPick(model)
        }}
        onClose={() => setOpen(false)}
      />
    </>
  )
}

function NeedsKey({ setup, canManage }: { setup: string; canManage: boolean }) {
  const text =
    setup === 'no_app_key'
      ? 'The server cannot open this workspace’s API key. A workspace owner or admin can enter it again in Settings → AI.'
      : canManage
        ? 'Ask AI runs on Anthropic’s Claude models with this workspace’s own API key. Add the key in Settings → AI.'
        : 'Ask AI runs on Anthropic’s Claude models with this workspace’s own API key. A workspace owner or admin can add it in Settings → AI.'
  return (
    <View className="flex-1 justify-end gap-3 p-4">
      <Text className="font-noto-semibold text-[14px]">Ask AI needs an API key</Text>
      <Text className="text-[13px] text-muted-foreground">{text}</Text>
      {canManage ? (
        <View className="flex-row">
          <Button label="Open Settings → AI" variant="outline" size="sm" onPress={() => router.navigate('/settings/ai')} />
        </View>
      ) : null}
    </View>
  )
}

/** The page steps of the chat (a link the server sent back), oldest first. */
function pageSteps(messages: readonly ChatMessage[]): { id: string; route: string }[] {
  const steps: { id: string; route: string }[] = []
  for (const message of messages)
    for (const part of message.parts) {
      if (part.kind !== 'call' || part.result === undefined || (part.tool !== 'navigate' && part.tool !== 'open_page')) continue
      const result = parseToolResult(part.result)
      const route = appRoute(result !== null && typeof result === 'object' ? (result as { url?: unknown }).url : null)
      if (route) steps.push({ id: part.id, route })
    }
  return steps
}

function Chat({ conversation, page, chatModels, modelNote, setModelNote, onNewChat, newChatPending }: {
  conversation: AssistantConversation
  page: string
  chatModels: ChatModels
  modelNote: string | null
  setModelNote: (note: string | null) => void
  onNewChat: () => void
  newChatPending: boolean
}) {
  const { colors } = useTheme()
  const names = useNames()
  const { thread, run, send, answer, stop, undo } = useAssistantChat(conversation, page)
  const [draft, setDraft] = useState('')
  const [mentions, setMentions] = useState<Mention[]>([])
  // what a model pick did (or why not) is read out: VoiceOver has no live regions
  useEffect(() => {
    if (Platform.OS === 'ios' && modelNote) AccessibilityInfo.announceForAccessibility(modelNote)
  }, [modelNote])
  const scroll = useRef<ScrollViewInstance>(null)
  const input = useRef<TextInputInstance>(null)
  const { messages, running, interrupt } = thread
  const empty = messages.length === 0
  const waiting = interrupt !== null
  const last = messages.at(-1)
  const callInFlight = last?.role === 'assistant' && last.parts.some((part) => part.kind === 'call' && part.result === undefined)
  const thinking = running && !callInFlight && run.state === 'thinking'
  const answered = !empty && !running && !waiting && last?.role === 'assistant' && draft === ''
  const suggestions = suggestionsFor(page)

  // a page Ask AI shows during a run: a link here (the phone stays in the chat); pages of earlier runs do not count
  const seen = useRef<Set<string> | null>(null)
  const steps = pageSteps(messages)
  if (seen.current === null) seen.current = new Set(steps.map((step) => step.id))
  const pageLink = steps.filter((step) => !seen.current!.has(step.id)).at(-1)?.route ?? null

  function submit(text: string, picked: Mention[] = []): boolean {
    if (!send(text, picked)) return false
    setModelNote(null)
    return true
  }

  function suggest(suggestion: Suggestion) {
    if (isOpenPrompt(suggestion.prompt)) {
      setDraft(suggestion.prompt)
      input.current?.focus()
      return
    }
    // a closed prompt goes as it is, in place of the draft
    if (submit(suggestion.prompt)) {
      setDraft('')
      setMentions([])
    }
  }

  return (
    <SafeAreaView edges={['top', 'left', 'right', 'bottom']} className="flex-1 bg-background">
      <Header>
        <ModelButton chatModels={chatModels} disabled={running} />
        <IconButton icon="clock" label="History" size={32} iconSize={18} onPress={() => router.push('/assistant-history')} />
        {empty ? null : <IconButton icon="edit2" label="New chat" size={32} iconSize={18} disabled={running || newChatPending} onPress={onNewChat} />}
      </Header>
      <StatusLine run={run} />
      <KeyboardSpace className="flex-1">
        <ScrollView ref={scroll} className="flex-1" contentContainerClassName="grow px-4 py-4 gap-3" keyboardShouldPersistTaps="handled" onContentSizeChange={() => scroll.current?.scrollToEnd({ animated: false })}>
          {empty ? (
            <View className="flex-1 justify-end gap-3 pb-2">
              <Text className="font-noto-semibold text-[14px]">What can Ask AI do for you?</Text>
              <Text className="text-[13px] text-muted-foreground">Ask about your tasks, docs and chats, or tell it what to change. You approve each change before it is made.</Text>
              <View accessibilityLabel="Suggestions" className="gap-1.5">
                {suggestions.map((suggestion) => (
                  <Pressable key={suggestion.label} accessibilityRole="button" onPress={() => suggest(suggestion)} className="rounded-lg border border-border bg-background px-3 py-2 active:bg-muted">
                    <Text className="text-[13px] text-foreground">{suggestion.label}</Text>
                  </Pressable>
                ))}
              </View>
            </View>
          ) : (
            messages.map((message) => (
              <MessageView
                key={message.id}
                message={message}
                renderCall={(call) => <Step key={call.id} call={call} thread={thread} names={names} undo={undo} onAnswer={answer} />}
              />
            ))
          )}
          {thinking && !empty ? (
            // seen, not read out: the status line already announces it
            <View accessibilityElementsHidden importantForAccessibility="no-hide-descendants" className="flex-row items-center gap-2">
              <Spinner color={colors.mutedForeground} />
              <Text className="text-[13px] text-muted-foreground">Thinking…</Text>
            </View>
          ) : null}
        </ScrollView>
        {/* a live region (TalkBack) that stays mounted; VoiceOver hears the note from the effect above */}
        <View accessibilityLiveRegion="polite">{modelNote ? <Text className="mx-3 mb-2 text-[12px] text-muted-foreground">{modelNote}</Text> : null}</View>
        {thread.fallback ? (
          <Text className="mx-3 mb-2 text-[12px] text-muted-foreground">{`${modelName(thread.fallback.previous)} is no longer allowed in this workspace, so this chat now uses ${modelName(thread.fallback.model)}.`}</Text>
        ) : null}
        {thread.error ? (
          <View accessibilityRole="alert" className="mx-3 mb-2 rounded-md bg-destructive/10 px-3 py-1.5">
            <Text className="text-[12px] text-destructive">{thread.error.message}</Text>
          </View>
        ) : null}
        {pageLink ? (
          <Pressable accessibilityRole="link" onPress={() => router.push(pageLink as never)} className="mx-3 mb-2 flex-row items-center gap-1.5 rounded-md border border-border px-3 py-2 active:bg-muted">
            <Icon name="arrowUpRight" size={14} color={colors.primary} />
            <Text className="text-[12px] text-foreground">Ask AI wants to show you a page: go there</Text>
          </Pressable>
        ) : null}
        {answered ? (
          // a row as tall as its chips (a horizontal ScrollView otherwise takes the free height)
          <ScrollView horizontal showsHorizontalScrollIndicator={false} accessibilityLabel="Suggestions" className="mb-2" style={{ flexGrow: 0, flexShrink: 0 }} contentContainerClassName="items-center gap-1.5 px-3">
            {suggestions.slice(0, 3).map((suggestion) => (
              <Pressable key={suggestion.label} accessibilityRole="button" onPress={() => suggest(suggestion)} className="rounded-full border border-border px-2.5 py-1 active:bg-muted">
                <Text className="text-[12px] text-muted-foreground">{suggestion.label}</Text>
              </Pressable>
            ))}
          </ScrollView>
        ) : null}
        <AssistantComposer
          page={page}
          draft={draft}
          setDraft={setDraft}
          mentions={mentions}
          setMentions={setMentions}
          inputRef={input}
          running={running}
          waiting={waiting}
          onSend={submit}
          onStop={stop}
          // "/new" in a chat without messages only clears the field, as the header has no New chat there
          onNewChat={() => (empty ? undefined : onNewChat())}
          newChatDisabled={running || newChatPending}
          // while a run works the model stays: "/model …" says so instead of picking
          chatModels={running ? { ...chatModels, onPick: () => setModelNote('The model can change when Ask AI is done.') } : chatModels}
        />
      </KeyboardSpace>
    </SafeAreaView>
  )
}

/** What Ask AI does now, in its state's colour: a line under the header with a thin bar that breathes while it works
    (still while a change waits, or when the member asked for less motion). */
function StatusLine({ run }: { run: Run }) {
  const { colors, scheme } = useTheme()
  const reduceMotion = useReduceMotion()
  const pulse = useRef(new Animated.Value(1)).current
  const moving = run.state === 'thinking' || run.state === 'changing'
  useEffect(() => {
    if (!moving || reduceMotion) {
      pulse.setValue(1)
      return
    }
    const loop = Animated.loop(
      Animated.sequence([
        Animated.timing(pulse, { toValue: 0.35, duration: 900, useNativeDriver: true }),
        Animated.timing(pulse, { toValue: 1, duration: 900, useNativeDriver: true }),
      ]),
    )
    loop.start()
    return () => loop.stop()
  }, [moving, reduceMotion, pulse])
  const tone = useMemo(() => {
    const palette = assistantColors[scheme]
    return run.state === 'waiting' ? palette.waiting : run.state === 'changing' ? palette.changing : palette.thinking
  }, [run.state, scheme])
  // VoiceOver has no live regions: the line is read out when its text changes (TalkBack reads the region below)
  useEffect(() => {
    if (Platform.OS === 'ios' && run.text) AccessibilityInfo.announceForAccessibility(run.text)
  }, [run.text])
  // the live region stays mounted while idle (empty), so a new state is announced as a change, not as a new element
  if (run.state === 'idle') return <View accessibilityLiveRegion="polite" />
  return (
    <View accessibilityRole="text" accessibilityLiveRegion="polite" accessibilityLabel={run.text} className="border-b border-border">
      <Animated.View style={{ height: 2, backgroundColor: tone, opacity: pulse }} />
      <View className="flex-row items-center gap-2 px-4 py-1.5">
        <View className="size-2 rounded-full" style={{ backgroundColor: tone }} />
        <Text numberOfLines={1} className="flex-1 text-[12px]" style={{ color: run.state === 'waiting' ? tone : colors.mutedForeground }}>
          {run.text}
        </Text>
        {run.state === 'waiting' ? (
          <HelpTip text="Ask AI waits until you approve or decline the change below." label="About waiting">
            <Icon name="infoCircle" size={13} color={colors.mutedForeground} />
          </HelpTip>
        ) : null}
      </View>
    </View>
  )
}
