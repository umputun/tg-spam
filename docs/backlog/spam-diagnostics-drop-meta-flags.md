---
worth: later
where: app/events/admin.go:directReport
added: 2026-12-05
---
# /spam diagnostics drop every meta flag

`directReport` builds `diagMsg` from text, quote, sender and `SenderChat` only, so the check results posted
to the admin chat after an admin `/spam` report say "not a forwarded message", "text or no document",
"no contact without text", "not an external reply" and "no sticker" for messages that have them. The ban
itself is unaffected; only the diagnostic lines are wrong.

Fix: copy the media and meta flags (`WithForward`, `WithDocument`, `WithContact`, `WithSticker`, ...) from
the reported message into `diagMsg`, likely by running it through `transform`. Surfaced by the revmux round
on PR #493 (sticker check).
