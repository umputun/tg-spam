---
worth: no
where: app/events/admin.go:MsgHandler
added: 2026-12-01
---
# requiring the forward's origin to equal the located sender bans the wrong person

The locator keys messages on (gid, text hash) with an upsert, so when two users post the same text in the
main group, forwarding the earlier post to the admin chat deletes the later one and bans its sender. The
obvious fix is to require `fwdID` (from `ForwardOrigin`) to equal `info.UserID`, and to use the fallback
otherwise. It does not work: Telegram's `ForwardOrigin` names the original author. When a spammer forwards
someone's post into the group and an admin forwards that on, `fwdID` is the original author and the located
sender is the spammer, so the check would ban the author and leave the spam in the group. Nothing in the
forward identifies the group post, so the ambiguity stays.
