import { router, useLocalSearchParams } from 'expo-router'
import { useEffect, useMemo, useState } from 'react'
import { ScrollView, View } from 'react-native'

import { Step, useNames } from '../../components/assistant/AssistantSteps'
import { Header, MessageView } from '../../components/assistant/AssistantView'
import { fromStored } from '../../data/assistant'
import { type AssistantConversation, assistantProblem, continueConversation } from '../../data/assistant-api'
import { chatTitle } from '../../data/assistant-composer'
import { useEarlierChat, useShowConversation } from '../../hooks/assistant'
import { useOrbit } from '../../orbit-context'
import { useTheme } from '../../theme'
import { Button, HelpTip, Icon, LoadingView, SafeAreaView, Text } from '../../ui'

/** Back to the open chat: two screens down (chat, history, this one), so it keeps the page it was opened from. */
function backToChat() {
  router.dismiss(2)
}

/**
 * An earlier chat of the history, read-only: its stored messages and the server's cards as they were, without Undo
 * or approvals. Continue makes it the open chat again (a change it asked for that was not approved has expired on the
 * server: Ask AI asks again).
 */
export default function EarlierChatScreen() {
  const { id } = useLocalSearchParams<{ id: string }>()
  const opened = useEarlierChat(id)
  const show = useShowConversation()
  const active = opened.data?.active ? opened.data : null

  // the server says this is the open chat after all (continued on another device): show it live
  useEffect(() => {
    if (!active) return
    show(active)
    backToChat()
  }, [active, show])

  let body
  if (opened.isPending || active) body = <LoadingView />
  else if (opened.isError)
    body = (
      <View className="flex-1 justify-end gap-3 p-4">
        <Text className="font-noto-semibold text-[14px]">This chat could not be opened</Text>
        <Text className="text-[13px] text-muted-foreground">{assistantProblem(opened.error, 'Try again later.')}</Text>
        <View className="flex-row">
          <Button label="Back to the history" variant="outline" size="sm" onPress={() => router.back()} />
        </View>
      </View>
    )
  else return <Earlier conversation={opened.data} />
  return (
    <SafeAreaView edges={['top', 'left', 'right', 'bottom']} className="flex-1 bg-background">
      <Header title="History" back="Back to the history" />
      {body}
    </SafeAreaView>
  )
}

function Earlier({ conversation }: { conversation: AssistantConversation }) {
  const { client, workspaceId } = useOrbit()
  const { colors } = useTheme()
  const names = useNames()
  const show = useShowConversation()
  const thread = useMemo(() => fromStored(conversation.messages), [conversation.messages])
  const [continuing, setContinuing] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function resume() {
    setContinuing(true)
    setError(null)
    try {
      show(await continueConversation(client, workspaceId, conversation.id))
      backToChat()
    } catch (failure) {
      setError(assistantProblem(failure, 'This chat could not be continued.'))
      setContinuing(false)
    }
  }

  return (
    <SafeAreaView edges={['top', 'left', 'right', 'bottom']} className="flex-1 bg-background">
      <Header title={chatTitle(conversation)} back="Back to the history" />
      <ScrollView className="flex-1" contentContainerClassName="grow px-4 py-4 gap-3">
        {thread.messages.map((message) => (
          // read-only: a call that still waits shows as a step, and the summary has no Undo
          <MessageView key={message.id} message={message} renderCall={(call) => <Step key={call.id} call={call} thread={thread} names={names} undo={null} />} />
        ))}
      </ScrollView>
      <View className="gap-2 border-t border-border bg-card px-3 pt-2 pb-2">
        {error ? (
          <View accessibilityRole="alert" className="rounded-md bg-destructive/10 px-3 py-1.5">
            <Text className="text-[12px] text-destructive">{error}</Text>
          </View>
        ) : null}
        <View className="flex-row items-center gap-2">
          <Text className="text-[12px] text-muted-foreground">An earlier chat</Text>
          <HelpTip text="Read-only. Continue it to ask more. A change it asked for that you did not approve has expired: Ask AI asks again." label="About earlier chats">
            <Icon name="infoCircle" size={13} color={colors.mutedForeground} />
          </HelpTip>
          <View className="flex-1" />
          <Button label={continuing ? 'Continuing…' : 'Continue this chat'} size="sm" disabled={continuing} onPress={() => void resume()} />
        </View>
      </View>
    </SafeAreaView>
  )
}
