/**
 * The cards Ask AI shows for tool results, as on the web (`AssistantCards.tsx`): a task, a task list, docs, projects,
 * the summary of the changes a message made (with Undo), and the preview of a change that waits. Every text is plain
 * text; a link is only a checked in-app path, opened on its phone screen.
 */
import { router } from 'expo-router'
import { useState } from 'react'
import { Pressable, View } from 'react-native'

import { groupTasks, isDone, outcomeLine, totalsLine, type ApprovalPreview, type CardData, type CardStatus, type Change, type LinkItem, type SummaryCardData, type TaskCardData, type TasksCardData, type UndoState } from '../../data/assistant-cards'
import { appRoute } from '../../data/assistant'
import type { StepField } from '../../data/assistant-steps'
import type { UndoResult } from '../../data/assistant-api'
import { relativeTime } from '../../data/format'
import { PRIORITY_LABEL, type Priority } from '../../data/tasks'
import { assistantColors, useTheme } from '../../theme'
import { Button, HelpTip, Icon, PriorityIcon, Spinner, StatusIcon, Text } from '../../ui'

/** Rows shown before "Show all". */
const LIST_PREVIEW = 5
const NEUTRAL = '#94a3b8'

function open(href: string | null) {
  const route = appRoute(href)
  if (route) router.push(route as never)
}

function StatusGlyph({ status, size = 14 }: { status: CardStatus | null; size?: number }) {
  return <StatusIcon status={status ? { category: status.category, color: status.color ?? NEUTRAL } : undefined} size={size} />
}

function dueLabel(due: string): string {
  const date = new Date(`${due}T00:00:00`)
  return Number.isNaN(date.getTime()) ? due : date.toLocaleDateString(undefined, { day: 'numeric', month: 'short' })
}

/** One task: key, title, status, priority, assignees and due date. The whole card opens the task when it exists. */
export function TaskCard({ task, preview }: { task: TaskCardData; preview?: boolean }) {
  const done = isDone(task)
  const body = (
    <>
      <View className="min-w-0 flex-row items-center gap-1.5">
        <StatusGlyph status={task.status} />
        {task.key ? <Text className="font-mono text-[11px] text-muted-foreground">{task.key}</Text> : null}
        {preview ? (
          <View className="rounded bg-primary/10 px-1">
            <Text className="font-noto-medium text-[10px] tracking-wide text-primary uppercase">New</Text>
          </View>
        ) : null}
        <Text numberOfLines={1} className={`min-w-0 flex-1 font-noto-medium text-[13px] ${done ? 'text-muted-foreground line-through' : 'text-foreground'}`}>
          {task.title || 'Untitled'}
        </Text>
      </View>
      <View className="min-w-0 flex-row flex-wrap items-center gap-x-2 gap-y-1">
        {task.status ? (
          <View className="max-w-40 flex-row items-center gap-1 rounded-full border border-border px-1.5">
            <StatusGlyph status={task.status} size={12} />
            <Text numberOfLines={1} className="shrink text-[11px] text-foreground">
              {task.status.name}
            </Text>
          </View>
        ) : null}
        <View className="flex-row items-center gap-1">
          <PriorityIcon priority={task.priority} size={12} />
          <Text className="text-[11px] text-muted-foreground">{PRIORITY_LABEL[task.priority as Priority]}</Text>
        </View>
        {task.due ? <Text className="text-[11px] text-muted-foreground">Due {dueLabel(task.due)}</Text> : null}
        {task.project ? (
          <Text numberOfLines={1} className="shrink text-[11px] text-muted-foreground">
            {task.project.name}
          </Text>
        ) : null}
        {task.assignees.length ? (
          <Text numberOfLines={1} className="ml-auto shrink text-[11px] text-muted-foreground">
            {task.assignees.map((person) => person.name).join(', ')}
          </Text>
        ) : null}
      </View>
    </>
  )
  const className = 'min-w-0 gap-1.5 rounded-lg border border-border bg-card px-3 py-2'
  return appRoute(task.href) ? (
    <Pressable accessibilityRole="link" accessibilityLabel={`${task.key ?? ''} ${task.title || 'Untitled'}`.trim()} onPress={() => open(task.href)} className={`${className} active:bg-muted`}>
      {body}
    </Pressable>
  ) : (
    <View className={className}>
      {body}
    </View>
  )
}

function TaskRow({ task }: { task: TaskCardData }) {
  return (
    <Pressable accessibilityRole="link" onPress={() => open(task.href)} className="min-w-0 flex-row items-center gap-2 rounded-md px-1.5 py-1.5 active:bg-muted">
      <StatusGlyph status={task.status} size={13} />
      {task.key ? (
        <Text numberOfLines={1} className="w-14 font-mono text-[11px] text-muted-foreground">
          {task.key}
        </Text>
      ) : null}
      <Text numberOfLines={1} className={`min-w-0 flex-1 text-[12px] ${isDone(task) ? 'text-muted-foreground line-through' : 'text-foreground'}`}>
        {task.title || 'Untitled'}
      </Text>
      <PriorityIcon priority={task.priority} size={12} />
      {task.due ? <Text className="text-[11px] text-muted-foreground">{dueLabel(task.due)}</Text> : null}
    </Pressable>
  )
}

