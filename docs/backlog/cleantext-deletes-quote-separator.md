---
worth: maybe
where: lib/tgspam/detector.go:cleanText
added: 2026-09-21
---
# cleanText joins adjacent words across line breaks

`cleanText` skips every `unicode.Cc` and `unicode.Cf` rune with no replacement, and LF, CR and TAB are in
`Cc`. Removing LF or CR can join adjacent words: `"пишите в\nличку"` becomes
`"пишите вличку"` and the stop phrase `в личку` misses it. The newline `SpamFilter.OnMessage` puts between a
post and its quoted text is one case. Stop words, similarity, the classifier and all three LLM
providers see the fused form, while `UpdateSpam`/`UpdateHam` store samples with LF replaced by a space, so
training and checking tokenize differently.

Replay of radio-t production messages from 2026-11-14 to 2026-12-01: 2,880 distinct texts through `transform`
and `SpamFilter.OnMessage`, production thresholds, only samples stored before 2026-11-14. Every user was
checked whether approved or not; the 2,406 approved-user messages stand in for ham. All 23 verdict flips
were read.

- A, every LF, CR and TAB becomes a space: 10 more spam posts flagged, 11 new ham flags, 2 ham flags cleared.
  The ham flips are mostly replies: the replay ran with the parent text appended to them, and
  `OnMessage` appends only quotes, so the ham count of a new replay can differ.
- B, only the sender's own text gets spaces, the appended quote is cleaned as today: the same 10, 1 new ham
  flag.

Jev, duplicates, Lua and CAS were not replayed. Production had caught all 10 through Jev, so they are no gain
there, and Jev's input changes too. A new ham flag can become a ban unless an approval or a veto clears it;
non-veto Jev is not asked once the base checks flag spam. Installs without an LLM may gain, with no measured
false-ban rate. A changes both the join
and the whitespace inside the quote, so the replay does not say which of the two causes the reply flips.
Revisiting this needs a replay with Jev, and one that isolates the separator.
