---
worth: maybe
where: lib/tgspam/detector.go:Check
added: 2026-12-29
---
# with --min-msg-len=0 a message without text is still sent to LLMs

#516 stopped sending short messages without text to LLMs. With `--min-msg-len=0` no message is short, so a photo
without a caption from an unapproved user still goes to OpenAI as a message with no content, and the API rejects it
with 400 on every attempt, whatever `--openai.check-short-messages` says. Blank text of at least `--min-msg-len`
characters takes the same path.

`maybe` because the simple fix, skipping the LLM block when the cleaned text is blank, changes who gets banned. In veto
mode jev or gemini can answer "not spam" about the empty text and clear a message another check flagged. With jev veto
on, a forward without text flagged by `--meta.forward` passes today and would be a ban. The model has nothing to judge
there, so the clearing is hard to defend, but it is a moderation decision. Skipping only when no other check flagged the
message would stop the failed requests without adding bans.
