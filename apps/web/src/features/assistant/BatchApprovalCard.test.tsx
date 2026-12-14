import { expect, test } from 'bun:test'
import { fireEvent, render } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { BatchApprovalCard, type BatchDecision } from './BatchApprovalCard'
import { readBatch, type BatchItem } from './cards'

const W = '0193aaaa-bbbb-7ccc-8ddd-eeeeeeeeeeee'

function preview(n: number) {
  return {
    kind: 'create',
    task: { kind: 'task', id: null, key: null, title: `Task ${n}`, href: null, status: { name: 'Todo', category: 'unstarted', color: '#94a3b8' }, priority: 'none', assignees: [], due: null, project: { name: 'Launch', key: 'LCH' } },
  }
}

/** Eight changes as the server sends them on the interrupt: six creates and two updates, one with a description. */
function batch(): BatchItem[] {
  const items: unknown[] = Array.from({ length: 6 }, (_, i) => ({
    id: `c${i + 1}`,
    tool: 'create_task',
    risk: 'write',
    freeText: false,
    args: { project_id: 'p1', status_id: 's1', title: `Task ${i + 1}` },
    preview: preview(i + 1),
  }))
  items.push({
    id: 'c7',
    tool: 'update_task',
    risk: 'dangerous',
    freeText: true,
    args: { task_id: 't7', expected_version: 3, description: '<img src=x onerror=alert(1)> **bold** ```js\nfence\n```' },
    preview: { kind: 'change', task: { kind: 'task', key: 'LCH-7', title: 'Seven', href: `/tasks/t7?workspace=${W}`, priority: 'high', assignees: [], due: null }, changes: [{ field: 'Description', before: 'old', after: 'new' }] },
  })
  items.push({ id: 'c8', tool: 'update_task', risk: 'dangerous', freeText: true, args: { task_id: 't8', expected_version: 1, priority: 'urgent' }, preview: null })
  return readBatch({ items }) ?? []
}

function show(onDecide: (decision: BatchDecision) => void = () => {}) {
  return render(
    <MemoryRouter>
      <BatchApprovalCard items={batch()} onDecide={onDecide} />
    </MemoryRouter>,
  )
}

const boxes = (view: ReturnType<typeof show>) => [...view.container.querySelectorAll('[data-batch-item] [role="checkbox"]')]
const approve = (view: ReturnType<typeof show>) => view.container.querySelector('[data-assistant-approve]') as HTMLButtonElement

test('one group lists every change as its own card, all ticked at first', () => {
  const view = show()
  expect(view.getByText('Ask AI wants to make 8 changes')).toBeTruthy()
  expect(view.container.querySelectorAll('[data-batch-item]').length).toBe(8)
  expect(boxes(view).every((box) => box.getAttribute('aria-checked') === 'true')).toBe(true)
  expect(view.getByText('8 of 8 selected')).toBeTruthy()
  expect(approve(view).textContent).toBe('Approve 8 selected')
  // the server's previews, not the model's text
  expect(view.container.querySelector('[data-batch-item="c3"] [data-slot="task-card"]')?.textContent).toContain('Task 3')
  expect(view.getAllByText('Changes data').length).toBe(2)
})

test('unticked changes are left out of the approval, which names ids only', () => {
  let decision: BatchDecision | null = null
  const view = show((value) => (decision = value))
  fireEvent.click(boxes(view)[1])
  fireEvent.click(boxes(view)[6])
  expect(view.getByText('6 of 8 selected')).toBeTruthy()
  expect(approve(view).textContent).toBe('Approve 6 selected')
  fireEvent.click(approve(view))
  expect(decision as unknown).toEqual({ approved: true, items: ['c1', 'c3', 'c4', 'c5', 'c6', 'c8'] })
  // answered once: the buttons lock
  expect(approve(view).disabled).toBe(true)
})

test('none selected: approve is off; decline all declines the whole batch', () => {
  let decision: BatchDecision | null = null
  const view = show((value) => (decision = value))
  const all = view.getByRole('checkbox', { name: 'Select none' })
  fireEvent.click(all)
  expect(view.getByText('0 of 8 selected')).toBeTruthy()
  expect(approve(view).disabled).toBe(true)
  fireEvent.click(view.getByRole('checkbox', { name: 'Select all' }))
  expect(view.getByText('8 of 8 selected')).toBeTruthy()
  fireEvent.click(view.getByRole('button', { name: 'Decline all' }))
  expect(decision as unknown).toEqual({ approved: false })
})