/** A task list: exact counts from the server, rows grouped by project (or status), folded above five rows. */
export function TaskListCard({ card }: { card: TasksCardData }) {
  const [all, setAll] = useState(card.items.length <= LIST_PREVIEW)
  const limit = all ? card.items.length : LIST_PREVIEW
  const listedAll = card.items.length === card.totals.tasks
  const groups = groupTasks(card.items, card.totals)
    .map((group, index, every) => {
      const before = every.slice(0, index).reduce((sum, earlier) => sum + earlier.tasks.length, 0)
      return { ...group, shown: group.tasks.slice(0, Math.max(0, limit - before)) }
    })
    .filter((group) => group.shown.length > 0)
  return (
    <View accessibilityLabel="Tasks" className="gap-1 rounded-lg border border-border bg-card px-2 py-2">
      <Text className="px-1.5 text-[11px] text-muted-foreground">{totalsLine(card)}</Text>
      {groups.map((group) => (
        <View key={group.label}>
          <Text className="px-1.5 pt-1.5 pb-0.5 font-noto-medium text-[11px] text-foreground">
            {group.label} <Text className="text-[11px] text-muted-foreground">{group.count > group.tasks.length ? `${group.tasks.length} of ${group.count}` : group.count}</Text>
          </Text>
          {group.shown.map((task) => (
            <TaskRow key={task.href ?? task.key ?? task.title} task={task} />
          ))}
        </View>
      ))}
      {card.items.length > LIST_PREVIEW ? (
        <Pressable accessibilityRole="button" accessibilityState={{ expanded: all }} onPress={() => setAll(!all)} className="mx-1.5 mt-0.5 self-start py-1">
          <Text className="text-[12px] text-primary">{all ? 'Show less' : listedAll ? `Show all ${card.items.length}` : `Show the ${card.items.length} listed`}</Text>
        </Pressable>
      ) : null}
    </View>
  )
}

function LinkList({ items, icon, label }: { items: LinkItem[]; icon: 'docText' | 'folder2'; label: string }) {
  const { colors } = useTheme()
  const [all, setAll] = useState(items.length <= LIST_PREVIEW)
  return (
    <View accessibilityLabel={label} className="rounded-lg border border-border bg-card px-2 py-1.5">
      {(all ? items : items.slice(0, LIST_PREVIEW)).map((item) => (
        <Pressable key={item.href} accessibilityRole="link" onPress={() => open(item.href)} className="min-w-0 flex-row items-center gap-2 rounded-md px-1.5 py-1.5 active:bg-muted">
          <Icon name={icon} size={14} color={colors.mutedForeground} />
          <Text numberOfLines={1} className="min-w-0 flex-1 text-[12px] text-foreground">
            {item.title}
          </Text>
          {item.key ? <Text className="font-mono text-[11px] text-muted-foreground">{item.key}</Text> : null}
          {item.updatedAt ? <Text className="text-[11px] text-muted-foreground">{relativeTime(item.updatedAt)}</Text> : null}
        </Pressable>
      ))}
      {items.length > LIST_PREVIEW ? (
        <Pressable accessibilityRole="button" accessibilityState={{ expanded: all }} onPress={() => setAll(!all)} className="mx-1.5 my-0.5 self-start py-1">
          <Text className="text-[12px] text-primary">{all ? 'Show less' : `Show all ${items.length}`}</Text>
        </Pressable>
      ) : null}
    </View>
  )
}

type UndoView = { state: UndoState; message: string }

/** The undo state the server answered, as the row shows it. */
export function undoView(outcome: string, message: string): UndoView {
  switch (outcome) {
    case 'undone':
    case 'already_undone':
      return { state: 'undone', message: outcome === 'undone' ? message : '' }
    case 'conflict':
    case 'uncertain':
      return { state: 'conflict', message }
    case 'expired':
    case 'not_found':
      return { state: 'expired', message }
    default:
      return { state: 'available', message }
  }
}

/** Undo of the open chat's changes; null in a chat that cannot undo. */
export type UndoChanges = ((ids: string[]) => Promise<UndoResult[]>) | null

/** The end of a message that made changes: one row per change (a batch also lists what failed or did not run), each
    applied task change with Undo while the server allows it, and Undo all. */
