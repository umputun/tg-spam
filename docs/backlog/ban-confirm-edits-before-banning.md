---
worth: later
where: app/events/admin.go:callbackBanConfirmed
added: 2026-12-21
---
# ban confirmation edits the message before running the ban

`callbackBanConfirmed` first edits the admin-chat message to its confirmed text and removes the keyboard,
and returns on an edit error before `UpdateSpam` and `deleteAndBan` run. When the edit fails after Telegram
applied it (a reset, or since PR #503 a response slower than `--telegram.timeout`), the admin sees a
confirmed ban with no buttons left, while in training mode the ban never ran and a soft ban is never turned
into a permanent one. Fix: run the moderation action first, then edit the message. Surfaced by the review
of PR #503.
