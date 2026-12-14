/**
 * One tool call of Ask AI, as on the web (`AssistantPanel.tsx` `Step`, `ApprovalCard`, `BatchApprovalCard.tsx`): a
 * step row with its result card, or the approval card while the call waits for the member. A batch of changes
 * (`propose_changes`) is one approval with a card per change, each with a checkbox; the answer names only the ids the
 * member keeps, never values.
 */
import { router } from 'expo-router'
import { useMemo, useState } from 'react'
import { Pressable, View } from 'react-native'

import { appRoute, callOutcome, waitingBatch, type CallPart, type Interrupt, type RunAnswer, type Thread } from '../../data/assistant'
import { BATCH_TOOL, outcomeLine, readBatchResult, readCard, readPreview, readTargets, SUMMARY_TOOL, type ApprovalPreview, type BatchItem } from '../../data/assistant-cards'
import { approvalLayout, describeStep, notOpened, parseToolResult, resultLine, type StepField, type StepOutcome, type StepView } from '../../data/assistant-steps'
import { useProjects, useStatuses } from '../../queries'
import { assistantColors, useTheme } from '../../theme'
import { Button, HelpTip, Icon, Spinner, Text } from '../../ui'
import { Checkbox } from '../settings/ProjectPicker'
import { Details, Fields, PreviewCard, ResultCard, SummaryCard, type UndoChanges } from './AssistantCards'

/** Project and status names by id, so a card says "Project: Website" and not an id. */
export function useNames(): ReadonlyMap<string, string> {
  const projects = useProjects()
  const statuses = useStatuses()
  return useMemo(() => {
    const names = new Map<string, string>()
    for (const project of projects.data ?? []) names.set(project.id, project.name)
    for (const status of statuses.data ?? []) names.set(status.id, status.name)
    return names
  }, [projects.data, statuses.data])
}

const OUTCOME_LABEL: Record<StepOutcome, string> = {
  running: 'Working',
  waiting: 'Waiting for your approval',
  done: 'Done',
  failed: 'Failed',
  declined: 'Declined',
  skipped: 'Not done',
}

function OutcomeIcon({ outcome }: { outcome: StepOutcome }) {
  const { colors } = useTheme()
  if (outcome === 'running') return <Spinner color={colors.mutedForeground} />
  if (outcome === 'done') return <Icon name="checkCircle" size={14} color={colors.primary} />
  if (outcome === 'failed') return <Icon name="closeCircle" size={14} color={colors.destructive} />
  return <Icon name="pauseCircle" size={14} color={colors.mutedForeground} />
}

export type StepProps = {
  call: CallPart
  thread: Pick<Thread, 'interrupt' | 'answers' | 'running'>
  names: ReadonlyMap<string, string>
  undo: UndoChanges
  /** Answers the waiting change; resolves once the resumed run ends. Absent in an earlier chat, which is read-only: a
      call that still waits there shows as a step, without Approve or Decline. */
  onAnswer?: (answer: RunAnswer) => Promise<void>
}

