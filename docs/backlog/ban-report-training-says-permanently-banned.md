---
worth: later
where: app/events/admin.go:ReportBan
added: 2026-12-10
---
# training-mode ban report says "permanently banned"

`ReportBan` prefixes "would have " only in dry mode. In training mode the listener skips the ban and still
reports "permanently banned <user>", while `ReportUserBan` for the same mode says
"[training] would have permanently banned". The dry-mode wording came from 97aeeaf3 and never covered
training. `extractUsername` matches "permanently banned" anywhere on the first line, so a prefix keeps
unban approval working. Surfaced by the revmux review of PR #498.
