---
worth: later
where: app/events/admin.go:ReportBan, app/events/admin.go:callbackUnbanConfirmed
added: 2026-12-10
---
# ban report is not sent when the spam text is near Telegram's length limit

`ReportBan` puts the whole spam text into the admin-chat report without shortening it. A spam post close to
Telegram's 4096-character message limit, plus the "permanently banned <user>" header, goes over it: the send
fails, the ban is already applied, and the admin chat gets no report and no unban button. The report for a
testing-chat ban adds a ~40-character "in testing chat <id>, handle it there" note, so the window is a bit
wider there. `truncateString` (`app/events/events.go`) already exists and is used for report notifications.
Shortening changes the training text `getCleanMessage` reads back from the report, so the ban-confirm path
would learn a cut sample. Surfaced by the revmux review of PR #498.

The same limit hits the unban path. `callbackUnbanConfirmed` edits the report by appending the "unbanned by"
line and, when the report has none, the original detection results; a report that fit can go over 4096 on
that edit. The edit error returns before the `--message.unban` group message is sent, so the user is unbanned
and approved but gets no apology. Sending the message before the edit alone is not the fix: a retried
callback would post it twice. Surfaced by the review of PR #497.
