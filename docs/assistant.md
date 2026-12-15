# Ask AI

Ask AI is Orbit's assistant on the server. It runs on Anthropic's Claude models and acts as the signed-in member
through the same tools as the MCP server (`docs/mcp.md`), in-process. The server code is in
`server/internal/assistant/`.

It has the server, its API, the `Settings` → `AI` page (web and mobile) and the chat panel on the web. The mobile app
has no chat panel yet. Any client that speaks [AG-UI](https://docs.ag-ui.com) can hold a conversation through the run
endpoint described below.

## The panel (web)

- The `Ask AI` row at the bottom of the sidebar (under Admin, above the user menu), or `Ctrl+/` (`Cmd+/`), opens the panel: a column at the right on a
  desktop (400px, or half the window when widened), a sheet on a phone. It stays mounted after it closes, so closing
  it does not cut off an answer, and a reload keeps it open (per tab). Guests do not get it.
- The shortcut is not `Ctrl+J`: browsers keep that for their downloads. It can be changed in `Profile → Keyboard
  shortcuts`, like every shortcut.
- The conversation lives on the server: the panel loads it, so a reload shows the same messages and the same
  approval card. `New chat` starts another one; the old conversation moves to the history.
- `History` (the clock button in the panel header) lists your earlier chats in this workspace, newest first, with
  their title and when you last used them. Search filters the titles; a chat's title is its first message (cut at 80
  characters) until you rename it. Opening an earlier chat shows it read-only, with its steps and cards as they were
  (the server's stored data, never rebuilt from the model's text). `Continue this chat` makes it the open chat
  again; `Delete` (after a confirmation) removes it for good. After 6 hours without use, the panel opens with a new
  chat; the earlier one stays in the history.
- Only the open chat runs, and only the open chat shows approval cards: an earlier chat opened from the history shows
  a step that waited without `Approve` or `Decline`. Switching away from a chat (`New chat`, or continuing another
  one) ends what waits in it: a change that waited for approval expires (it shows as not done, and the model is told
  it was not made), and every `Allow in this chat` of that chat is withdrawn. `Continue this chat`, and a chat left
  alone for more than 6 hours in a tab that stayed open, start afresh the same way. An old approval can never be
  applied later.
