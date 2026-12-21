---
worth: yes
where: app/events/listener.go:procEvents
added: 2026-12-21
---
# linked channel posts are spam-checked when the startup lookup fails

`procEvents` skips posts from the linked channel only by comparing `SenderChat.ID` with `l.linkedChannelID`.
When the startup `GetChat` that resolves it fails with a non-timeout error (a connection reset, a Telegram
error), the bot starts with `linkedChannelID == 0`, so automatic forwards from the group's own channel go
through the spam checks. With `--meta.forward` on, that can ban the linked channel from its discussion group,
against README's linked-channel section. Timeouts stop startup since PR #503, so this is the non-timeout path
only. `reports.go` (`DirectUserReport`) already falls back to `IsAutomaticForward` for the same case. Fix:
skip `IsAutomaticForward` posts in the monitored group as well. Surfaced by the review of PR #503.
