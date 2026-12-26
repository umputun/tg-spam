package tgspam

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/umputun/tg-spam/lib/spamcheck"
)

// MetaCheck represents a function type that takes a `spamcheck.Request` as input and returns a boolean value and a `spamcheck.Response`.
// The boolean value indicates whether the check. It checks the message's meta.
type MetaCheck func(req spamcheck.Request) spamcheck.Response

// LinksCheck is a function that returns a MetaCheck function that checks the number of links in the message.
// It uses custom meta-info if it is provided, otherwise it counts the number of links in the message.
func LinksCheck(limit int) MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		links := req.Meta.Links
		if links == 0 {
			links = strings.Count(req.Msg, "http://") + strings.Count(req.Msg, "https://")
		}
		if links > limit {
			return spamcheck.Response{
				Name:    "links",
				Spam:    true,
				Details: fmt.Sprintf("too many links %d/%d", links, limit),
			}
		}
		return spamcheck.Response{Spam: false, Name: "links", Details: fmt.Sprintf("links %d/%d", links, limit)}
	}
}

var linkRe = regexp.MustCompile(`https?://\S+`)

// LinkOnlyCheck is a function that returns a MetaCheck function that checks if the req.Msg contains only links.
// A link that replies to a message with words is not flagged.
func LinkOnlyCheck() MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if strings.TrimSpace(req.Msg) == "" {
			return spamcheck.Response{
				Name:    "link-only",
				Spam:    false,
				Details: "empty message",
			}
		}
		msgWithoutLinks := linkRe.ReplaceAllString(req.TextWithReply(), "")
		msgWithoutLinks = strings.TrimSpace(msgWithoutLinks)

		if msgWithoutLinks == "" {
			return spamcheck.Response{
				Name:    "link-only",
				Spam:    true,
				Details: "message contains links only",
			}
		}
		return spamcheck.Response{Spam: false, Name: "link-only", Details: "message contains text"}
	}
}

var mentionRe = regexp.MustCompile(`@[a-zA-Z0-9_]+`)

// MentionOnlyCheck is a function that returns a MetaCheck function that checks if the req.Msg
// contains nothing but mentions plus trivial content (digits, whitespace or punctuation) in any
// position. It catches messages like "@user 3" where a spammer posts a bare mention and a number
// and no real text. The check is gated on at least one mention being present, so messages without
// mentions (e.g. a lone number) are never flagged.
//
// Limitations: only literal "@name" mentions are stripped, so a text_mention (a display-name
// mention with no "@") keeps its name in the residue and is not flagged. A mention-only
// message with a quote, or one that replies to a message with words, is not flagged either.
func MentionOnlyCheck() MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if req.Meta.Mentions == 0 {
			return spamcheck.Response{Name: "mention-only", Spam: false, Details: "no mentions"}
		}
		if strings.TrimSpace(req.Msg) == "" {
			return spamcheck.Response{Name: "mention-only", Spam: false, Details: "empty message"}
		}
		residue := mentionRe.ReplaceAllString(req.TextWithReply(), "")
		for _, r := range residue {
			if unicode.IsDigit(r) || unicode.IsSpace(r) || unicode.IsPunct(r) {
				continue
			}
			// a letter, emoji or other meaningful symbol remains, so it is more than mentions
			return spamcheck.Response{Name: "mention-only", Spam: false, Details: "message contains text"}
		}
		return spamcheck.Response{Name: "mention-only", Spam: true, Details: "message contains mentions only"}
	}
}

// ImagesCheck is a function that returns a MetaCheck function.
// It checks if the message has images with insufficient text. When minTextLen > 0, images with text
// shorter than minTextLen are flagged as spam. When minTextLen == 0, only images without any text are flagged.
// The text of the message replied to counts, so a bare photo replying to a long enough message passes.
func ImagesCheck(minTextLen int) MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if req.Meta.Images == 0 {
			return spamcheck.Response{Spam: false, Name: "images", Details: "text or no images"}
		}
		text := req.TextWithReply()
		if text == "" {
			return spamcheck.Response{Name: "images", Spam: true, Details: "image without text"}
		}
		textLen := len([]rune(text))
		if minTextLen > 0 && textLen < minTextLen {
			return spamcheck.Response{
				Name:    "images",
				Spam:    true,
				Details: fmt.Sprintf("image with short text (%d chars)", textLen),
			}
		}
		return spamcheck.Response{Spam: false, Name: "images", Details: "text or no images"}
	}
}

