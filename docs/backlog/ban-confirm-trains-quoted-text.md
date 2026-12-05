---
worth: maybe
where: app/events/admin.go:ReportBan
added: 2026-12-05
---
# ban confirmation trains spam samples on quoted text

`ReportBan` appends `msg.Quote` to the notification body, and "keep it banned" passes that body through
`getCleanMessage` to `UpdateSpam`. When the banned message has no text of its own (a caption-less document,
a contact card, a sticker with `--meta.sticker`) posted as a reply, the whole trained sample is the quoted
text someone else wrote. A later harmless message repeating that text can then match the spam samples.

Quote-as-body was added on purpose in f2a2a051, so the fix is a design call: exclude the quote from
the trainable part of the notification, or train only on authored text. Surfaced by the revmux round on
PR #493 (sticker check).
