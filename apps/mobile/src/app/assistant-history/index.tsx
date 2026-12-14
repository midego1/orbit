import { type InfiniteData, useQueryClient } from '@tanstack/react-query'
import { router } from 'expo-router'
import { useMemo, useState } from 'react'
import { FlatList, Pressable, View } from 'react-native'

import { Header } from '../../components/assistant/AssistantView'
import { ActionSheet, ConfirmDialog, type ConfirmRequest, PromptDialog, type PromptRequest } from '../../components/settings/Dialog'
import { type AssistantStatus, assistantKeys, assistantProblem, type ConversationPage, type ConversationSummary, deleteConversation, renameConversation } from '../../data/assistant-api'
import { chatTitle, filterConversations, UNTITLED } from '../../data/assistant-composer'
import { relativeAgo } from '../../data/format'
import { useAssistantHistory } from '../../hooks/assistant'
import { useOrbit } from '../../orbit-context'
import { Button, IconButton, Input, LoadingView, SafeAreaView, Text } from '../../ui'

type Pages = InfiniteData<ConversationPage, string | null>

/**
 * Ask AI's history at phone size (the web's `AssistantHistory.tsx`): the member's earlier chats in this workspace (the
 * server keeps them 30 days, for that member only), newest use first. Search filters the loaded titles; a row opens its
 * chat read-only (the open one goes back to it); rename and delete are in the row's menu. Titles are plain text.
 */
