---
worth: later
where: app/bot/spam.go:ReloadSamples
added: 2026-12-26
---
# a sample reload during an update can put the old class back in memory

`ReloadSamples` opens its database readers before `LoadSamples` takes the detector lock. On PostgreSQL an
`UpdateHam` of a known spam sample can be saved in between, and the reload then loads the older result: the
text is ham in the storage and spam in memory until the next reload, so the similarity check flags it again.
`RemoveSpam` of that text passes the class check in `Detector.removeSample`, which trusts the memory, and
deletes the ham record, because the storage deletes by text alone.

It needs two admin actions at the same moment, such as an unban during a dictionary edit. Found by reading
the code, not reproduced. The fix is to serialize reloads with sample updates and removals, from opening the
readers to installing the loaded samples. Surfaced by the review of the follow-up to PR #511.