/** One tool call: a step row, or the approval card while the call waits for the member. */
export function Step({ call, thread, names, undo, onAnswer }: StepProps) {
  const { colors } = useTheme()
  const result = call.result === undefined ? undefined : parseToolResult(call.result)
  const outcome = callOutcome(call, thread)
  const interrupt: Interrupt | null = thread.interrupt?.toolCallId === call.id ? thread.interrupt : null
  const view = describeStep(call.tool, call.args, names, interrupt?.metadata.risk)
  // the server's card of this result (or the summary at the end of a message), never built from the model's text
  const card = outcome === 'done' ? readCard(result, call.tool) : null
  if (call.tool === SUMMARY_TOOL) return card?.kind === 'summary' ? <SummaryCard card={card} undo={undo} /> : null
  if (outcome === 'waiting' && interrupt && onAnswer) {
    const batch = call.tool === BATCH_TOOL ? waitingBatch(interrupt) : null
    if (batch) return <BatchApprovalCard items={batch} names={names} onDecide={(decision) => onAnswer(decision)} />
    return (
      <ApprovalCard
        view={view}
        preview={readPreview(interrupt.metadata.preview)}
        targets={readTargets(interrupt.metadata.targets)}
        allowable={interrupt.metadata.allowForConversation === true && view.risk === 'write'}
        onDecide={(approved, forChat) => onAnswer(forChat ? { approved, reason: 'allow_for_conversation' } : { approved })}
      />
    )
  }
  const linkOnly = outcome === 'done' && notOpened(call.tool, result)
  // only a link the server sent back opens a screen, never one from the call's own arguments
  const openRoute = outcome === 'done' && result !== null && typeof result === 'object' ? appRoute((result as { url?: unknown }).url) : null
  const batchResult = call.tool === BATCH_TOOL && outcome === 'done' ? readBatchResult(result) : null
  const line = outcome === 'declined' ? '' : card?.kind === 'tasks' ? (card.totals.tasks === 1 ? '1 result' : `${card.totals.tasks} results`) : batchResult ? outcomeLine(batchResult) : resultLine(result)
  const note = line === view.subject || linkOnly ? '' : line
  const isChange = view.risk !== 'read'
  return (
    <View className="min-w-0">
      <View className="min-w-0 flex-row items-center gap-2" accessibilityLabel={`${OUTCOME_LABEL[outcome]}: ${view.title}${view.subject ? ` ${view.subject}` : ''}`}>
        <View className="size-4 items-center justify-center">{linkOnly ? <Icon name="arrowUpRight" size={14} color={colors.mutedForeground} /> : <OutcomeIcon outcome={outcome} />}</View>
        <Text className={`text-[13px] ${outcome === 'running' ? 'text-muted-foreground' : 'text-foreground'}`}>{linkOnly ? 'Page not opened' : view.title}</Text>
        {view.subject && !linkOnly ? (
          <Text numberOfLines={1} className="min-w-0 flex-1 text-[13px] text-muted-foreground">
            {view.subject}
          </Text>
        ) : (
          <View className="flex-1" />
        )}
        {note && outcome === 'done' ? (
          <Text numberOfLines={1} className="max-w-[40%] text-[12px] text-muted-foreground">
            {note}
          </Text>
        ) : null}
        {openRoute ? (
          <Pressable accessibilityRole="link" accessibilityLabel="Open" hitSlop={8} onPress={() => router.push(openRoute as never)} className="size-6 items-center justify-center rounded-md active:bg-muted">
            <Icon name="arrowUpRight" size={14} color={colors.mutedForeground} />
          </Pressable>
        ) : null}
      </View>
      {outcome === 'declined' ? (
        <Text className="ml-6 text-[12px] text-muted-foreground">Declined</Text>
      ) : note && outcome !== 'done' ? (
        <Text className={`ml-6 text-[12px] ${outcome === 'failed' ? 'text-destructive' : 'text-muted-foreground'}`}>{note}</Text>
      ) : null}
      {card ? (
        <View className="mt-1.5 ml-6">
          <ResultCard card={card} undo={undo} />
        </View>
      ) : null}
      {/* a change keeps what it was, folded, so the record stays complete */}
      {isChange && outcome !== 'running' && view.fields.length + view.details.length > 0 ? (
        <View className="mt-1 ml-6">
          <Details fields={[...view.fields, ...view.details]} />
        </View>
      ) : null}
    </View>
  )
}

/** Sends an answer once; a failed send (a lost connection) lets the card be answered again. */
function useOnce() {
  const [sent, setSent] = useState(false)
  const send = (answer: () => Promise<void>) => {
    if (sent) return
    setSent(true)
    answer().catch(() => setSent(false))
  }
  return { sent, send }
}

function ApprovalCard({ view, preview, targets, allowable, onDecide }: {
  view: StepView
  preview: ApprovalPreview | null
  targets: StepField[]
  allowable: boolean
  onDecide: (approved: boolean, forChat?: boolean) => Promise<void>
}) {
  const { colors, scheme } = useTheme()
  const { sent, send } = useOnce()
  // what the change acts on and every argument the preview does not show in full stay on the card (approvalLayout)
  const { fields, details } = approvalLayout(view, preview, targets)
  const dangerous = view.risk === 'dangerous'
  return (
    <View accessibilityLabel={`Approve: ${view.title}`} className="rounded-lg border border-border bg-card">
      <View className="gap-0.5 px-3 pt-2.5 pb-2">
        <Text className="font-noto-medium text-[13px] text-foreground">{view.title}</Text>
        <Text className="text-[12px] text-muted-foreground" style={dangerous ? { color: assistantColors[scheme].warning } : undefined}>
          {dangerous ? 'This changes existing data. Check it before you approve.' : 'Ask AI wants to make this change.'}
        </Text>
      </View>
      <View className="gap-1.5 rounded-b-lg border-t border-border bg-background px-3 py-2.5">
        {preview ? <PreviewCard preview={preview} /> : null}
        {fields.length ? <Fields fields={fields} /> : null}
        <Details fields={details} />
        <View className="flex-row flex-wrap items-center gap-1.5 pt-1">
          <Button label="Approve" size="sm" disabled={sent} onPress={() => send(() => onDecide(true))} />
          {allowable ? <Button label="Allow in this chat" size="sm" variant="outline" disabled={sent} onPress={() => send(() => onDecide(true, true))} /> : null}
          <Button label="Decline" size="sm" variant="ghost" disabled={sent} onPress={() => send(() => onDecide(false))} />
          {allowable ? (
            <HelpTip text="Allow in this chat approves this change, and lets Ask AI make this kind of change without asking again in this chat." label="About Allow in this chat">
              <Icon name="infoCircle" size={14} color={colors.mutedForeground} />
            </HelpTip>
          ) : null}
        </View>
      </View>
    </View>
  )
}

export type BatchDecision = { approved: true; items: string[] } | { approved: false }