- Each tool call is a step row (done, failed, declined or not done). A change waits for an approval card that shows
  what it acts on (the server's `targets`) and every argument as plain text (project and status ids by name), with
  `Approve`, `Decline` and, for a write that the server allows, `Allow in this chat`. `Stop` ends the run on whichever
  server runs it.
- The window edge and the panel show what Ask AI is doing, with an icon and a status line at the top of the panel
  ("Reading your projects…", "Changing GEN-3…"). While it thinks or reads, a blue light travels around the window edge
  and along the top of the status line, the icon moves and the text shimmers; while an approved change runs, the same
  happens in amber, a little faster; the step that runs now has a soft pulsing ring. While a change waits for your
  approval, everything stops: the edge is violet and steady, the rest of the page dims a little but stays usable, and
  the tab title starts with "(Approval needed)". With reduced motion nothing moves; the colours stay. The edge and the
  dim never take clicks, and an earlier chat from the history changes none of them. Colours, sizes and timings are
  the `--assistant-*` block in `apps/web/src/index.css`; the state comes from the panel's own run state
  (`apps/web/src/features/assistant/assistantRunState.ts`).
- Results show as cards, built by the server from the tool's own result (`server/internal/assistant/cards.go`), never
  from the model's text: a task (key, title, status, priority, assignees, due date; the card links to the task), a
  task list (exact counts, rows grouped by project or status, five rows until `Show all`), docs and projects. An
  approval of `update_task` shows the task as it was when the server asked, with each changed field as before → after
  (the old value struck through); `create_task` shows the new task as a card. Every argument the preview does not
  show in full (a move to another project, labels, an estimate, an unknown status) stays visible on the card, and a
  change without a before → after line shows its arguments as before. The change carries the task's version
  (`expected_version`): if the task changed in the meantime, it fails instead of overwriting the newer values. A
  message that made changes ends with "N changes applied" and a link per change. Every text in a card is plain text;
  every link is an in-app path built from an id and checked again in the panel.
- Several changes at once: when one request needs several changes, the model proposes them together
  (`propose_changes`, up to 20, `batch.go`). The panel shows one approval group with a card per change (the same
  previews, targets and before → after, read by the server when the batch is proposed), a checkbox per change (all
  ticked at first), `Approve N selected` and `Decline all`. Orbit runs the approved ones in the batch's order, each
  through the normal change path (the member's own permissions, audit, card), and stops at the first failure; the
  summary then says "3 applied · 1 failed · 4 not run" and gives the reason per change. Nothing runs that the user
  did not approve.
- Undo: the summary card has `Undo` per change and `Undo all` for task changes Ask AI made (`undo.go`): a created task
  goes to the trash (restorable there for 30 days), an update gets its previous values back. Undo works only while the
  task is as Ask AI left it (nobody changed it since; else "was changed after Ask AI's change"), within 24 hours, in
  the same chat, and once. Two changes to one task are undone newest first (`Undo all` does that in one go). A change
  Undo could not put back exactly, such as a new description (its colours, alignment, toggles and block ids are not
  in the Markdown that `get_task` and `update_task` carry), has no Undo: its line says "Can't undo", with the reason
  on hover. The model cannot undo anything; the next message tells it what the user undid (an `<orbit-note>` from
  Orbit).
- A task key in an answer (`GEN-1`) is a link with the task's title and status on hover, but only when a card of this
  conversation named that task; other keys, and keys in code, stay text.
- `Follow along` (on by default, saved per browser): a page step moves the page there, unless you are typing in a
  field outside the panel or another modal is open. Off, the panel shows a link instead.
- Suggestions: an empty chat offers three or four prompts that fit the page in view (a task: "Summarize this task",
  "What is blocking this?", "Draft next steps as sub-issues"; a task list: "Summarize open tasks", "What is
  overdue?", "Plan this week"; a doc: "Summarize this doc", "Turn this into tasks"; other pages a general set). After
  an answer a small row of them sits above the field. They come from the page's path only
  (`apps/web/src/features/assistant/composer.ts`); a click sends the prompt, or fills the field when the prompt ends
  open ("Create a task: ").
- Commands: "/" at the start of the field opens a menu (↑/↓, Enter or Tab, Esc; the full prompt shows on hover).
  `/summarize` (this page), `/plan` (this week) and `/standup` (what changed since yesterday) write a plain prompt
  into the field, which you can still edit; text after a typed command is added to it. `/new` starts a new chat.
  `/model` (only when the workspace allows more than one model) lists the allowed models, and `/model haiku` picks one
  at once, like the model menu; it is not sent to the model. A command is only text: it runs like any other message,
  with the same approvals.
- Mentions: "@" opens a picker of people, tasks, projects and docs (the app's own searches). A pick writes `@ENG-12`
  (a task's key, otherwise the name) into the message and shows as a chip above the field. The message sends only
  each mention's kind and id (context entry `mentions`, at most 10, only those still named in the text). The server
  reads each one again through the same tools as the model, as the member (`server/internal/assistant/mentions.go`):
  an id they cannot see, or that does not exist, is dropped: the model is told how many were left out (never which),
  and the member sees a note under the message ("Ask AI could not open 1 mention with your access"). The model gets Orbit's own names and ids
  (`task "ENG-12" "Fix login" (task id …)`), marked as untrusted data; a name the client sent is never used. The
  reads run before the first model step, are not counted as steps, and stop with `Stop`; after 10 seconds the
  message goes without its mentions. The sent message shows its mentions as chips, as plain text.
- Answers are markdown, but they load no image from another origin (it shows as text with its address), show the
  full address of every outside link and draw no Mermaid diagram: an image or a diagram could carry data out in its
  URL.

## Setup

- A workspace owner or admin opens **Settings → AI**, pastes an Anthropic API key, taps **Test** and **Save**, and
  picks a model (Claude Sonnet 5.5 by default, Opus 5.5 or Haiku 5.5).
- **Models per chat:** the admin can also tick other models that members may pick per chat (column
  `workspace_ai_settings.allowed_models`; none by default, so every chat uses the workspace's model). A member picks
  one with the model menu in the panel's header or `/model`; the server stores the pick on the conversation
  (`assistant_conversations.model`) only when it is on the list, and every run checks it again. When an admin takes
  a model off the list, the chat's next run uses the workspace's model, clears the pick and tells the member once
  (AG-UI `CUSTOM` event `orbit.model_fallback`). The daily limit and the usage count every model the same way, per
  model. Only the three offered model ids (`claude-sonnet-5-5`, `claude-opus-5-5`, `claude-haiku-5-5`) can be
  picked or allowed, and they reach the provider unchanged, so behind a gateway these are the model names LiteLLM
  must serve.
- The key is sealed with the app key (`ORBIT_APP_KEY`) for that workspace only and is never shown again: the page
  shows its last four characters. Without an app key the server refuses to store a key.
- `ORBIT_AI_ANTHROPIC_KEY` (or `ORBIT_AI_ANTHROPIC_KEY_FILE`) is optional and used only by workspaces **without a key
  of their own**. Such a workspace's daily token limit is at most `ORBIT_AI_MAX_DAILY_TOKENS` (default 2,000,000); its
  admins cannot raise it. The server refuses to start when `ORBIT_AI_MAX_DAILY_TOKENS` is not a positive whole number.
  - **It is not for a multi-tenant server.** The limit applies per workspace, and there is no server-wide limit and no
    list of workspaces that may use the key: with open registration anyone can make workspaces, and the spend on the
    key grows with their number (workspaces × `ORBIT_AI_MAX_DAILY_TOKENS` a day). On a server that hosts other
    people's accounts, leave it unset; each workspace then brings its own key in Settings → AI.
- `ORBIT_DEV_AI_ANTHROPIC_BASE_URL` points Ask AI at a stand-in for the Anthropic API (`scripts/assistant-fake-model.ts`).
  It is honoured only with `ORBIT_ENV=development` and an `http` loopback address (`127.0.0.1`, `::1`, `localhost`).

### Through a gateway

Ask AI can send its model requests to an Anthropic-compatible gateway (LiteLLM, for one) instead of Anthropic. The
gateway must speak the Anthropic Messages API (`POST /v1/messages`, `GET /v1/models`).

- `ORBIT_AI_ANTHROPIC_BASE_URL`: the gateway's address. It must be `https`, without user info, query or fragment (a
  loopback `http` address is allowed with `ORBIT_ENV=development` only). A trailing `/` or `/v1` is dropped; another
  path stays (`https://ai.example.com/anthropic`). It wins over `ORBIT_DEV_AI_ANTHROPIC_BASE_URL`.
- The key (a workspace's key in Settings → AI, or `ORBIT_AI_ANTHROPIC_KEY`) is then the gateway's key, for LiteLLM a
  virtual key. Ask AI sends it as `x-api-key` and accepts any key that starts with `sk-` (without a gateway: `sk-ant-`).
  The Settings → AI page says so.
- **Keys saved before the gateway was turned on stay as they are**: from then on Ask AI sends them to the gateway,
  which refuses them (and sees them). Remove such a workspace key, and `ORBIT_AI_ANTHROPIC_KEY`, and replace them with
  gateway keys when you turn the gateway on; revoke an Anthropic key that went to a gateway you do not run yourself.
- `ORBIT_AI_GATEWAY_HEADERS` (optional): fixed headers for every request, as `name=value` pairs separated by commas,
  at most 10. A name starts with `x-` and has only lower-case letters, digits and dashes (it is lower-cased; never
  `x-api-key`); a value is 1 to 256 visible ASCII characters and spaces, without commas. The values are not logged.
- `ORBIT_AI_GATEWAY_USER_HEADER` (optional): the name of an `x-` header that carries an HMAC-SHA256 (64 hex digits) of
  the member's id, under a key derived from `ORBIT_APP_KEY` (HKDF, label `orbit ask-ai gateway user v1`). The same
  member always gets the same value on this server, so the gateway can count usage per member, and the value does not
  give away the member's id. It is not anonymous: every request still carries the member's name and email in the
  system prompt, so the gateway can see who asks. It is sent with the model requests of a run and with the Test
  button's model list (the value of the admin who tests). Without an app key no such header is sent. Rotating
  `ORBIT_APP_KEY` changes every member's value, so the gateway's usage per member (and its logs, such as Langfuse)
  starts over under new values.
- Behind a gateway Ask AI does not ask for Anthropic's server-side refusal fallback (the `fallbacks` body field and its
  `anthropic-beta` header): a gateway such as LiteLLM reads a `fallbacks` field as its own setting. A refused answer
  then ends with Ask AI's refusal notice.
- An error message from the gateway (up to 300 characters) reaches the member in the chat and the admin on the Test
  button, as Anthropic's do. Do not let the gateway put secrets or other members' data in its error messages.
- The usage and costs in Settings → AI are what the gateway reports in Anthropic's format, priced at Anthropic's list
  prices: an estimate. The gateway's own bill is what counts.
- The server refuses to start when a gateway variable is not valid, or when `ORBIT_AI_GATEWAY_*` is set without
  `ORBIT_AI_ANTHROPIC_BASE_URL`, so no request ever skips the gateway.

## API

The routes are under `/api/v1/workspaces/{workspace_id}/assistant` (the `assistant` tag of the OpenAPI document). Every
route needs a signed-in member of the workspace; guests and strangers get 404. The settings routes need
`integrations.manage` (owners and admins).

| Route | What it does |
|---|---|
| `GET /settings`, `PUT /settings`, `DELETE /settings/key`, `POST /settings/test` | The key, model, the models members may pick per chat (`allowed_models`: the workspace's model first) and daily limit, with today's and the last 30 days' usage. `PUT` takes `allowed_models` (the other models; absent or null keeps them). |
| `GET /conversation` | The member's current conversation (its AG-UI messages, the approval that waits, if any, and the `model` its next run uses), the models the member may pick (`models`) and the setup state (`ready`, `no_key`, `no_app_key`). `null` when the open one was not used for 6 hours: the panel then starts a new chat. |
| `POST /conversations` | A new conversation; the open one moves to the history (an empty one is deleted). 409 while a run works on one of the member's conversations. |
| `GET /conversations` | The member's own conversations with messages, newest use first: `{conversations: [{id, title, message_count, active, created_at, updated_at}], next_cursor}`. `?limit=` (1–100, default 50) and `?before=<next_cursor>`. |
| `GET /conversations/{conversation_id}` | One of them with its AG-UI messages; an archived one never carries an approval. |
| `PATCH /conversations/{conversation_id}` | Renames it: `{"title": …}`, at most 120 characters, without control or bidi characters (422 `invalid_title`). |
| `DELETE /conversations/{conversation_id}` | Deletes it for good, the open one too; 409 while a run works on it. |
| `POST /conversations/{conversation_id}/continue` | Makes it the open conversation again; the open one moves to the history. What waited in either for approval expires, and their `Allow in this chat` ends. 409 while a run works. |
| `POST /run` | One AG-UI run, answered with server-sent events. |
| `POST /conversations/{conversation_id}/stop` | Stops the conversation's run, on whichever server runs it. |
| `POST /conversations/{conversation_id}/undo` | Undoes changes Ask AI made in the member's open chat: `{"ids": [...]}` (1 to 50 undo ids from the summary cards, 422 `invalid_ids`), answered with `{"results": [{"id", "outcome", "message"}]}`; `outcome` is `undone`, `conflict`, `expired`, `already_undone`, `not_found`, `uncertain` or `failed`. An earlier chat answers 409 `read_only`, a chat a run works on 409 `busy`. |
| `PUT /conversations/{conversation_id}/model` | Picks the model of the member's open chat: `{"model": …}`, one of the allowed models (422 `model_not_allowed`), or `null` for the workspace's model. An earlier chat answers 404 `conversation_gone`. |

A run takes an AG-UI `RunAgentInput`. `threadId` is the conversation id and `runId` is chosen by the client. The server
never trusts the client's transcript: it reads only the last user message of `messages` (at most 8,000 characters),
or the answer in `resume`. Three optional `context` entries are read: `page`, the path the member has open (the server
describes it to the model when every segment looks like an id or a route name), `followAlong` (`off` stops the run
from asking the client to open pages), and `mentions`, a JSON array of `{"kind", "id", "token"}` (kind `task`,
`project`, `doc` or `person`; `token` is the `@` text in the message, used only to show the chip after a reload).

The events are AG-UI 1.0: `RUN_STARTED`, the `TEXT_MESSAGE_*` events of the answer, `TOOL_CALL_START`/`ARGS`/`END`
and `TOOL_CALL_RESULT` for each tool call, then `RUN_FINISHED` or `RUN_ERROR`. Right after `RUN_STARTED`, a `CUSTOM`
event `orbit.model_fallback` (`{"model", "previous"}`) says that the chat's model is no longer allowed and the run uses
the workspace's model, and a `CUSTOM` event `orbit.mentions_dropped` (`{"count"}`) says how many of the message's
mentions the member could not open (the stored user message keeps it as `metadata.mentionsDropped`). A tool call named `navigate` with
`{"url": …, "opened": …}` asks the client to open a page of this app (a same-origin path with the workspace). The
result of `get_task`, `list_tasks`, `create_task`, `update_task`, `list_projects`, `list_docs`, `search_docs` and
`get_doc` may carry a `card` (kind `task`, `tasks`, `projects` or `docs`); a message that made changes ends with a
step named `orbit_summary` whose result is `{"card": {"kind": "summary", "changes": [{"verb", "key", "title",
"href", "outcome", "note", "undo", "noUndo"}]}}`: `outcome` is `applied`, `failed` or `skipped` (a batch also lists what
did not run, with `note` saying why), `undo` is `{"id", "state"}` for a task change that can be undone (`available`,
`undoing`, `undone`, `conflict` or `expired`, as the conversation stands when it is read), and `noUndo` is why an
applied task update has none. That step is not a tool of the model.

## Approvals

- Reads run at once. Every change waits for the member's approval of the exact arguments, which the server keeps
  (the client only answers approve or decline).
- A run that needs an approval finishes with `RUN_FINISHED` and an outcome of type `interrupt`. Each interrupt has an
  `id`, the `toolCallId`, a one-line `message`, `expiresAt` (15 minutes), and `metadata` with the `tool`, its `risk`
  (`write` or `dangerous`), `allowForConversation` and `targets`.
- `targets` name what the change acts on, looked up as the member (`targets.go`): a task by key and title, a doc by
  title, a comment by its author and text, a version by its date, and a member by name and email (only members of the
  workspace; anyone else is "Not a member of this workspace"). A target the member cannot see is "Not found or not
  visible to you", with its id.
- The client answers with a new run whose `resume` is `[{"interruptId": …, "status": "resolved", "payload":
  {"approved": true}}]`. A payload `reason` of `allow_for_conversation` skips the approval of that tool for the rest of
  the conversation, but the server accepts it only for the `write` class without free text (a status, a name,
  assignees, labels, dates, a project's settings). It never applies to:
  - tools that overwrite, replace or move content (MCP's destructive flag), grant access (`add_project_member`,
    `update_teamspace`) or change many things at once (`bulk_update_tasks`, `move_unfinished_cycle_tasks`,
    `mark_all_notifications_read`): the `dangerous` class;
  - changes that carry free text Orbit shows as Markdown or HTML elsewhere (comments, task and status descriptions,
    docs, doc comments, database cells). Which tools those are is derived from their argument names (`richTextArgs`
    in `registry.go`); a test makes every string argument of every change tool be classified;
  - an allowed change whose text holds a link, an image or a diagram: it asks again.
- For `update_task` and `create_task`, `metadata.preview` is the server's reading of the task: `{"kind": "change",
  "task": <task card>, "changes": [{"field", "before", "after"}], "covered": [...]}` (only the fields that change) or
  `{"kind": "create", "task": <task card>, "covered": [...]}`. `covered` names the arguments the preview shows in
  full; the panel folds only those under Details. An argument is covered when it changes nothing or has its own line;
  title and description compare the full text, so a change past what the card shows still gets a line ("changed
  after the first 200 characters"). It is kept with the interrupt, so a reload shows the same preview.
- An argument of a change tool that is sent as `null` or empty text clears that field (a parent detached, a repeat
  stopped), so the card shows it as "None (cleared)" ("None" for a new item) and never leaves it out. A read tool's
  empty arguments are left out.
- A batch (`propose_changes`) is one approval whose `metadata.batch.items` holds each change as the server stored it:
  `{"id", "tool", "risk", "args", "targets", "freeText", "preview"}`. The client answers with the ids it keeps,
  `"payload": {"approved": true, "items": ["c1", "c3"]}`; an id that is not in the waiting batch, a repeat or an empty
  list refuses the whole answer (`invalid_selection`), and nothing runs. The model must pick tools it may call now: a
  batch with a read, a hidden tool or a tool it has not loaded is refused before anyone sees it, and each change counts
  toward the message's tool calls. `Allow in this chat` is never offered for a batch, and a tool allowed for the chat
  still waits inside one.
- An approval that a chat drops unanswered (New chat, Continue of another chat, or a chat left alone past the idle
  window) is audited once as declined, per change, with `reason: "chat_retired"`.
- After a change that ran without an approval, no `navigate` follows for the rest of that message.
- Delete, trash, purge and mail tools are not available to the model, and nothing sends anything outside the workspace.
  Only the member's own Undo moves a task Ask AI created to the trash, through the server, with the member's access.
- The image tools (`read_task_attachment`, `read_doc_file`) are not available: Ask AI passes only structured tool
  results to the model, so an image would arrive empty. `search` is available, without mail.
- Tool results, and the member's and workspace's names, reach the model marked as untrusted data.
- A `list_tasks` result the model reads starts with `totals` (all, open, done, per project and per status), counted
  by Orbit over every task the call's filter matches (one grouped count with the same filter and access checks, not
  only the page), and the model is told to quote them instead of counting. When the tasks do not all fit, whole tasks
  are left out (`items_omitted`), never the counts. If the count fails, the totals cover the listed tasks only and say
  so (`complete: false`).

### What a client must do

- Show an approval's text arguments as plain text (code fences and HTML visible, nothing rendered), with its targets
  first, and send only approve or decline (for a batch, the ids of the changes the member kept).
- Render the model's answers without loading images from other sites (not even through Orbit's image proxy, whose
  request would still carry the address out) and without drawing Mermaid diagrams, and show the full address of every
  external link. Text the assistant read can try to make the browser send data elsewhere.
- Open a `navigate` URL only when it is a path of this app.
- Take cards only from a result's `card` field of the tools that have one (the server drops any `card` a tool returns
  itself), show their texts as plain text, and follow only their in-app links.

## Limits

- Per message: 12 model steps and 20 tool calls; per run: 4 minutes. A read tool call stops at the run's time limit
  and after 60 seconds; an approved change runs to its end. When the time is up, the calls not run yet are answered
  as not run and the message ends.
- Stop and a closed connection end the run at once. Stop works across servers: it marks the conversation, and the
  server that runs it checks the mark every 2 seconds.
- Per member: 20 model requests a minute (shared by every server of the database).
- Per workspace: a daily token limit (default 2,000,000 per UTC day; cache reads count a tenth), set in Settings → AI.
  - It limits **tokens, not money**. At 2,000,000 tokens a day the cost lies roughly between all-input and
    all-output prices: Claude Haiku 5.5 about $0.20–$1, Sonnet 5.5 about $4–$20, Opus 5.5 about $8–$40 a day
    (list prices; your Anthropic invoice is what counts). Set a spend limit in the Anthropic Console as well.
  - Every model request is reserved **before** it goes out, at an estimate (its input size plus the most output it
    may write), and settled afterwards to what it used. The check and the reservation are one workspace transaction,
    so concurrent requests (several members, several servers) cannot all pass the limit: a request goes out only when
    today's tokens and its estimate together fit under the limit. A request cut off after it was sent (Stop, time
    limit, closed connection, broken stream, an error in the middle of the stream) keeps its whole output budget,
    because output and thinking before the stop are billed but not reported. A request that fails to connect is not
    retried, as it may already be billed.
- When the limits cannot be checked (a database error), no request goes out.

## Retention

- Conversations are kept for 30 days after their last use (`conversationTTL` in `store.go`), at most 100 per member
  and workspace (a new chat deletes the oldest beyond that), each up to 2 MB (then it takes no new messages: start a
  new chat). They hold the tool results (task, doc and chat content), so the hourly `assistant.purge` job deletes
  expired ones (in batches, safe to stop), and those of members who left the workspace. A conversation is thus gone
  at most about an hour after it expires (and from backups made after that); until then nothing shows or opens it.
- Removing a member from a workspace deletes their conversations there at once (a rejoin does not bring them back),
  and deleting an account deletes all of its conversations. When a workspace is deleted for good, its conversations
  go with it.
- A conversation keeps the tool results as the member saw them then. Losing access to one project (a private project
  they leave or are removed from) while staying in the workspace does not change those earlier answers: they stay in
  the member's own history until the chat expires (30 days after its last use) or the member deletes it. Every new
  run reads with the member's access of that moment, so nothing new about the project reaches them. Removing them
  from the workspace deletes their conversations at once.
- A conversation is private to its member: nobody else can list, open, rename, continue or delete it, not even a
  workspace owner or admin, and no admin page or workspace export includes it (instance backups hold it, like every
  table). The API answers another member's or another workspace's conversation with 404.
- Undo records are kept with the conversation (at most 200) and work for 24 hours after the change, only in the
  member's open chat (an earlier chat of the history is read-only and shows no Undo; continuing it brings Undo back
  while the 24 hours last). An undo of a created task is refused when someone gave it sub-issues since (also when one
  is added during the undo: the task is put back from the trash, or the member is told to check the trash when that
  fails), and when it has comments (anyone's: a comment does not change the task's version, and it would go to the
  trash with the task). An update that changed the description, moved the task under another parent, changed its
  recurrence or marked it a duplicate, and a status change of a recurring task, cannot be undone. A task the member
  can no longer open is left as it is. An undo does not reverse side effects of automations.
- Token usage per request (counts only, no content) is kept for 31 days, for the usage in Settings → AI; the same job
  deletes older rows.

## Usage and cost

Settings → AI shows, for today and the last 30 days: requests, new input, cache reads, cache writes and output
(thinking included), as Anthropic reported them, and a rough cost at list prices (`RatesOf` in `settings.go`).
Anthropic's `input_tokens` is only the uncached remainder, so each kind of input is counted and priced on its own:
cache reads at a small part of the input price, 5-minute cache writes at 1.25 times input. Haiku 5.5 requests with a
prompt over 100,000 tokens use its long-prompt rates. A request answered by a model without known prices is listed as
"not priced". Prices can change: the invoice is what counts.

## Audit

Changes made by Ask AI are audited as the member with request id `assistant` and `via: "assistant"`, plus an
`assistant.change` row (applied, declined or failed) per change, also per change of a batch. Each undo tried on a
task writes `assistant.undo` (success when undone, failure otherwise, with the outcome, the task id and the change
undone, `create_task` or `update_task`); its own writes are audited
like Ask AI's changes. Settings changes write
`workspace.ai_settings_updated` (never the key).
