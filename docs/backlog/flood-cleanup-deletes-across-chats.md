---
worth: maybe
where: app/storage/locator.go:GetUserMessageIDs
added: 2026-12-25
---
# flood cleanup deletes by message IDs collected from other chats

When `--max-short-msg-count` bans a user, `isShortMsgFlood` returns his earlier message IDs in `ExtraDeleteIDs`.
`UserMessageIDs` selects them by `gid` and `user_id` only, so messages from a testing chat are included, while
`deleteExtraMessages` (`app/events/listener.go`) deletes every ID in the chat where the ban happened. An ID from
the testing chat can belong to somebody else's message there. `CountUserMessages` counts across chats too.

It needs the flood check on and a testing chat (`--testing-id`) where the same user also writes. Found by
reading the code, not reproduced. A fix has to pass the chat ID through `MessageCounter`, an exported v1
interface in `lib/tgspam`, without breaking its consumers.