export function SummaryCard({ card, undo }: { card: SummaryCardData; undo: UndoChanges }) {
  const { colors } = useTheme()
  const [views, setViews] = useState<Record<string, UndoView>>({})
  const view = (change: Change): UndoView | null => {
    if (!change.undo) return null
    const local = views[change.undo.id]
    if (local) return local
    // an undo the server saw start but not finish (cut off): never "Undoing…" for good, and never undone twice
    if (change.undo.state === 'undoing') return { state: 'conflict', message: 'An earlier undo of this change was cut off. Check the task before you try anything else.' }
    return { state: change.undo.state, message: '' }
  }
  const applied = card.changes.filter((change) => change.outcome === 'applied').length
  const failed = card.changes.filter((change) => change.outcome === 'failed').length
  const skipped = card.changes.filter((change) => change.outcome === 'skipped').length
  const undoable = card.changes.flatMap((change) => (change.undo && view(change)?.state === 'available' ? [change.undo.id] : []))
  const busy = Object.values(views).some((entry) => entry.state === 'undoing')

  async function run(ids: string[]) {
    if (!undo || ids.length === 0) return
    setViews((old) => ({ ...old, ...Object.fromEntries(ids.map((id) => [id, { state: 'undoing' as const, message: '' }])) }))
    try {
      const results = await undo(ids)
      setViews((old) => {
        const next = { ...old }
        for (const id of ids) {
          const result = results.find((entry) => entry.id === id)
          next[id] = result ? undoView(result.outcome, result.message) : { state: 'available', message: 'Not undone. Try again.' }
        }
        return next
      })
    } catch (error) {
      const message = error instanceof Error ? error.message : 'Not undone. Try again.'
      setViews((old) => ({ ...old, ...Object.fromEntries(ids.map((id) => [id, { state: 'available' as const, message }])) }))
    }
  }

  const heading = failed || skipped ? outcomeLine({ applied, failed, skipped }) : applied === 1 ? '1 change applied' : `${applied} changes applied`
  return (
    <View accessibilityLabel="Changes applied" className="gap-1 rounded-lg border border-border bg-card px-3 py-2">
      <View className="min-w-0 flex-row items-center gap-1.5">
        <Icon name={failed ? 'closeCircle' : 'checkCircle'} size={16} color={failed ? colors.destructive : colors.primary} />
        <Text className="min-w-0 flex-1 font-noto-medium text-[13px] text-foreground">{heading}</Text>
        {undo && undoable.length > 1 ? <Button label="Undo all" icon="undo" size="xs" variant="outline" disabled={busy} onPress={() => void run(undoable)} /> : null}
      </View>
      {card.changes.map((change, index) => (
        <SummaryRow key={index} change={change} view={view(change)} canUndo={!!undo && !busy} onUndo={(id) => void run([id])} />
      ))}
    </View>
  )
}

function SummaryRow({ change, view, canUndo, onUndo }: { change: Change; view: UndoView | null; canUndo: boolean; onUndo: (id: string) => void }) {
  const { colors, scheme } = useTheme()
  const applied = change.outcome === 'applied'
  const undone = view?.state === 'undone'
  // a created task that was undone is in the trash: its link would lead nowhere
  const href = applied && !(undone && change.verb === 'Created') && appRoute(change.href) ? change.href : null
  const label = change.key ?? change.title
  const content = (
    <>
      {change.outcome === 'failed' ? <Icon name="closeCircle" size={14} color={colors.destructive} /> : change.outcome === 'skipped' ? <Icon name="minusCircle" size={14} color={colors.mutedForeground} /> : null}
      <Text className="text-[12px] text-muted-foreground">{change.verb}</Text>
      {change.key ? <Text className="font-mono text-[11px] text-muted-foreground">{change.key}</Text> : null}
      <Text numberOfLines={1} className={`min-w-0 flex-1 text-[12px] ${applied ? 'text-foreground' : 'text-muted-foreground'} ${undone ? 'line-through' : ''}`}>
        {change.title}
      </Text>
      {href ? <Icon name="arrowRight" size={14} color={colors.mutedForeground} /> : null}
    </>
  )
  return (
    <View className="min-w-0">
      <View className="min-w-0 flex-row items-center gap-1">
        {href ? (
          <Pressable accessibilityRole="link" onPress={() => open(href)} className="min-w-0 flex-1 flex-row items-center gap-2 rounded-md px-1 py-1 active:bg-muted">
            {content}
          </Pressable>
        ) : (
          <View className="min-w-0 flex-1 flex-row items-center gap-2 px-1 py-1">{content}</View>
        )}
        {change.undo && view ? (
          view.state === 'available' && canUndo ? (
            <Pressable accessibilityRole="button" accessibilityLabel={`Undo: ${change.verb} ${label}`} hitSlop={8} onPress={() => onUndo(change.undo!.id)} className="rounded-md px-2 py-1 active:bg-muted">
              <Text className="text-[12px] text-muted-foreground">Undo</Text>
            </Pressable>
          ) : view.state === 'undoing' ? (
            <View className="flex-row items-center gap-1 px-1">
              <Spinner color={colors.mutedForeground} />
              <Text className="text-[11px] text-muted-foreground">Undoing…</Text>
            </View>
          ) : view.state === 'undone' ? (
            <Text className="px-1 text-[11px] text-muted-foreground">Undone</Text>
          ) : view.state === 'expired' ? (
            <HelpTip text="Changes can be undone for 24 hours, in the same chat." label="Undo expired">
              <Text className="px-1 text-[11px] text-muted-foreground underline">Undo expired</Text>
            </HelpTip>
          ) : view.state === 'conflict' ? (
            <Text className="px-1 text-[11px] text-muted-foreground">Can’t undo</Text>
          ) : null
        ) : applied && change.noUndo ? (
          // the server says why this change has no undo: a tap shows it
          <HelpTip text={change.noUndo} label="Can’t undo">
            <Text className="px-1 text-[11px] text-muted-foreground underline">Can’t undo</Text>
          </HelpTip>
        ) : null}
      </View>
      {change.note && !applied ? <Text className="ml-6 text-[11px] text-muted-foreground">{change.outcome === 'failed' ? `Failed: ${change.note}` : `Not run: ${change.note}`}</Text> : null}
      {view?.message && view.state !== 'undone' ? (
        <Text accessibilityRole="alert" className="ml-1 text-[11px]" style={{ color: view.state === 'conflict' ? assistantColors[scheme].warning : colors.destructive }}>
          {view.message}
        </Text>
      ) : null}
    </View>
  )
}