test('a checkbox toggles from the keyboard and has a name per change', () => {
  const view = show()
  const box = view.getByRole('checkbox', { name: 'Include change 2: Create task: Task 2' })
  box.focus()
  expect(document.activeElement).toBe(box)
  fireEvent.keyDown(box, { key: ' ', code: 'Space' })
  fireEvent.keyUp(box, { key: ' ', code: 'Space' })
  expect(box.getAttribute('aria-checked')).toBe('false')
  expect(view.getByText('7 of 8 selected')).toBeTruthy()
  // Enter does not toggle a checkbox (it must not approve or change anything by accident)
  fireEvent.keyDown(box, { key: 'Enter', code: 'Enter' })
  expect(box.getAttribute('aria-checked')).toBe('false')
})

test('free text is shown in full under Details, as plain text', () => {
  const view = show()
  const item = view.container.querySelector('[data-batch-item="c7"]') as HTMLElement
  expect(item.textContent).toContain('Has text')
  const details = item.querySelector('details') as HTMLDetailsElement
  expect(details.textContent).toContain('<img src=x onerror=alert(1)> **bold** ```js\nfence\n```')
  expect(item.querySelector('img')).toBeNull()
  expect(item.querySelector('strong')).toBeNull()
  // a change without a preview shows its arguments at once
  const plain = view.container.querySelector('[data-batch-item="c8"]') as HTMLElement
  expect(plain.textContent).toContain('urgent')
})

test('a batch from the server is checked: bad ids and tools are dropped', () => {
  const items = readBatch({
    items: [
      { id: 'c1', tool: 'create_task', risk: 'write', args: {} },
      { id: '../x', tool: 'create_task', args: {} },
      { id: 'c3', tool: 'create task<script>', args: {} },
      { id: 'c4', tool: 'update_task', risk: 'read', args: [] },
    ],
  })
  expect(items?.map((item) => item.id)).toEqual(['c1', 'c4'])
  // an unknown risk is never shown as a read; free text is assumed unless the server says otherwise
  expect(items?.[1].risk).toBe('write')
  expect(items?.[1].freeText).toBe(true)
  expect(readBatch({ items: [] })).toBeNull()
  expect(readBatch(null)).toBeNull()
})

test('arguments the preview does not show stay on the card, and rich text opens Details', () => {
  const items = readBatch({
    items: [
      {
        id: 'c1',
        tool: 'create_task',
        risk: 'write',
        freeText: false,
        args: { project_id: 'p1', status_id: 's1', title: 'Child', parent_task_id: 'GEN-1' },
        preview: { ...preview(1), covered: ['project_id', 'status_id', 'title'] },
      },
    ],
  })!
  const view = render(
    <MemoryRouter>
      <BatchApprovalCard items={items} onDecide={() => {}} />
    </MemoryRouter>,
  )
  const row = view.container.querySelector('[data-batch-item="c1"]')!
  // the parent is not on the preview: it shows outside Details, never approved unseen
  const visible = [...row.querySelectorAll(':scope > div > dl dt')].map((term) => term.textContent)
  expect(visible.some((label) => /parent/i.test(label ?? ''))).toBe(true)
  expect((row.querySelector('details') as HTMLDetailsElement).open).toBe(false)
  // c7 writes a description: its Details are open at once
  const full = show()
  expect((full.container.querySelector('[data-batch-item="c7"] details') as HTMLDetailsElement).open).toBe(true)
})

test('an answer that did not go through lets the batch be answered again', async () => {
  let calls = 0
  const view = render(
    <MemoryRouter>
      <BatchApprovalCard
        items={batch()}
        onDecide={async () => {
          calls += 1
          throw new Error('offline')
        }}
      />
    </MemoryRouter>,
  )
  fireEvent.click(approve(view as never))
  await new Promise((resolve) => setTimeout(resolve, 0))
  expect(calls).toBe(1)
  expect(approve(view as never).disabled).toBe(false)
})

test('a change without a preview shows what it acts on, as the server named it', () => {
  const items = readBatch({
    items: [{ id: 'c1', tool: 'update_task', risk: 'write', freeText: false, args: { task_id: 't8', priority: 'urgent' }, targets: [{ label: 'Task', value: 'LCH-8 Ship the beta' }], preview: null }],
  })!
  const view = render(
    <MemoryRouter>
      <BatchApprovalCard items={items} onDecide={() => {}} />
    </MemoryRouter>,
  )
  const row = view.container.querySelector('[data-batch-item="c1"]')!
  const first = row.querySelector(':scope > div > dl')
  expect(first?.textContent).toContain('LCH-8 Ship the beta')
  expect(items[0]!.targets).toEqual([{ label: 'Task', value: 'LCH-8 Ship the beta' }])
})
