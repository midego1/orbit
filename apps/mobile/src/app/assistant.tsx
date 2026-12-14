import { router, useFocusEffect, useLocalSearchParams } from 'expo-router'
import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { AccessibilityInfo, Animated, Platform, Pressable, ScrollView, type ScrollViewInstance, type TextInputInstance, View } from 'react-native'

import { Step, useNames } from '../components/assistant/AssistantSteps'
import { appRoute, droppedNote, isOpenPrompt, suggestionsFor, webPage, type CallPart, type ChatMessage, type Run, type Suggestion } from '../data/assistant'
import { modelName } from '../data/ai-api'
import type { AssistantConversation } from '../data/assistant-api'
import { parseToolResult } from '../data/assistant-steps'
import { markdownToText } from '../data/markdown'
import { useAssistantChat, useAssistantStatus, useNewChat } from '../hooks/assistant'
import { assistantColors, useTheme } from '../theme'
import { Button, HelpTip, Icon, IconButton, KeyboardSpace, LoadingView, PaneHeader, SafeAreaView, Spinner, Text, useReduceMotion } from '../ui'
import { TextInput } from '../ui/scaled'

/**
 * Ask AI at phone size: the member's open chat, as the web's panel shows it. Answers stream in over AG-UI; each change
 * waits for the member's approval (one card, or one card per change of a batch), and the changes a message made end in
 * a summary with Undo. The screen opens over the one it came from (`from`, its route), whose page the server reads for
 * "this task" or "this doc".
 */
export default function AssistantScreen() {
  const { from } = useLocalSearchParams<{ from?: string }>()
  const page = webPage(typeof from === 'string' ? from : '/')
  const status = useAssistantStatus()
  const newChat = useNewChat()
  const ready = status.data?.setup === 'ready'
  const conversation = status.data?.conversation ?? null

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
  else return <Chat key={conversation.id} conversation={conversation} page={page} onNewChat={() => void newChat.start()} newChatPending={newChat.pending} />
  return (
    <SafeAreaView edges={['top', 'left', 'right', 'bottom']} className="flex-1 bg-background">
      <Header />
      {body}
    </SafeAreaView>
  )
}

function Header({ onNewChat, newChatDisabled }: { onNewChat?: () => void; newChatDisabled?: boolean }) {
  const { colors } = useTheme()
  return (
    <PaneHeader className="min-h-12 gap-1 px-2">
      <IconButton icon="chevronLeft" label="Close Ask AI" size={32} iconSize={20} onPress={() => (router.canGoBack() ? router.back() : router.navigate('/'))} />
      <Icon name="sparkles" size={16} color={colors.primary} />
      <Text numberOfLines={1} className="ml-1 flex-1 font-noto-semibold text-[13px]">
        Ask AI
      </Text>
      {onNewChat ? <IconButton icon="edit2" label="New chat" size={32} iconSize={18} disabled={newChatDisabled} onPress={onNewChat} /> : null}
    </PaneHeader>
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

function Chat({ conversation, page, onNewChat, newChatPending }: { conversation: AssistantConversation; page: string; onNewChat: () => void; newChatPending: boolean }) {
  const { colors, scheme } = useTheme()
  const names = useNames()
  const { thread, run, send, answer, stop, undo } = useAssistantChat(conversation, page)
  const [draft, setDraft] = useState('')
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

  function submit(text: string) {
    if (send(text)) setDraft('')
  }

  function suggest(suggestion: Suggestion) {
    if (isOpenPrompt(suggestion.prompt)) {
      setDraft(suggestion.prompt)
      input.current?.focus()
      return
    }
    submit(suggestion.prompt)
  }

  return (
    <SafeAreaView edges={['top', 'left', 'right', 'bottom']} className="flex-1 bg-background">
      <Header onNewChat={empty ? undefined : onNewChat} newChatDisabled={running || newChatPending} />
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
        <View className="border-t border-border bg-card px-3 pt-2 pb-2">
          <View className="flex-row items-end gap-2 rounded-xl border border-border bg-background pr-1.5">
            <TextInput
              ref={input}
              value={draft}
              onChangeText={setDraft}
              placeholder={waiting ? 'Answer the change above first' : 'Ask about your work…'}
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
                <IconButton icon="square" label="Stop" variant="ghost" size={32} iconSize={18} onPress={stop} />
              ) : (
                <IconButton icon="arrowUp" label="Send" variant="primary" size={32} iconSize={18} disabled={!draft.trim() || waiting} onPress={() => submit(draft)} />
              )}
            </View>
          </View>
          <Text className="mt-1.5 text-center text-[11px] text-muted-foreground">Changes wait for your approval. Answers can be wrong.</Text>
        </View>
      </KeyboardSpace>
    </SafeAreaView>
  )
}

function MessageView({ message, renderCall }: { message: ChatMessage; renderCall: (call: CallPart) => ReactNode }) {
  if (message.role === 'user') {
    const text = message.parts.map((part) => (part.kind === 'text' ? part.text : '')).join('')
    return (
      <View className="max-w-[85%] items-end self-end">
        <View className="rounded-lg bg-muted px-3 py-2">
          <Text selectable className="text-[13px] text-foreground">
            {text}
          </Text>
        </View>
        {message.mentionsDropped ? <Text className="mt-1 text-right text-[11px] text-muted-foreground">{droppedNote(message.mentionsDropped)}</Text> : null}
      </View>
    )
  }
  return (
    <View className="w-full gap-2">
      {message.parts.map((part, index) =>
        part.kind === 'call' ? (
          renderCall(part)
        ) : part.text.trim() ? (
          <Text key={index} selectable className="text-[13px] leading-[20px] text-foreground">
            {markdownToText(part.text)}
          </Text>
        ) : null,
      )}
    </View>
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
