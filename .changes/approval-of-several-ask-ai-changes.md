---
type: added
---
Approval of several Ask AI changes at once, and `Undo` for the task changes Ask AI made

- When one request needs several changes, Ask AI proposes them as one group with a card and a checkbox per change; Orbit runs only the ticked ones, in order, and stops at the first failure. The summary card has `Undo` per change and `Undo all` for 24 hours, while nobody changed the task since. A description change, and a created task that has sub-issues or comments by then, are not undone, and the panel says why