/** The card of a step's result, below the step. */
export function ResultCard({ card, undo }: { card: CardData; undo: UndoChanges }) {
  switch (card.kind) {
    case 'task':
      return <TaskCard task={card} />
    case 'tasks':
      return card.items.length ? <TaskListCard card={card} /> : null
    case 'docs':
      return <LinkList items={card.items} label="Docs" icon="docText" />
    case 'projects':
      return <LinkList items={card.items} label="Projects" icon="folder2" />
    case 'summary':
      return <SummaryCard card={card} undo={undo} />
  }
}

/** What an approval would do, from the server's reading of the item: before → after, or the new task. */
export function PreviewCard({ preview }: { preview: ApprovalPreview }) {
  const { colors } = useTheme()
  if (preview.kind === 'create') return <TaskCard task={preview.task} preview />
  return (
    <View className="gap-1.5">
      <TaskCard task={preview.task} />
      {preview.changes.length ? (
        <View className="gap-1 rounded-md bg-muted/60 px-3 py-2">
          {preview.changes.map((change) => (
            <View key={change.field} className="flex-row gap-3">
              <Text className="text-[12px] text-muted-foreground">{change.field}</Text>
              <View className="min-w-0 flex-1 flex-row flex-wrap items-center gap-1.5">
                <Text accessibilityLabel={`was ${change.before}`} className="text-[12px] text-muted-foreground line-through">
                  {change.before}
                </Text>
                <Icon name="arrowRight" size={12} color={colors.mutedForeground} />
                <Text accessibilityLabel={`becomes ${change.after}`} className="font-noto-medium text-[12px] text-foreground">
                  {change.after}
                </Text>
              </View>
            </View>
          ))}
        </View>
      ) : null}
    </View>
  )
}

/** A change's arguments: plain text, never rendered (fences and HTML stay visible). */
export function Fields({ fields }: { fields: StepField[] }) {
  return (
    <View className="gap-1 rounded-md bg-muted/60 px-3 py-2">
      {fields.map((field, index) => (
        <View key={`${field.label}-${index}`} className="flex-row gap-3">
          <Text className="text-[12px] text-muted-foreground">{field.label}</Text>
          <Text selectable className="min-w-0 flex-1 font-mono text-[12px] text-foreground">
            {field.value}
          </Text>
        </View>
      ))}
    </View>
  )
}

/** "Details", folded until tapped (the web's `<details>`). */
export function Details({ fields, open: initiallyOpen = false }: { fields: StepField[]; open?: boolean }) {
  const { colors } = useTheme()
  const [open, setOpen] = useState(initiallyOpen)
  if (fields.length === 0) return null
  return (
    <View className="gap-1">
      <Pressable accessibilityRole="button" accessibilityState={{ expanded: open }} hitSlop={6} onPress={() => setOpen(!open)} className="flex-row items-center gap-1 self-start py-0.5">
        <Icon name={open ? 'chevronDown' : 'chevronRight'} size={12} color={colors.mutedForeground} />
        <Text className="text-[12px] text-muted-foreground">Details</Text>
      </Pressable>
      {open ? <Fields fields={fields} /> : null}
    </View>
  )
}