// VideosCheck is a function that returns a MetaCheck function.
// It checks if the message has a video with insufficient text. When minTextLen > 0, videos with text
// shorter than minTextLen are flagged as spam. When minTextLen == 0, only videos without any text are flagged.
// The text of the message replied to counts, so a bare video replying to a long enough message passes.
func VideosCheck(minTextLen int) MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if !req.Meta.HasVideo {
			return spamcheck.Response{Spam: false, Name: "videos", Details: "text or no video"}
		}
		text := req.TextWithReply()
		if text == "" {
			return spamcheck.Response{Name: "videos", Spam: true, Details: "video without text"}
		}
		textLen := len([]rune(text))
		if minTextLen > 0 && textLen < minTextLen {
			return spamcheck.Response{
				Name:    "videos",
				Spam:    true,
				Details: fmt.Sprintf("video with short text (%d chars)", textLen),
			}
		}
		return spamcheck.Response{Spam: false, Name: "videos", Details: "text or no video"}
	}
}

// AudioCheck is a function that returns a MetaCheck function.
// It checks if the message has audio with insufficient text. When minTextLen > 0, audio with text
// shorter than minTextLen is flagged as spam. When minTextLen == 0, only audio without any text is flagged.
// The text of the message replied to counts, so a bare audio replying to a long enough message passes.
func AudioCheck(minTextLen int) MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if !req.Meta.HasAudio {
			return spamcheck.Response{Spam: false, Name: "audio", Details: "text or no audio"}
		}
		text := req.TextWithReply()
		if text == "" {
			return spamcheck.Response{Name: "audio", Spam: true, Details: "audio without text"}
		}
		textLen := len([]rune(text))
		if minTextLen > 0 && textLen < minTextLen {
			return spamcheck.Response{
				Name:    "audio",
				Spam:    true,
				Details: fmt.Sprintf("audio with short text (%d chars)", textLen),
			}
		}
		return spamcheck.Response{Spam: false, Name: "audio", Details: "text or no audio"}
	}
}

// DocumentsCheck is a function that returns a MetaCheck function.
// It checks if the message has a document with insufficient text. When minTextLen > 0, documents with text
// shorter than minTextLen are flagged as spam. When minTextLen == 0, only documents without any text are flagged.
// A forwarded document is not special-cased: telegram delivers the original caption as the message text, so a
// forwarded file goes through the same text-length gate as a directly posted one.
// Unlike the sibling media checks it measures req.AuthoredText(), without the quote and the message replied to:
// that text was written by someone else, so replying to a long enough message would otherwise buy a
// caption-less file immunity.
func DocumentsCheck(minTextLen int) MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if !req.Meta.HasDocument {
			return spamcheck.Response{Spam: false, Name: "documents", Details: "text or no document"}
		}
		authored := req.AuthoredText()
		if authored == "" {
			return spamcheck.Response{Name: "documents", Spam: true, Details: "document without text"}
		}
		textLen := len([]rune(authored))
		if minTextLen > 0 && textLen < minTextLen {
			return spamcheck.Response{
				Name:    "documents",
				Spam:    true,
				Details: fmt.Sprintf("document with short text (%d chars)", textLen),
			}
		}
		return spamcheck.Response{Spam: false, Name: "documents", Details: "text or no document"}
	}
}

// ContactCheck is a function that returns a MetaCheck function.
// It checks if the message has a shared contact and no text authored by the sender, i.e. it contains only
// the contact. Quoted text appended to the message does not count as authored text.
func ContactCheck() MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if req.Meta.HasContact && req.AuthoredText() == "" {
			return spamcheck.Response{
				Name:    "contact",
				Spam:    true,
				Details: "contact without text",
			}
		}
		return spamcheck.Response{Spam: false, Name: "contact", Details: "no contact without text"}
	}
}

