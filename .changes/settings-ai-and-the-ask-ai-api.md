---
type: added
---
`Settings` → `AI`, where a workspace adds its Anthropic API key for Ask AI, and the Ask AI API for AG-UI clients

- A workspace owner or admin adds the key, picks the model and sets a daily token limit; the page shows the token usage and a rough cost, on the web and in the mobile app
- Through the API, Ask AI reads and changes tasks, docs and chat as the signed-in member, and every change waits for the member's approval, which names what it acts on
- The app has no Ask AI chat yet: a client that speaks AG-UI talks to the API
