/** The parts of the Ask AI screens that the open chat and an earlier, read-only chat share. */
import { router } from 'expo-router'
import type { ReactNode } from 'react'
import { View } from 'react-native'

import { type CallPart, type ChatMessage, droppedNote } from '../../data/assistant'
import { mentionSegments } from '../../data/assistant-composer'
import { markdownToText } from '../../data/markdown'
import { useTheme } from '../../theme'
import { Icon, IconButton, PaneHeader, Text } from '../../ui'

/** The screen's header: back, the sparkles, the title, and the screen's own buttons. */
export function Header({ title = 'Ask AI', back = 'Close Ask AI', children }: { title?: string; back?: string; children?: ReactNode }) {
  const { colors } = useTheme()
  return (
    <PaneHeader className="min-h-12 gap-1 px-2">
      <IconButton icon="chevronLeft" label={back} size={32} iconSize={20} onPress={() => (router.canGoBack() ? router.back() : router.navigate('/'))} />
      <Icon name="sparkles" size={16} color={colors.primary} />
      <Text numberOfLines={1} className="ml-1 flex-1 font-noto-semibold text-[13px]">
        {title}
      </Text>
      {children}
    </PaneHeader>
  )
}

/** One message: the member's text with its mentions as chips, or an answer's text and steps. */
export function MessageView({ message, renderCall }: { message: ChatMessage; renderCall: (call: CallPart) => ReactNode }) {
  if (message.role === 'user') {
    const text = message.parts.map((part) => (part.kind === 'text' ? part.text : '')).join('')
    return (
      <View className="max-w-[85%] items-end self-end">
        <View className="rounded-lg bg-muted px-3 py-2">
          <Text selectable className="text-[13px] text-foreground">
            {/* plain text only: a mention is the member's own "@label" text, shown as a chip */}
            {mentionSegments(text, message.mentions).map((segment, index) =>
              segment.mention ? (
                <Text key={index} className="rounded-md bg-primary/10 font-noto-medium text-primary">
                  {segment.text}
                </Text>
              ) : (
                segment.text
              ),
            )}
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
