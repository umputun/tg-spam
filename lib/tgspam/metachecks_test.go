package tgspam

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/umputun/tg-spam/lib/spamcheck"
)

func TestLinksCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		limit    int
		expected spamcheck.Response
	}{
		{
			name: "No links",
			req: spamcheck.Request{
				Msg: "This is a message without links.",
			},
			limit:    2,
			expected: spamcheck.Response{Name: "links", Spam: false, Details: "links 0/2"},
		},
		{
			name: "Below limit with meta",
			req: spamcheck.Request{
				Msg: "Check out this link: http://example.com",
				Meta: spamcheck.MetaData{
					Links: 1,
				},
			},
			limit:    2,
			expected: spamcheck.Response{Name: "links", Spam: false, Details: "links 1/2"},
		},
		{
			name: "Above limit with meta",
			req: spamcheck.Request{
				Msg: "Too many links here: http://example.com and https://example.org",
				Meta: spamcheck.MetaData{
					Links: 3,
				},
			},
			limit: 2,
			expected: spamcheck.Response{
				Name:    "links",
				Spam:    true,
				Details: "too many links 3/2",
			},
		},
		{
			name: "Above limit by counting in message",
			req: spamcheck.Request{
				Msg: "Too many links here: http://example.com and https://example.org",
			},
			limit: 1,
			expected: spamcheck.Response{
				Name:    "links",
				Spam:    true,
				Details: "too many links 2/1",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := LinksCheck(tt.limit)
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestLinkOnlyCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		expected spamcheck.Response
	}{
		{
			name: "with no links",
			req: spamcheck.Request{
				Msg: "This is a message without links.",
			},
			expected: spamcheck.Response{Name: "link-only", Spam: false, Details: "message contains text"},
		},
		{
			name: "with only links",
			req: spamcheck.Request{
				Msg: "http://example.com https://example.org",
			},
			expected: spamcheck.Response{Name: "link-only", Spam: true, Details: "message contains links only"},
		},
		{
			name: "with a single link, no text",
			req: spamcheck.Request{
				Msg: " https://example.org ",
			},
			expected: spamcheck.Response{Name: "link-only", Spam: true, Details: "message contains links only"},
		},
		{
			name: "with text and links",
			req: spamcheck.Request{
				Msg: "Check out this link: http://example.com",
			},
			expected: spamcheck.Response{Name: "link-only", Spam: false, Details: "message contains text"},
		},
		{
			name: "Empty message",
			req: spamcheck.Request{
				Msg: "",
			},
			expected: spamcheck.Response{Name: "link-only", Spam: false, Details: "empty message"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := LinkOnlyCheck()
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestMentionOnlyCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		expected spamcheck.Response
	}{
		{
			name:     "no mentions",
			req:      spamcheck.Request{Msg: "just a plain message", Meta: spamcheck.MetaData{Mentions: 0}},
			expected: spamcheck.Response{Name: "mention-only", Spam: false, Details: "no mentions"},
		},
		{
			name:     "bare number without mention",
			req:      spamcheck.Request{Msg: "3", Meta: spamcheck.MetaData{Mentions: 0}},
			expected: spamcheck.Response{Name: "mention-only", Spam: false, Details: "no mentions"},
		},
		{
			name:     "mention only",
			req:      spamcheck.Request{Msg: "@blah", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: true, Details: "message contains mentions only"},
		},
		{
			name:     "mention with trailing number",
			req:      spamcheck.Request{Msg: "@blah 3", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: true, Details: "message contains mentions only"},
		},
		{
			name:     "mention with several numbers",
			req:      spamcheck.Request{Msg: "@blah 42 55", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: true, Details: "message contains mentions only"},
		},
		{
			name:     "several mentions with number",
			req:      spamcheck.Request{Msg: "@a @b 3", Meta: spamcheck.MetaData{Mentions: 2}},
			expected: spamcheck.Response{Name: "mention-only", Spam: true, Details: "message contains mentions only"},
		},
		{
			name:     "mention with punctuation only",
			req:      spamcheck.Request{Msg: "@blah !!!", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: true, Details: "message contains mentions only"},
		},
		{
			name:     "mention with real word",
			req:      spamcheck.Request{Msg: "@john thanks", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: false, Details: "message contains text"},
		},
		{
			name:     "mention with non-latin word",
			req:      spamcheck.Request{Msg: "@user привет", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: false, Details: "message contains text"},
		},
		{
			name:     "mention with emoji",
			req:      spamcheck.Request{Msg: "@user 😀", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: false, Details: "message contains text"},
		},
		{
			name:     "multiple mentions no other content",
			req:      spamcheck.Request{Msg: "@a @b", Meta: spamcheck.MetaData{Mentions: 2}},
			expected: spamcheck.Response{Name: "mention-only", Spam: true, Details: "message contains mentions only"},
		},
		{
			name:     "mention with percent sign is punctuation",
			req:      spamcheck.Request{Msg: "@user 100%", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: true, Details: "message contains mentions only"},
		},
		{
			name:     "mention with ascii symbol is not trivial",
			req:      spamcheck.Request{Msg: "@user +1", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: false, Details: "message contains text"},
		},
		{
			name:     "text_mention name without literal at is not stripped",
			req:      spamcheck.Request{Msg: "Alice 3", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: false, Details: "message contains text"},
		},
		{
			name:     "mention count set but empty text",
			req:      spamcheck.Request{Msg: "  ", Meta: spamcheck.MetaData{Mentions: 1}},
			expected: spamcheck.Response{Name: "mention-only", Spam: false, Details: "empty message"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := MentionOnlyCheck()
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestImagesCheck(t *testing.T) {
	tests := []struct {
		name       string
		minTextLen int
		req        spamcheck.Request
		expected   spamcheck.Response
	}{
		{
			name: "no images and text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "This is a message with text.", Meta: spamcheck.MetaData{Images: 0}},
			expected: spamcheck.Response{Name: "images", Spam: false, Details: "text or no images"},
		},
		{
			name: "images with long text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "This is a message with text and an image.", Meta: spamcheck.MetaData{Images: 1}},
			expected: spamcheck.Response{Name: "images", Spam: false, Details: "text or no images"},
		},
		{
			name: "images without text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{Images: 1}},
			expected: spamcheck.Response{Name: "images", Spam: true, Details: "image without text"},
		},
		{
			name: "multiple images without text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{Images: 3}},
			expected: spamcheck.Response{Name: "images", Spam: true, Details: "image without text"},
		},
		{
			name: "image with short text below threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "@Angelina_crypto717", Meta: spamcheck.MetaData{Images: 1}},
			expected: spamcheck.Response{Name: "images", Spam: true, Details: "image with short text (19 chars)"},
		},
		{
			name: "image with text exactly at threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "This is exactly fifty characters long, I promise!!", Meta: spamcheck.MetaData{Images: 1}},
			expected: spamcheck.Response{Name: "images", Spam: false, Details: "text or no images"},
		},
		{
			name: "image with text above threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "This is a longer message that exceeds the minimum text length threshold", Meta: spamcheck.MetaData{Images: 1}},
			expected: spamcheck.Response{Name: "images", Spam: false, Details: "text or no images"},
		},
		{
			name: "no images with short text, minTextLen=50", minTextLen: 50,
			req:      spamcheck.Request{Msg: "short", Meta: spamcheck.MetaData{Images: 0}},
			expected: spamcheck.Response{Name: "images", Spam: false, Details: "text or no images"},
		},
		{
			name: "image with cyrillic short text", minTextLen: 50,
			req:      spamcheck.Request{Msg: "Менеджер - @test123", Meta: spamcheck.MetaData{Images: 1}},
			expected: spamcheck.Response{Name: "images", Spam: true, Details: "image with short text (19 chars)"},
		},
		{
			name: "image with empty text, minTextLen=50", minTextLen: 50,
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{Images: 1}},
			expected: spamcheck.Response{Name: "images", Spam: true, Details: "image without text"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := ImagesCheck(tt.minTextLen)
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestVideosCheck(t *testing.T) {
	tests := []struct {
		name       string
		minTextLen int
		req        spamcheck.Request
		expected   spamcheck.Response
	}{
		{
			name: "no video and text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "This is a message with text.", Meta: spamcheck.MetaData{HasVideo: false}},
			expected: spamcheck.Response{Name: "videos", Spam: false, Details: "text or no video"},
		},
		{
			name: "video with long text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "This is a message with text and a video.", Meta: spamcheck.MetaData{HasVideo: true}},
			expected: spamcheck.Response{Name: "videos", Spam: false, Details: "text or no video"},
		},
		{
			name: "video without text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{HasVideo: true}},
			expected: spamcheck.Response{Name: "videos", Spam: true, Details: "video without text"},
		},
		{
			name: "video with short text below threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "@spam_channel", Meta: spamcheck.MetaData{HasVideo: true}},
			expected: spamcheck.Response{Name: "videos", Spam: true, Details: "video with short text (13 chars)"},
		},
		{
			name: "video with text at threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "This is exactly fifty characters long, I promise!!", Meta: spamcheck.MetaData{HasVideo: true}},
			expected: spamcheck.Response{Name: "videos", Spam: false, Details: "text or no video"},
		},
		{
			name: "video with text above threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "This is a longer message that exceeds the minimum text length threshold", Meta: spamcheck.MetaData{HasVideo: true}},
			expected: spamcheck.Response{Name: "videos", Spam: false, Details: "text or no video"},
		},
		{
			name: "no video with short text, minTextLen=50", minTextLen: 50,
			req:      spamcheck.Request{Msg: "short", Meta: spamcheck.MetaData{HasVideo: false}},
			expected: spamcheck.Response{Name: "videos", Spam: false, Details: "text or no video"},
		},
		{
			name: "video with empty text, minTextLen=50", minTextLen: 50,
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{HasVideo: true}},
			expected: spamcheck.Response{Name: "videos", Spam: true, Details: "video without text"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := VideosCheck(tt.minTextLen)
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestMetaChecks_ReplyText(t *testing.T) {
	const long = "a parent message of more than twenty characters"
	image, video, audio := spamcheck.MetaData{Images: 1}, spamcheck.MetaData{HasVideo: true}, spamcheck.MetaData{HasAudio: true}
	mention := spamcheck.MetaData{Mentions: 1}
	tests := []struct {
		name  string
		check MetaCheck
		req   spamcheck.Request
		spam  bool
	}{
		{"image, long parent", ImagesCheck(20), spamcheck.Request{ReplyText: long, Meta: image}, false},
		{"image, short parent", ImagesCheck(20), spamcheck.Request{ReplyText: "short", Meta: image}, true},
		{"image, any parent, no min length", ImagesCheck(0), spamcheck.Request{ReplyText: "short", Meta: image}, false},
		{"video, long parent", VideosCheck(20), spamcheck.Request{Msg: "look", ReplyText: long, Meta: video}, false},
		{"video, short parent", VideosCheck(20), spamcheck.Request{ReplyText: "short", Meta: video}, true},
		{"audio, long parent", AudioCheck(20), spamcheck.Request{ReplyText: long, Meta: audio}, false},
		{"audio, short parent", AudioCheck(20), spamcheck.Request{ReplyText: "short", Meta: audio}, true},
		{"link, parent with words", LinkOnlyCheck(), spamcheck.Request{Msg: "https://a.com", ReplyText: "where?"}, false},
		{"link, parent is a link", LinkOnlyCheck(), spamcheck.Request{Msg: "https://a.com", ReplyText: "https://b.com"}, true},
		{"no text, parent is a link", LinkOnlyCheck(), spamcheck.Request{ReplyText: "https://b.com"}, false},
		{"links in the parent only", LinksCheck(0), spamcheck.Request{Msg: "ok", ReplyText: "https://b.com"}, false},
		{"mention, parent with words", MentionOnlyCheck(), spamcheck.Request{Msg: "@a", ReplyText: "who?", Meta: mention}, false},
		{"mention, parent is a mention", MentionOnlyCheck(), spamcheck.Request{Msg: "@a", ReplyText: "@b", Meta: mention}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.spam, tt.check(tt.req).Spam)
		})
	}
}

func TestForwardedCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		expected spamcheck.Response
	}{
		{
			name: "message is forwarded",
			req: spamcheck.Request{
				Meta: spamcheck.MetaData{
					HasForward: true,
				},
			},
			expected: spamcheck.Response{
				Name:    "forward",
				Spam:    true,
				Details: "forwarded message",
			},
		},
		{
			name: "message is not forwarded",
			req: spamcheck.Request{
				Meta: spamcheck.MetaData{
					HasForward: false,
				},
			},
			expected: spamcheck.Response{
				Name:    "forward",
				Spam:    false,
				Details: "not a forwarded message",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := ForwardedCheck()
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestExternalReplyCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		expected spamcheck.Response
	}{
		{
			name:     "message is an external reply",
			req:      spamcheck.Request{Meta: spamcheck.MetaData{HasExternalReply: true}},
			expected: spamcheck.Response{Name: "external-reply", Spam: true, Details: "external reply"},
		},
		{
			name:     "message is not an external reply",
			req:      spamcheck.Request{Meta: spamcheck.MetaData{HasExternalReply: false}},
			expected: spamcheck.Response{Name: "external-reply", Spam: false, Details: "not an external reply"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := ExternalReplyCheck()
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestAudioCheck(t *testing.T) {
	tests := []struct {
		name       string
		minTextLen int
		req        spamcheck.Request
		expected   spamcheck.Response
	}{
		{
			name: "no audio and text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "This is a message with text.", Meta: spamcheck.MetaData{HasAudio: false}},
			expected: spamcheck.Response{Name: "audio", Spam: false, Details: "text or no audio"},
		},
		{
			name: "audio with long text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "This is a message with text and an audio.", Meta: spamcheck.MetaData{HasAudio: true}},
			expected: spamcheck.Response{Name: "audio", Spam: false, Details: "text or no audio"},
		},
		{
			name: "audio without text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{HasAudio: true}},
			expected: spamcheck.Response{Name: "audio", Spam: true, Details: "audio without text"},
		},
		{
			name: "audio with short text below threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "@spam_channel", Meta: spamcheck.MetaData{HasAudio: true}},
			expected: spamcheck.Response{Name: "audio", Spam: true, Details: "audio with short text (13 chars)"},
		},
		{
			name: "audio with text at threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "This is exactly fifty characters long, I promise!!", Meta: spamcheck.MetaData{HasAudio: true}},
			expected: spamcheck.Response{Name: "audio", Spam: false, Details: "text or no audio"},
		},
		{
			name: "audio with text above threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "This is a longer message that exceeds the minimum text length threshold", Meta: spamcheck.MetaData{HasAudio: true}},
			expected: spamcheck.Response{Name: "audio", Spam: false, Details: "text or no audio"},
		},
		{
			name: "no audio with short text, minTextLen=50", minTextLen: 50,
			req:      spamcheck.Request{Msg: "short", Meta: spamcheck.MetaData{HasAudio: false}},
			expected: spamcheck.Response{Name: "audio", Spam: false, Details: "text or no audio"},
		},
		{
			name: "audio with empty text, minTextLen=50", minTextLen: 50,
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{HasAudio: true}},
			expected: spamcheck.Response{Name: "audio", Spam: true, Details: "audio without text"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := AudioCheck(tt.minTextLen)
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestDocumentsCheck(t *testing.T) {
	tests := []struct {
		name       string
		minTextLen int
		req        spamcheck.Request
		expected   spamcheck.Response
	}{
		{
			name: "no document and text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "This is a message with text.", Meta: spamcheck.MetaData{HasDocument: false}},
			expected: spamcheck.Response{Name: "documents", Spam: false, Details: "text or no document"},
		},
		{
			name: "document with long text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "This is a message with text and a document.", Meta: spamcheck.MetaData{HasDocument: true}},
			expected: spamcheck.Response{Name: "documents", Spam: false, Details: "text or no document"},
		},
		{
			name: "document with empty text, minTextLen=0", minTextLen: 0,
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{HasDocument: true}},
			expected: spamcheck.Response{Name: "documents", Spam: true, Details: "document without text"},
		},
		{
			name: "document with short text below threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "@spam_channel", Meta: spamcheck.MetaData{HasDocument: true}},
			expected: spamcheck.Response{Name: "documents", Spam: true, Details: "document with short text (13 chars)"},
		},
		{
			name: "document with text at threshold", minTextLen: 50,
			req:      spamcheck.Request{Msg: "This is exactly fifty characters long, I promise!!", Meta: spamcheck.MetaData{HasDocument: true}},
			expected: spamcheck.Response{Name: "documents", Spam: false, Details: "text or no document"},
		},
		{
			name: "no document with short text, minTextLen=50", minTextLen: 50,
			req:      spamcheck.Request{Msg: "short", Meta: spamcheck.MetaData{HasDocument: false}},
			expected: spamcheck.Response{Name: "documents", Spam: false, Details: "text or no document"},
		},
		{
			name: "multibyte text counted in runes, not bytes", minTextLen: 10,
			req:      spamcheck.Request{Msg: "Привет!", Meta: spamcheck.MetaData{HasDocument: true}},
			expected: spamcheck.Response{Name: "documents", Spam: true, Details: "document with short text (7 chars)"},
		},
		{
			name: "forwarded document with short caption is spam", minTextLen: 50,
			req: spamcheck.Request{
				Msg:  "See attached",
				Meta: spamcheck.MetaData{HasDocument: true, HasForward: true},
			},
			expected: spamcheck.Response{Name: "documents", Spam: true, Details: "document with short text (12 chars)"},
		},
		{
			name: "forwarded document with long caption is ham", minTextLen: 50,
			req: spamcheck.Request{
				Msg:  "This caption is well over fifty characters long, no doubt about it at all.",
				Meta: spamcheck.MetaData{HasDocument: true, HasForward: true},
			},
			expected: spamcheck.Response{Name: "documents", Spam: false, Details: "text or no document"},
		},
		{
			name: "caption-less document replying to a long message is spam", minTextLen: 50,
			req: spamcheck.Request{
				Msg:   "\n" + "This parent message is well over fifty characters long, for sure.",
				Quote: "This parent message is well over fifty characters long, for sure.",
				Meta:  spamcheck.MetaData{HasDocument: true},
			},
			expected: spamcheck.Response{Name: "documents", Spam: true, Details: "document without text"},
		},
		{
			name: "short caption plus long quote is spam", minTextLen: 50,
			req: spamcheck.Request{
				Msg:   "See attached\n" + "This parent message is well over fifty characters long, for sure.",
				Quote: "This parent message is well over fifty characters long, for sure.",
				Meta:  spamcheck.MetaData{HasDocument: true},
			},
			expected: spamcheck.Response{Name: "documents", Spam: true, Details: "document with short text (12 chars)"},
		},
		{
			name: "long caption with a quote is ham", minTextLen: 50,
			req: spamcheck.Request{
				Msg:   "This caption is well over fifty characters long, no doubt about it at all.\nparent",
				Quote: "parent",
				Meta:  spamcheck.MetaData{HasDocument: true},
			},
			expected: spamcheck.Response{Name: "documents", Spam: false, Details: "text or no document"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := DocumentsCheck(tt.minTextLen)
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestContactCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		expected spamcheck.Response
	}{
		{
			name:     "no contact and text",
			req:      spamcheck.Request{Msg: "This is a message with text.", Meta: spamcheck.MetaData{HasContact: false}},
			expected: spamcheck.Response{Name: "contact", Spam: false, Details: "no contact without text"},
		},
		{
			name:     "contact with text",
			req:      spamcheck.Request{Msg: "This is a message with text and a contact.", Meta: spamcheck.MetaData{HasContact: true}},
			expected: spamcheck.Response{Name: "contact", Spam: false, Details: "no contact without text"},
		},
		{
			name:     "contact without text",
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{HasContact: true}},
			expected: spamcheck.Response{Name: "contact", Spam: true, Details: "contact without text"},
		},
		{
			name: "contact without own text, quoted parent appended",
			req: spamcheck.Request{
				Msg:   "\nlong enough parent message written by someone else",
				Quote: "long enough parent message written by someone else",
				Meta:  spamcheck.MetaData{HasContact: true},
			},
			expected: spamcheck.Response{Name: "contact", Spam: true, Details: "contact without text"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := ContactCheck()
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestStickerCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		expected spamcheck.Response
	}{
		{
			name:     "text message without sticker",
			req:      spamcheck.Request{Msg: "This is a message with text.", Meta: spamcheck.MetaData{HasSticker: false}},
			expected: spamcheck.Response{Name: "sticker", Spam: false, Details: "no sticker"},
		},
		{
			name:     "sticker",
			req:      spamcheck.Request{Msg: "", Meta: spamcheck.MetaData{HasSticker: true}},
			expected: spamcheck.Response{Name: "sticker", Spam: true, Details: "sticker message"},
		},
		{
			name: "sticker replying to a long message",
			req: spamcheck.Request{
				Msg:   "\nlong enough parent message written by someone else",
				Quote: "long enough parent message written by someone else",
				Meta:  spamcheck.MetaData{HasSticker: true},
			},
			expected: spamcheck.Response{Name: "sticker", Spam: true, Details: "sticker message"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, StickerCheck()(tt.req))
		})
	}
}

func TestKeyboardCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		expected spamcheck.Response
	}{
		{
			name: "No keyboard",
			req: spamcheck.Request{
				Msg: "This is a message with text.",
				Meta: spamcheck.MetaData{
					HasKeyboard: false,
				},
			},
			expected: spamcheck.Response{Name: "keyboard", Spam: false, Details: "no keyboard"},
		},
		{
			name: "Message with keyboard",
			req: spamcheck.Request{
				Msg: "This is a message with text and buttons.",
				Meta: spamcheck.MetaData{
					HasKeyboard: true,
				},
			},
			expected: spamcheck.Response{
				Name:    "keyboard",
				Spam:    true,
				Details: "message with keyboard",
			},
		},
		{
			name: "Empty message with keyboard",
			req: spamcheck.Request{
				Msg: "",
				Meta: spamcheck.MetaData{
					HasKeyboard: true,
				},
			},
			expected: spamcheck.Response{
				Name:    "keyboard",
				Spam:    true,
				Details: "message with keyboard",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := KeyboardCheck()
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestMentionsCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		limit    int
		expected spamcheck.Response
	}{
		{
			name: "No mentions",
			req: spamcheck.Request{
				Msg: "This is a message without mentions.",
				Meta: spamcheck.MetaData{
					Mentions: 0,
				},
			},
			limit:    5,
			expected: spamcheck.Response{Name: "mentions", Spam: false, Details: "mentions 0/5"},
		},
		{
			name: "Below limit",
			req: spamcheck.Request{
				Msg: "This message mentions @user1 and @user2.",
				Meta: spamcheck.MetaData{
					Mentions: 2,
				},
			},
			limit:    5,
			expected: spamcheck.Response{Name: "mentions", Spam: false, Details: "mentions 2/5"},
		},
		{
			name: "At limit",
			req: spamcheck.Request{
				Msg: "This message mentions five users: @user1 @user2 @user3 @user4 @user5",
				Meta: spamcheck.MetaData{
					Mentions: 5,
				},
			},
			limit:    5,
			expected: spamcheck.Response{Name: "mentions", Spam: false, Details: "mentions 5/5"},
		},
		{
			name: "Above limit",
			req: spamcheck.Request{
				Msg: "Message with too many mentions: @user1 @user2 @user3 @user4 @user5 @user6",
				Meta: spamcheck.MetaData{
					Mentions: 6,
				},
			},
			limit: 5,
			expected: spamcheck.Response{
				Name:    "mentions",
				Spam:    true,
				Details: "too many mentions 6/5",
			},
		},
		{
			name: "Disabled check",
			req: spamcheck.Request{
				Msg: "Message with many mentions: @user1 @user2 @user3 @user4 @user5 @user6",
				Meta: spamcheck.MetaData{
					Mentions: 6,
				},
			},
			limit:    -1,
			expected: spamcheck.Response{Name: "mentions", Spam: false, Details: "check disabled"},
		},
		{
			name: "Zero limit, no mentions",
			req: spamcheck.Request{
				Msg: "Message with no mentions",
				Meta: spamcheck.MetaData{
					Mentions: 0,
				},
			},
			limit:    0,
			expected: spamcheck.Response{Name: "mentions", Spam: false, Details: "mentions 0/0"},
		},
		{
			name: "Zero limit, with mentions",
			req: spamcheck.Request{
				Msg: "Message with mentions: @user1",
				Meta: spamcheck.MetaData{
					Mentions: 1,
				},
			},
			limit: 0,
			expected: spamcheck.Response{
				Name:    "mentions",
				Spam:    true,
				Details: "too many mentions 1/0",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := MentionsCheck(tt.limit)
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestUsernameSymbolsCheck(t *testing.T) {
	tests := []struct {
		name              string
		req               spamcheck.Request
		prohibitedSymbols string
		expected          spamcheck.Response
	}{
		{
			name: "No username",
			req: spamcheck.Request{
				UserName: "",
			},
			prohibitedSymbols: "@",
			expected: spamcheck.Response{
				Name:    "username-symbols",
				Spam:    false,
				Details: "no username",
			},
		},
		{
			name: "Disabled check",
			req: spamcheck.Request{
				UserName: "user@name",
			},
			prohibitedSymbols: "",
			expected: spamcheck.Response{
				Name:    "username-symbols",
				Spam:    false,
				Details: "check disabled",
			},
		},
		{
			name: "Username contains prohibited symbol",
			req: spamcheck.Request{
				UserName: "user@name",
			},
			prohibitedSymbols: "@",
			expected: spamcheck.Response{
				Name:    "username-symbols",
				Spam:    true,
				Details: "username contains prohibited symbol '@'",
			},
		},
		{
			name: "Username contains one of multiple prohibited symbols",
			req: spamcheck.Request{
				UserName: "user#name",
			},
			prohibitedSymbols: "@#$",
			expected: spamcheck.Response{
				Name:    "username-symbols",
				Spam:    true,
				Details: "username contains prohibited symbol '#'",
			},
		},
		{
			name: "Username does not contain prohibited symbols",
			req: spamcheck.Request{
				UserName: "username",
			},
			prohibitedSymbols: "@#$",
			expected: spamcheck.Response{
				Name:    "username-symbols",
				Spam:    false,
				Details: "no prohibited symbols in username",
			},
		},
		{
			name: "Username with special characters but not prohibited",
			req: spamcheck.Request{
				UserName: "user-name_123",
			},
			prohibitedSymbols: "@#$",
			expected: spamcheck.Response{
				Name:    "username-symbols",
				Spam:    false,
				Details: "no prohibited symbols in username",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := UsernameSymbolsCheck(tt.prohibitedSymbols)
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}

func TestGiveawayCheck(t *testing.T) {
	tests := []struct {
		name     string
		req      spamcheck.Request
		expected spamcheck.Response
	}{
		{
			name:     "no giveaway",
			req:      spamcheck.Request{Meta: spamcheck.MetaData{HasGiveaway: false}},
			expected: spamcheck.Response{Name: "giveaway", Spam: false, Details: "no giveaway"},
		},
		{
			name:     "giveaway",
			req:      spamcheck.Request{Meta: spamcheck.MetaData{HasGiveaway: true}},
			expected: spamcheck.Response{Name: "giveaway", Spam: true, Details: "giveaway message"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			check := GiveawayCheck()
			assert.Equal(t, tt.expected, check(tt.req))
		})
	}
}
