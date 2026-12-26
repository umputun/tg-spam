---
worth: later
where: lib/tgspam/duplicate.go:check
added: 2026-12-25
---
# a check-only request counts as a repeat for the member

`duplicateDetector.check` ignores `req.CheckOnly` and records every request that has a user ID. The web UI
check form and `POST /check` run on the same detector as the bot, so checking a member's message there with
his ID adds one occurrence to his live history. With `--duplicates.threshold=3`, his second identical message
in the chat is then counted as the third and gets him banned, approved or not.

`isShortMsgFlood` already returns early on `CheckOnly`. Here the check form should still report the current
count, so the fix is to count without recording. Found in the review of PR #509 by reading the code, not
reproduced.
