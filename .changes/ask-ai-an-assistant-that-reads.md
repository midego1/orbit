---
type: added
---
`Settings` → `AI` and the Ask AI server API, an assistant that reads and changes tasks, docs and chat for the signed-in member and asks for approval before every change

- A workspace owner or admin adds an Anthropic API key in `Settings` → `AI`, picks the model and sets a daily token limit; the page shows the token usage and a rough cost
- A run is an AG-UI request under `/api/v1/workspaces/{workspace_id}/assistant` that streams server-sent events; the approval names what a change acts on: a task by key and title, a doc by title, a member by name and email
