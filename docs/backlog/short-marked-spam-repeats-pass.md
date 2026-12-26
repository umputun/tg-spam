---
worth: maybe
where: lib/tgspam/detector.go:Check
added: 2026-12-25
---
# exact repeats of short spam already marked can pass again

Outside dry run, an admin's `/spam` reply on a message under `MinMsgLen` (50 by default) stores it as a user
spam sample. `Check` skips similarity and the classifier for short messages, so that sample alone never
catches the same text from the next account. Other checks still can.

The skip itself is deliberate: both checks work badly on short text. An exact repeat of a marked sample is a
different case. A fix would compare a short message exactly with the user spam samples, in the form they are
stored (line breaks replaced by spaces), let a ham sample with the same text win, forget a removed sample, and
leave `MinMsgLen` alone. User samples also come from report auto-bans, so decide whether those count.

Nobody has shown how often this happens, hence `maybe`: 3 of the 182 samples in `data/spam-samples.txt` are
under 50 characters.
