---
worth: later
where: CLAUDE.md
added: 2026-12-05
---
# CLAUDE.md cites stale listener.go line numbers

The Rich Message, Short Message Flood and Document Detection sections cite `listener.go:397-398` for the
empty-text intake guard and `listener.go:419-422` for the anonymous-admin skip. Both drifted: the guard is
in `procEvents` near line 418 and the skip near line 442. An agent following the numbers lands in the DM
block. Replace the line numbers with the function name and the guard's expression so they stop drifting.
Surfaced by the revmux round on PR #493 (sticker check).
