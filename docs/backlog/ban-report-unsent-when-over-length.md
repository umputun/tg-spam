---
worth: later
where: app/events/admin.go:ReportBan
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