// StickerCheck is a function that returns a MetaCheck function.
// It checks if the message is a sticker. Telegram stickers carry no text, so presence alone decides.
func StickerCheck() MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if req.Meta.HasSticker {
			return spamcheck.Response{Name: "sticker", Spam: true, Details: "sticker message"}
		}
		return spamcheck.Response{Name: "sticker", Spam: false, Details: "no sticker"}
	}
}

// ForwardedCheck is a function that returns a MetaCheck function.
// It checks if the message is a forwarded message.
func ForwardedCheck() MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if req.Meta.HasForward {
			return spamcheck.Response{
				Name:    "forward",
				Spam:    true,
				Details: "forwarded message",
			}
		}
		return spamcheck.Response{
			Name:    "forward",
			Spam:    false,
			Details: "not a forwarded message",
		}
	}
}

// ExternalReplyCheck is a function that returns a MetaCheck function.
// It checks if the message replies to a message from another chat (external_reply).
func ExternalReplyCheck() MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if req.Meta.HasExternalReply {
			return spamcheck.Response{
				Name:    "external-reply",
				Spam:    true,
				Details: "external reply",
			}
		}
		return spamcheck.Response{
			Name:    "external-reply",
			Spam:    false,
			Details: "not an external reply",
		}
	}
}

// KeyboardCheck is a function that returns a MetaCheck function.
// It checks if the message has a keyboard (buttons).
func KeyboardCheck() MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if req.Meta.HasKeyboard {
			return spamcheck.Response{
				Name:    "keyboard",
				Spam:    true,
				Details: "message with keyboard",
			}
		}
		return spamcheck.Response{
			Name:    "keyboard",
			Spam:    false,
			Details: "no keyboard",
		}
	}
}

// MentionsCheck is a function that returns a MetaCheck function.
// It checks if the number of mentions in the message exceeds the specified limit.
// If limit is negative, the check is disabled.
func MentionsCheck(limit int) MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if limit < 0 {
			return spamcheck.Response{
				Name:    "mentions",
				Spam:    false,
				Details: "check disabled",
			}
		}
		if req.Meta.Mentions > limit {
			return spamcheck.Response{
				Name:    "mentions",
				Spam:    true,
				Details: fmt.Sprintf("too many mentions %d/%d", req.Meta.Mentions, limit),
			}
		}
		return spamcheck.Response{
			Name:    "mentions",
			Spam:    false,
			Details: fmt.Sprintf("mentions %d/%d", req.Meta.Mentions, limit),
		}
	}
}

// UsernameSymbolsCheck is a function that returns a MetaCheck function.
// It checks if the username contains any of the prohibited symbols.
// If symbols is empty, the check is disabled.
func UsernameSymbolsCheck(symbols string) MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if symbols == "" {
			return spamcheck.Response{
				Name:    "username-symbols",
				Spam:    false,
				Details: "check disabled",
			}
		}

		if req.UserName == "" {
			return spamcheck.Response{
				Name:    "username-symbols",
				Spam:    false,
				Details: "no username",
			}
		}

		for _, symbol := range symbols {
			if strings.ContainsRune(req.UserName, symbol) {
				return spamcheck.Response{
					Name:    "username-symbols",
					Spam:    true,
					Details: fmt.Sprintf("username contains prohibited symbol '%c'", symbol),
				}
			}
		}

		return spamcheck.Response{
			Name:    "username-symbols",
			Spam:    false,
			Details: "no prohibited symbols in username",
		}
	}
}

// GiveawayCheck is a function that returns a MetaCheck function.
// It checks if the message has a giveaway.
func GiveawayCheck() MetaCheck {
	return func(req spamcheck.Request) spamcheck.Response {
		if req.Meta.HasGiveaway {
			return spamcheck.Response{
				Name:    "giveaway",
				Spam:    true,
				Details: "giveaway message",
			}
		}
		return spamcheck.Response{Spam: false, Name: "giveaway", Details: "no giveaway"}
	}
}
