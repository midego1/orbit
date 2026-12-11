# Ask AI

Ask AI is the in-app assistant. It runs on Anthropic's Claude models and acts as the signed-in member through the
same tools as the MCP server (`docs/mcp.md`), in-process. The server code is in `server/internal/assistant/`; the
web app has the settings page (`apps/web/src/features/settings/pages/AiPage.tsx`) and the API hooks
(`apps/web/src/features/assistant/api.ts`). The routes are under `/api/v1/workspaces/{workspace_id}/assistant` (see the
`assistant` tag of the OpenAPI document); a run is one AG-UI request answered with server-sent events, so any AG-UI
client can drive it. The chat panel of the web app is not part of this change yet.

## Setup

- A workspace owner or admin opens **Settings → AI**, pastes an Anthropic API key, clicks **Test** and **Save**, and
  picks a model (Claude Sonnet 5.5 by default, Opus 5.5 or Haiku 5.5).
- The key is sealed with the app key (`ORBIT_APP_KEY`) for that workspace only and is never shown again: the page
  shows its last four characters. Without an app key the server refuses to store a key.
- `ORBIT_AI_ANTHROPIC_KEY` (optional) is used only by workspaces **without a key of their own**. Such a workspace's
  daily token limit is at most `ORBIT_AI_MAX_DAILY_TOKENS` (default 2,000,000); its admins cannot raise it.
  - **It is not for a multi-tenant server.** The limit applies per workspace, and there is no server-wide limit and no
    list of workspaces that may use the key: with open registration anyone can make workspaces, and the spend on the
    key grows with their number (workspaces × `ORBIT_AI_MAX_DAILY_TOKENS` a day). On a server that hosts other
    people's accounts, leave it unset; each workspace then brings its own key in Settings → AI.
- `ORBIT_DEV_AI_ANTHROPIC_BASE_URL` points Ask AI at a stand-in for the Anthropic API (`scripts/assistant-fake-model.ts`).
  It is honoured only with `ORBIT_ENV=development` and an `http` loopback address (`127.0.0.1`, `::1`, `localhost`).

## What it may do

- Reads run at once. Every change waits for the member's approval of the exact arguments, which the server keeps
  (the client only answers approve or decline). The approval card shows text arguments as plain text: code fences
  and HTML stay visible, nothing is rendered.
- The card first names what the change acts on: the server looks up each target id as the member (`targets.go`), so
  it shows a task by key and title, a doc by title, a version by its date, and a member by name and email (only
  members of the workspace; anyone else is shown as "Not a member of this workspace"). A target the member cannot see
  is shown as not found, with its id. On a card for an overwrite, a move, an access grant or a bulk change, no id is
  folded away under Details.
- **Allow in this chat** skips the approval of that kind of change for the rest of the conversation, but only for
  structured changes (a status, a name, assignees, labels, dates, a project's settings). It is never offered for:
  - tools that overwrite, replace or move content (MCP's destructive flag), grant access (`add_project_member`,
    `update_teamspace`, which can link a teamspace to another project) or change many things at once
    (`bulk_update_tasks`, `move_unfinished_cycle_tasks`, `mark_all_notifications_read`);
  - changes that carry free text Orbit shows as Markdown or HTML elsewhere (comments, task and status
    descriptions, docs, doc comments, database cells). Which tools those are is derived from their argument names
    (`richTextArgs` in `registry.go`); a test makes every string argument of every change tool be classified, so a
    new tool cannot slip through.
  - An allowed change whose text still holds a link, an image or a diagram asks again (an extra signal only).
- After a change that ran without a card, nothing moves the page for the rest of that message (no follow along,
  no `open_page`); the step's link opens it.
- Delete and trash tools are not available, and nothing sends anything outside the workspace.
- Answers show no image from another site (not even through Orbit's image proxy, whose request would still carry
  the address out), draw no Mermaid diagram (its source shows as code: a diagram can load
  images), and show the full address of every external link, so text the assistant read cannot make the browser
  send data elsewhere.
- Tool results, and the member's and workspace's names, reach the model marked as untrusted data.

## Limits

- Per message: 12 model steps, 20 tool calls; per run: 4 minutes. Stop and a closed connection stop it at once.
  - Stop reaches only the server that runs the answer: a run is cancelled in that server's memory. Behind a load
    balancer with several Orbit servers, a Stop that lands on another server does nothing, and the answer runs on to
    its limits (closing the tab still stops it, as the server sees the request end). A stop flag on the conversation
    that every server polls would fix this; it is not built yet. With several servers, route a member's requests to
    one server (sticky sessions) if Stop must always work.
- Per member: 20 model requests a minute (shared by every server of the database).
- Per workspace: a daily token limit (default 2,000,000 per UTC day; cache reads count a tenth), set in Settings → AI.
  - It limits **tokens, not money**. At 2,000,000 tokens a day the cost lies roughly between all-input and
    all-output prices: Claude Haiku 5.5 about $0.20–$1, Sonnet 5.5 about $4–$20, Opus 5.5 about $8–$40 a day
    (list prices; your Anthropic invoice is what counts). Set a spend limit in the Anthropic Console as well.
  - Every model request is reserved **before** it goes out, at an estimate (its input size plus the most output it
    may write), and settled afterwards to what it used. The check and the reservation are one workspace transaction,
    so concurrent requests (several members, several servers) cannot all pass the limit: a request goes out only when
    today's tokens and its estimate together fit under the limit. A request cut off after it was sent (Stop, time
    limit, closed tab, broken stream) keeps its whole output budget, because output and thinking before the stop are
    billed but not reported.
- When the limits cannot be checked (a database error), no request goes out.
- Conversations are kept for 6 hours after their last use, for their member only. They hold the tool results (task,
  doc and chat content), so the hourly `assistant.purge` job deletes expired ones (in batches, safe to stop), and
  those of members who left the workspace; a conversation is thus gone at most about an hour after it expires (and
  from backups made after that). Token usage per request (counts only, no content) is kept for the usage table in
  Settings → AI.

## Usage and cost

Settings → AI shows, for today and the last 30 days: requests, new input, cache reads, cache writes and output
(thinking included), as Anthropic reported them, and a rough cost at list prices (`RatesOf` in `settings.go`). Anthropic's
`input_tokens` is only the uncached remainder, so each kind of input is counted and priced on its own: cache reads
at a small part of the input price, 5-minute cache writes at 1.25 times input. Haiku 5.5 requests with a prompt over
100,000 tokens use its long-prompt rates. A request answered by a model without known prices is listed as "not
priced". Prices can change: the invoice is what counts.

## Audit

Changes made by Ask AI are audited as the member with request id `assistant` and `via: "assistant"`, plus an
`assistant.change` row (applied, declined or failed) per change. Settings changes write
`workspace.ai_settings_updated` (never the key).

## Known follow-up

Mermaid diagrams on other pages (comments, docs) can still load outside images through HTML labels with inline
styles, for content people write themselves. Answers never draw diagrams, and the assistant cannot write such
content without a card, but an app-wide fix (`htmlLabels: false`, or stripping risky `style` attributes, and a CSP
`img-src` review) is a separate task. `ORBIT_AI_MAX_DAILY_TOKENS` that is not a positive whole number is ignored with
a warning at startup.