export default function AssistantHistoryScreen() {
  const { client, workspaceId } = useOrbit()
  const queryClient = useQueryClient()
  const history = useAssistantHistory()
  const [filter, setFilter] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [menu, setMenu] = useState<ConversationSummary | null>(null)
  const [confirm, setConfirm] = useState<ConfirmRequest | null>(null)
  const [prompt, setPrompt] = useState<PromptRequest | null>(null)
  const conversations = useMemo(() => history.data?.pages.flatMap((page) => page.conversations) ?? [], [history.data])
  const shown = filterConversations(conversations, filter)

  function patch(update: (rows: ConversationSummary[]) => ConversationSummary[]) {
    queryClient.setQueryData<Pages>(assistantKeys.history(workspaceId), (old) => (old ? { ...old, pages: old.pages.map((page) => ({ ...page, conversations: update(page.conversations) })) } : old))
  }

  function rename(conversation: ConversationSummary) {
    setPrompt({
      title: 'Rename chat',
      label: 'Chat name',
      initial: chatTitle(conversation) === UNTITLED ? '' : chatTitle(conversation),
      confirmLabel: 'Save',
      onSubmit: async (title) => {
        try {
          const renamed = await renameConversation(client, workspaceId, conversation.id, title)
          patch((rows) => rows.map((row) => (row.id === conversation.id ? { ...row, title: renamed.title } : row)))
          // the open chat keeps its new name too
          queryClient.setQueryData<AssistantStatus>(assistantKeys.status(workspaceId), (old) => (old?.conversation?.id === conversation.id ? { ...old, conversation: { ...old.conversation, title: renamed.title } } : old))
        } catch (failure) {
          throw new Error(assistantProblem(failure, 'The chat could not be renamed.'))
        }
      },
    })
  }

  function remove(conversation: ConversationSummary) {
    setConfirm({
      title: 'Delete this chat?',
      // plain text: the title is the member's own message
      description: `“${chatTitle(conversation)}” and its messages are deleted for good. Changes Ask AI made in it stay.`,
      confirmLabel: 'Delete',
      danger: true,
      onConfirm: () => {
        setError(null)
        deleteConversation(client, workspaceId, conversation.id).then(
          () => {
            patch((rows) => rows.filter((row) => row.id !== conversation.id))
            // the open chat is gone: the chat screen starts a new one
            if (conversation.active) queryClient.setQueryData<AssistantStatus>(assistantKeys.status(workspaceId), (old) => (old ? { ...old, conversation: null } : old))
          },
          (failure: unknown) => setError(assistantProblem(failure, 'The chat could not be deleted.')),
        )
      },
    })
  }

  function open(conversation: ConversationSummary) {
    if (conversation.active) router.back()
    else router.push(`/assistant-history/${conversation.id}`)
  }

  let body
  if (history.isPending) body = <LoadingView />
  else if (history.isError)
    body = (
      <View accessibilityRole="alert" className="items-start gap-2 p-4">
        <Text className="text-[13px] text-muted-foreground">The chats could not be loaded.</Text>
        <Button label="Try again" variant="outline" size="sm" onPress={() => void history.refetch()} />
      </View>
    )
  else if (conversations.length === 0)
    body = (
      <View className="gap-1 p-4">
        <Text className="font-noto-semibold text-[14px]">No earlier chats yet</Text>
        <Text className="text-[13px] text-muted-foreground">Your chats with Ask AI show here for 30 days. Only you can see them.</Text>
      </View>
    )
  else
    body = (
      <FlatList
        data={shown}
        keyExtractor={(conversation) => conversation.id}
        accessibilityLabel="Earlier chats"
        keyboardShouldPersistTaps="handled"
        contentContainerClassName="px-2 pb-4"
        renderItem={({ item }) => <HistoryRow conversation={item} onOpen={() => open(item)} onMenu={() => setMenu(item)} />}
        ListEmptyComponent={<Text className="px-2 py-6 text-[13px] text-muted-foreground">{`No chats match “${filter.trim()}”.`}</Text>}
        ListFooterComponent={
          history.hasNextPage ? (
            <View className="items-center gap-2 px-2 pt-3">
              {filter.trim() ? <Text className="text-[12px] text-muted-foreground">Search covers the chats loaded so far. Load older chats to search them too.</Text> : null}
              <Button label={history.isFetchingNextPage ? 'Loading…' : 'Load older chats'} variant="ghost" size="sm" disabled={history.isFetchingNextPage} onPress={() => void history.fetchNextPage()} />
            </View>
          ) : undefined
        }
      />
    )

  return (
    <SafeAreaView edges={['top', 'left', 'right', 'bottom']} className="flex-1 bg-background">
      <Header title="History" back="Back to the chat" />
      {conversations.length > 0 ? (
        <View className="px-3 pt-3 pb-2">
          <Input
            value={filter}
            onChangeText={setFilter}
            placeholder="Search chats"
            accessibilityLabel="Search chats"
            autoCapitalize="none"
            autoCorrect={false}
            returnKeyType="search"
          />
        </View>
      ) : null}
      {error ? (
        <View accessibilityRole="alert" className="mx-3 mb-2 rounded-md bg-destructive/10 px-3 py-1.5">
          <Text className="text-[12px] text-destructive">{error}</Text>
        </View>
      ) : null}
      {body}
      <ActionSheet
        visible={menu !== null}
        title={menu ? chatTitle(menu) : undefined}
        onClose={() => setMenu(null)}
        actions={
          menu
            ? [
                { label: 'Rename', icon: 'edit', onPress: () => rename(menu) },
                { label: 'Delete', icon: 'trash', destructive: true, onPress: () => remove(menu) },
              ]
            : []
        }
      />
      <ConfirmDialog request={confirm} onClose={() => setConfirm(null)} />
      <PromptDialog request={prompt} onClose={() => setPrompt(null)} />
    </SafeAreaView>
  )
}

function HistoryRow({ conversation, onOpen, onMenu }: { conversation: ConversationSummary; onOpen: () => void; onMenu: () => void }) {
  const title = chatTitle(conversation)
  return (
    <View className={`min-h-12 flex-row items-center rounded-md pr-1 ${conversation.active ? 'bg-muted/60' : ''}`}>
      <Pressable
        accessibilityRole="button"
        accessibilityState={{ selected: conversation.active }}
        accessibilityHint={conversation.active ? 'The current chat' : 'Opens the chat read-only'}
        onPress={onOpen}
        onLongPress={onMenu}
        className="min-w-0 flex-1 gap-0.5 rounded-md px-2 py-2 active:bg-muted"
      >
        <Text numberOfLines={1} className="text-[13px] text-foreground">
          {title}
        </Text>
        <Text className="text-[12px] text-muted-foreground">{`${conversation.active ? 'Current chat · ' : ''}${relativeAgo(conversation.updated_at)}`}</Text>
      </Pressable>
      <IconButton icon="more" label={`Actions for “${title}”`} size={32} iconSize={18} onPress={onMenu} />
    </View>
  )
}