export function BatchApprovalCard({ items, names, onDecide }: { items: BatchItem[]; names?: ReadonlyMap<string, string>; onDecide: (decision: BatchDecision) => Promise<void> }) {
  const { scheme } = useTheme()
  const [selected, setSelected] = useState<ReadonlySet<string>>(() => new Set(items.map((item) => item.id)))
  const { sent, send } = useOnce()
  const count = items.filter((item) => selected.has(item.id)).length
  const all = count === items.length
  const dangerous = items.some((item) => item.risk === 'dangerous')

  function toggle(id: string) {
    setSelected((old) => {
      const next = new Set(old)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  return (
    <View accessibilityLabel={`Approve ${items.length} changes`} className="rounded-lg border border-border bg-card">
      <View className="gap-0.5 px-3 pt-2.5 pb-2">
        <Text className="font-noto-medium text-[13px] text-foreground">{items.length === 1 ? 'Ask AI wants to make 1 change' : `Ask AI wants to make ${items.length} changes`}</Text>
        <Text className="text-[12px] text-muted-foreground" style={dangerous ? { color: assistantColors[scheme].warning } : undefined}>
          {dangerous ? 'Some change existing data. Untick what you do not want.' : 'Untick what you do not want.'}
        </Text>
      </View>
      <View className="gap-2 rounded-b-lg border-t border-border bg-background px-3 py-2.5">
        <Pressable
          accessibilityRole="checkbox"
          accessibilityState={{ checked: all ? true : count > 0 ? 'mixed' : false, disabled: sent }}
          accessibilityLabel={all ? 'Select none' : 'Select all'}
          disabled={sent}
          onPress={() => setSelected(all ? new Set() : new Set(items.map((item) => item.id)))}
          className="flex-row items-center gap-2 self-start py-0.5"
        >
          <Checkbox checked={all} indeterminate={count > 0 && !all} />
          <Text accessibilityLiveRegion="polite" className="text-[12px] text-muted-foreground">{`${count} of ${items.length} selected`}</Text>
        </Pressable>
        {items.map((item, index) => (
          <BatchRow key={item.id} item={item} number={index + 1} names={names} checked={selected.has(item.id)} disabled={sent} onToggle={() => toggle(item.id)} />
        ))}
        <View className="flex-row flex-wrap items-center gap-1.5 pt-1">
          <Button
            label={`Approve ${count} selected`}
            size="sm"
            disabled={count === 0 || sent}
            onPress={() => send(() => onDecide({ approved: true, items: items.filter((item) => selected.has(item.id)).map((item) => item.id) }))}
          />
          <Button label="Decline all" size="sm" variant="ghost" disabled={sent} onPress={() => send(() => onDecide({ approved: false }))} />
        </View>
      </View>
    </View>
  )
}

function BatchRow({ item, number, names, checked, disabled, onToggle }: {
  item: BatchItem
  number: number
  names?: ReadonlyMap<string, string>
  checked: boolean
  disabled: boolean
  onToggle: () => void
}) {
  const { colors, scheme } = useTheme()
  const view = describeStep(item.tool, item.args, names, item.risk)
  // as on a single change's card: what it acts on, and every argument the preview does not show in full, stay visible
  const { fields, details } = approvalLayout(view, item.preview, item.targets)
  const label = `${view.title}${view.subject ? `: ${view.subject}` : ''}`
  return (
    <View className={`min-w-0 flex-row gap-2.5 rounded-lg border px-2.5 py-2 ${checked ? 'border-border' : 'border-dashed border-border bg-muted/30'}`}>
      <Pressable accessibilityRole="checkbox" accessibilityState={{ checked, disabled }} accessibilityLabel={`Include change ${number}: ${label}`} disabled={disabled} hitSlop={10} onPress={onToggle} className="pt-0.5">
        <Checkbox checked={checked} />
      </Pressable>
      {/* an unticked change fades; its checkbox stays clear, so it is easy to tick again */}
      <View className={`min-w-0 flex-1 gap-1.5 ${checked ? '' : 'opacity-55'}`}>
        <View className="min-w-0 flex-row flex-wrap items-center gap-1.5">
          <Text className="text-[12px] text-muted-foreground">{number}.</Text>
          <Text className="font-noto-medium text-[12px] text-foreground">{view.title}</Text>
          {view.subject && !item.preview ? (
            <Text numberOfLines={1} className="min-w-0 shrink text-[12px] text-muted-foreground">
              {view.subject}
            </Text>
          ) : null}
          {item.risk === 'dangerous' ? (
            <View className="rounded px-1" style={{ backgroundColor: `${assistantColors[scheme].warning}1a` }}>
              <Text className="font-noto-medium text-[10px]" style={{ color: assistantColors[scheme].warning }}>
                Changes data
              </Text>
            </View>
          ) : null}
          {item.freeText ? (
            <HelpTip text="This change writes text that Orbit shows formatted elsewhere. Read it in full under Details before you approve." label="Has text" className="ml-auto flex-row items-center gap-0.5">
              <Text className="text-[10px] text-muted-foreground">Has text</Text>
              <Icon name="infoCircle" size={11} color={colors.mutedForeground} />
            </HelpTip>
          ) : null}
        </View>
        {item.preview ? <PreviewCard preview={item.preview} /> : null}
        {fields.length ? <Fields fields={fields} /> : null}
        <Details fields={details} open={item.freeText} />
      </View>
    </View>
  )
}
