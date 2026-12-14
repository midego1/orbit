import { afterEach, expect, test } from 'bun:test'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { WorkspaceRole } from '@orbit/api/generated/types.gen'
import { WorkspaceContext } from '@/features/workspaces/workspaceContext'
import { testWorkspace } from '@/test/workspace'
import { AiPage } from './AiPage'

const originalFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = originalFetch
})

const usage = { models: [], total: { requests: 3, input_tokens: 1000, output_tokens: 200, cache_read_tokens: 500, cache_write_tokens: 0 }, estimated_cost_usd: 0.0041, unpriced_requests: 0 }
const settings = (last4: string | null, gateway = false, allowed = ['claude-sonnet-5-5']) => ({
  provider: 'anthropic',
  model: 'claude-sonnet-5-5',
  models: ['claude-sonnet-5-5', 'claude-opus-5-5', 'claude-haiku-5-5'],
  allowed_models: allowed,
  key: { set: last4 !== null, last4, source: last4 ? 'workspace' : null },
  app_key: true,
  gateway,
  usage: { today: usage, last_30_days: usage },
  daily_token_cap: 2_000_000,
  max_daily_token_cap: 1_000_000_000,
  tokens_today: 1_050,
})

/** The generated client sends a Request; tests read its method, path and JSON body. */
async function requestOf(input: RequestInfo | URL, init?: RequestInit) {
  const request = input instanceof Request ? input : new Request(new URL(String(input), 'http://orbit.test'), init)
  const text = request.method === 'GET' ? '' : await request.text()
  return { method: request.method, path: new URL(request.url).pathname, body: text ? JSON.parse(text) as Record<string, unknown> : null }
}

function renderPage(role: WorkspaceRole = 'owner') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const workspace = testWorkspace(role)
  return render(
    <QueryClientProvider client={client}>
      <WorkspaceContext.Provider value={{ workspace, workspaces: [workspace], selectWorkspace: () => {} }}>
        <AiPage />
      </WorkspaceContext.Provider>
    </QueryClientProvider>,
  )
}

test('an admin saves a key; the page shows only its last four characters', async () => {
  const sent: unknown[] = []
  let stored: string | null = null
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = await requestOf(input, init)
    if (request.method === 'PUT') {
      const body = request.body as { api_key?: string | null }
      sent.push(body)
      stored = body.api_key?.slice(-4) ?? stored
    }
    return Response.json(settings(stored))
  }) as typeof fetch
  const view = renderPage()
  expect((await view.findByTestId('ai-key-state')).textContent).toContain('No key is set')
  await userEvent.type(view.getByLabelText(/^API key/), 'sk-ant-test-not-a-real-key-wxyz')
  await userEvent.click(view.getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(sent).toEqual([{ model: 'claude-sonnet-5-5', daily_token_cap: null, api_key: 'sk-ant-test-not-a-real-key-wxyz', allowed_models: [] }]))
  expect(view.getByTestId('ai-cap-used').textContent).toContain("Counted toward today's limit: 1,050 (cache reads count 10%)")
  await waitFor(() => expect(view.getByTestId('ai-key-state').textContent).toContain('…wxyz'))
  expect(view.queryByDisplayValue(/sk-ant/)).toBeNull()
  // each kind of input in its own column, and a rough cost under a cent
  const table = view.getByTestId('ai-usage').textContent ?? ''
  expect(table).toContain('1,000')
  expect(table).toContain('500')
  expect(table).toContain('~< $0.01')
  expect(view.getByTestId('ai-cost-note').textContent).toContain('rough estimate')
  expect(view.queryByTestId('ai-gateway-note')).toBeNull()
  expect(view.getByTestId('ai-provider').textContent).toBe('Anthropic')
})

test('behind a gateway the page asks for the gateway key and says the costs are estimates', async () => {
  globalThis.fetch = (async () => Response.json(settings('abcd', true))) as unknown as typeof fetch
  const view = renderPage()
  expect((await view.findByTestId('ai-gateway-note')).textContent).toContain('only estimates')
  expect(view.getByTestId('ai-provider').textContent).toContain("through this server's gateway")
  expect(view.getByLabelText(/API key/).getAttribute('placeholder')).toBe('sk-…')
  expect(view.getByTestId('ai-usage').textContent).toContain('Cost (estimate)')
})

test('Test reports a refused key', async () => {
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = await requestOf(input, init)
    if (request.path.endsWith('/assistant/settings/test') && request.method === 'POST') return Response.json({ ok: false, error: "Anthropic refused this workspace's API key." })
    return Response.json(settings('abcd'))
  }) as typeof fetch
  const view = renderPage()
  await userEvent.click(await view.findByRole('button', { name: 'Test' }))
  expect((await view.findByTestId('ai-test-result')).textContent).toContain('refused')
})

test('a member cannot open the settings', async () => {
  let requested = false
  globalThis.fetch = (async () => {
    requested = true
    return Response.json({})
  }) as unknown as typeof fetch
  const view = renderPage('member')
  expect(await view.findByText(/Only workspace owners and admins/)).toBeTruthy()
  expect(requested).toBe(false)
})

test('an admin picks the models members may use per chat; the workspace model is always on', async () => {
  const sent: { allowed_models?: string[] | null }[] = []
  let allowed = ['claude-sonnet-5-5']
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = await requestOf(input, init)
    if (request.method === 'PUT') {
      const body = request.body as { allowed_models?: string[] | null }
      sent.push(body)
      allowed = ['claude-sonnet-5-5', ...(body.allowed_models ?? [])]
    }
    return Response.json(settings(null, false, allowed))
  }) as typeof fetch
  const view = renderPage()
  const group = await view.findByTestId('ai-chat-models')
  const boxes = () => Array.from(group.querySelectorAll('[role="checkbox"]'))
  expect(group.textContent).toContain('Sonnet 5.5')
  expect(group.textContent).toContain('Opus 5.5')
  expect(group.textContent).toContain('Haiku 5.5')
  // the workspace's own model is checked and cannot be unchecked; the others are off by default
  expect(boxes().map((box) => box.getAttribute('aria-checked'))).toEqual(['true', 'false', 'false'])
  expect(boxes()[0]!.hasAttribute('data-disabled') || boxes()[0]!.getAttribute('aria-disabled') === 'true').toBe(true)
  await userEvent.click(boxes()[1]!)
  await userEvent.click(view.getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(sent.at(-1)?.allowed_models).toEqual(['claude-opus-5-5']))
  await waitFor(() => expect(boxes().map((box) => box.getAttribute('aria-checked'))).toEqual(['true', 'true', 'false']))
})
