package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	tbapi "github.com/OvyFlash/telegram-bot-api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/tg-spam/app/bot"
	"github.com/umputun/tg-spam/app/events/mocks"
)

func TestSpamLoggerFunc_Save(t *testing.T) {
	// create a test message and response
	msg := &bot.Message{
		ID:     123,
		ChatID: 456,
		Text:   "test message",
		From: bot.User{
			ID:          789,
			Username:    "testuser",
			DisplayName: "Test User",
		},
	}

	response := &bot.Response{
		Text:        "test response",
		Send:        true,
		BanInterval: time.Minute,
		User: bot.User{
			ID:          789,
			Username:    "testuser",
			DisplayName: "Test User",
		},
	}

	// create a counter to check if the function was called
	counter := 0

	// create a SpamLoggerFunc that increments the counter
	loggerFunc := SpamLoggerFunc(func(m *bot.Message, r *bot.Response) {
		counter++
		assert.Equal(t, msg, m)
		assert.Equal(t, response, r)
	})

	// call the Save method
	loggerFunc.Save(msg, response)

	// check that the function was called once
	assert.Equal(t, 1, counter)
}

func TestEvents_escapeMarkDownV1Text(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "Test with all markdown symbols",
			input:    "_*`[",
			expected: "\\_\\*\\`\\[",
		},
		{
			name:     "Test with no markdown symbols",
			input:    "Hello World",
			expected: "Hello World",
		},
		{
			name:     "Test with mixed content",
			input:    "Hello_World*`[",
			expected: "Hello\\_World\\*\\`\\[",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := escapeMarkDownV1Text(tt.input)
			if result != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, result)
			}
		})
	}
}

func TestEvents_truncateString(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		maxRunes int
		suffix   string
		expected string
	}{
		{
			name:     "short string not truncated",
			input:    "hello",
			maxRunes: 10,
			suffix:   "...",
			expected: "hello",
		},
		{
			name:     "exact length not truncated",
			input:    "hello",
			maxRunes: 5,
			suffix:   "...",
			expected: "hello",
		},
		{
			name:     "long ASCII string truncated",
			input:    "hello world this is a test",
			maxRunes: 10,
			suffix:   "...",
			expected: "hello worl...",
		},
		{
			name:     "emoji truncation",
			input:    "😀😁😂😃😄😅😆😇😈😉",
			maxRunes: 5,
			suffix:   "...",
			expected: "😀😁😂😃😄...",
		},
		{
			name:     "cyrillic truncation",
			input:    "Привет мир это тест",
			maxRunes: 10,
			suffix:   "...",
			expected: "Привет мир...",
		},
		{
			name:     "mixed multibyte truncation",
			input:    "Hello мир 😀 test",
			maxRunes: 10,
			suffix:   "...",
			expected: "Hello мир ...",
		},
		{
			name:     "arabic truncation",
			input:    "مرحبا بك في العالم",
			maxRunes: 8,
			suffix:   "...",
			expected: "مرحبا بك...",
		},
		{
			name:     "empty suffix",
			input:    "hello world",
			maxRunes: 5,
			suffix:   "",
			expected: "hello",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := truncateString(tt.input, tt.maxRunes, tt.suffix)
			if result != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, result)
			}
			// verify result is valid UTF-8
			if !utf8.ValidString(result) {
				t.Errorf("result is not valid UTF-8: %q", result)
			}
		})
	}
}

func TestEvents_send(t *testing.T) {
	parseError := &tbapi.Error{Code: http.StatusBadRequest, Message: "Bad Request: can't parse entities: unclosed entity"}
	mockAPI := &mocks.TbAPIMock{
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			if mc, ok := c.(tbapi.MessageConfig); ok {
				if mc.Text == "badmd" && mc.ParseMode == "Markdown" {
					return tbapi.Message{}, parseError
				}
			}
			return tbapi.Message{}, nil
		},
	}

	t.Run("send with markdown passed", func(t *testing.T) {
		mockAPI.ResetCalls()
		err := send(tbapi.NewMessage(123, "test"), mockAPI)
		require.NoError(t, err)
		assert.Len(t, mockAPI.SendCalls(), 1)
		assert.Equal(t, int64(123), mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ChatID)
		assert.Equal(t, "test", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
		assert.Equal(t, "Markdown", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ParseMode)
	})

	t.Run("send with markdown failed", func(t *testing.T) {
		mockAPI.ResetCalls()
		err := send(tbapi.NewMessage(123, "badmd"), mockAPI)
		require.NoError(t, err)

		assert.Len(t, mockAPI.SendCalls(), 2)

		assert.Equal(t, int64(123), mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ChatID)
		assert.Equal(t, "badmd", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
		assert.Equal(t, "Markdown", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ParseMode)

		assert.Equal(t, int64(123), mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).ChatID)
		assert.Equal(t, "badmd", mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).Text)
		assert.Empty(t, mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).ParseMode)
	})

	t.Run("send to migrated group names the new chat id", func(t *testing.T) {
		migratedAPI := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{}, &tbapi.Error{Code: 400, Message: "Bad Request: group chat was upgraded to a supergroup chat",
				MigrateToChatID: -1001432162429}
		}}
		for _, msg := range []tbapi.Chattable{tbapi.NewMessage(-403767890, "test"),
			tbapi.NewEditMessageText(-403767890, 1, "banned [user](tg://user?id=42)")} {
			err := send(msg, migratedAPI)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "group chat was upgraded to a supergroup chat, new chat id is -1001432162429")
		}
		assert.Len(t, migratedAPI.SendCalls(), 2)
	})

	t.Run("edit falls back to plain text after both formats are rejected", func(t *testing.T) {
		var modes []string
		api := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			mode := c.(tbapi.EditMessageTextConfig).ParseMode
			modes = append(modes, mode)
			if mode != "" {
				return tbapi.Message{}, parseError
			}
			return tbapi.Message{}, nil
		}}
		require.NoError(t, send(tbapi.NewEditMessageText(123, 1, "banned [user](tg://user?id=42)"), api))
		assert.Equal(t, []string{tbapi.ModeMarkdown, tbapi.ModeHTML, ""}, modes)
	})

	t.Run("edit returns a timeout from the HTML fallback", func(t *testing.T) {
		var modes []string
		api := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			mode := c.(tbapi.EditMessageTextConfig).ParseMode
			modes = append(modes, mode)
			if mode == tbapi.ModeMarkdown {
				return tbapi.Message{}, parseError
			}
			return tbapi.Message{}, context.DeadlineExceeded
		}}
		require.ErrorIs(t, send(tbapi.NewEditMessageText(123, 1, "banned [user](tg://user?id=42)"), api), context.DeadlineExceeded)
		assert.Equal(t, []string{tbapi.ModeMarkdown, tbapi.ModeHTML}, modes)
	})
}

func TestEvents_SendMessageTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sends atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("POST /botTEST/getMe", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"test"}}`)
		})
		mux.HandleFunc("POST /botTEST/sendMessage", func(w http.ResponseWriter, r *http.Request) {
			if sends.Add(1) == 1 {
				assert.Equal(t, tbapi.ModeMarkdown, r.FormValue("parse_mode"))
				time.Sleep(3 * time.Second)
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
		})
		server := httptest.NewTestServer(t, mux)
		client := server.Client()
		client.Timeout = 2 * time.Second
		api, err := tbapi.NewBotAPIWithOptions("TEST", tbapi.WithAPIEndpoint(server.URL+"/bot%s/%s"), tbapi.WithHTTPClient(client))
		require.NoError(t, err)

		err = send(tbapi.NewMessage(123, "*test*"), api)
		assert.EqualValues(t, 1, sends.Load())
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestEvents_sendEntities(t *testing.T) {
	ents := []tbapi.MessageEntity{{Type: "pre", Offset: 0, Length: 4}}

	t.Run("message sent with entities and no parse mode", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{MessageID: 77}, nil
		}}
		msg := tbapi.NewMessage(123, "spam")
		msg.ParseMode = tbapi.ModeMarkdown
		msg.Entities = ents
		resp, err := sendEntities(msg, mockAPI)
		require.NoError(t, err)
		assert.Equal(t, 77, resp.MessageID)
		require.Len(t, mockAPI.SendCalls(), 1)
		sent := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, "spam", sent.Text)
		assert.Empty(t, sent.ParseMode)
		assert.Equal(t, ents, sent.Entities)
		assert.True(t, sent.LinkPreviewOptions.IsDisabled)
	})

	t.Run("edit sent with entities and no parse mode", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{MessageID: 5}, nil
		}}
		edit := tbapi.NewEditMessageText(123, 5, "spam")
		edit.ParseMode = tbapi.ModeMarkdown
		edit.Entities = ents
		resp, err := sendEntities(edit, mockAPI)
		require.NoError(t, err)
		assert.Equal(t, 5, resp.MessageID)
		require.Len(t, mockAPI.SendCalls(), 1)
		sent := mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig)
		assert.Empty(t, sent.ParseMode)
		assert.Equal(t, ents, sent.Entities)
		assert.True(t, sent.LinkPreviewOptions.IsDisabled)
	})

	t.Run("error returned without a plain text retry", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{}, errors.New("bad entities")
		}}
		_, err := sendEntities(tbapi.NewMessage(123, "spam"), mockAPI)
		require.EqualError(t, err, "bad entities")
		assert.Len(t, mockAPI.SendCalls(), 1)
	})

	t.Run("error for a migrated group names the new chat id", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{}, &tbapi.Error{Code: 400, Message: "Bad Request: group chat was upgraded to a supergroup chat",
				MigrateToChatID: -1001432162429}
		}}
		_, err := sendEntities(tbapi.NewMessage(-403767890, "spam"), mockAPI)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "new chat id is -1001432162429")
		assert.Len(t, mockAPI.SendCalls(), 1)
	})
}

func TestEvents_withMigrationHint(t *testing.T) {
	var migrated error = &tbapi.Error{Code: 400, Message: "Bad Request: group chat was upgraded to a supergroup chat",
		MigrateToChatID: -1001432162429}
	other := &tbapi.Error{Code: 400, Message: "Bad Request: chat not found"}
	plain := errors.New("dial tcp: i/o timeout")
	tests := []struct {
		name    string
		err     error
		want    string
		newChat int64
	}{
		{name: "migrated group", err: migrated, newChat: -1001432162429,
			want: "Bad Request: group chat was upgraded to a supergroup chat, new chat id is -1001432162429, update the configured group id"},
		{name: "already wrapped migrated group", err: fmt.Errorf("send: %w", migrated), newChat: -1001432162429,
			want: "send: Bad Request: group chat was upgraded to a supergroup chat, new chat id is -1001432162429, update the configured group id"},
		{name: "other telegram error", err: other, want: "Bad Request: chat not found"},
		{name: "non-telegram error", err: plain, want: "dial tcp: i/o timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := withMigrationHint(tt.err)
			require.EqualError(t, got, tt.want)
			require.ErrorIs(t, got, tt.err)
			if tt.newChat == 0 {
				assert.Same(t, tt.err, got)
				return
			}
			var tgErr *tbapi.Error
			require.ErrorAs(t, got, &tgErr)
			assert.Equal(t, tt.newChat, tgErr.MigrateToChatID)
		})
	}
}

func TestTelegramListener_transformTextMessage(t *testing.T) {
	tests := []struct {
		name     string
		input    *tbapi.Message
		expected *bot.Message
	}{
		{
			name: "Basic text message",
			input: &tbapi.Message{
				Chat: tbapi.Chat{
					ID: 123456,
				},
				From: &tbapi.User{
					ID:        100000001,
					UserName:  "username",
					FirstName: "First",
					LastName:  "Last",
				},
				MessageID: 30,
				Date:      1578627415,
				Text:      "Message",
			},
			expected: &bot.Message{
				ID: 30,
				From: bot.User{
					ID:          100000001,
					Username:    "username",
					DisplayName: "First Last",
					FirstName:   "First",
					LastName:    "Last",
				},
				Sent:   time.Unix(1578627415, 0),
				Text:   "Message",
				ChatID: 123456,
			},
		},
		{
			name: "Text message with nil values",
			input: &tbapi.Message{
				Chat:      tbapi.Chat{ID: 123456},
				MessageID: 31,
				Date:      1579627415,
				Text:      "",
			},
			expected: &bot.Message{
				ID:     31,
				Sent:   time.Unix(1579627415, 0),
				Text:   "",
				ChatID: 123456,
			},
		},
		{
			name: "Text message with sender chat",
			input: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123456},
				SenderChat: &tbapi.Chat{
					ID:       654321,
					UserName: "channelname",
				},
				MessageID: 32,
				Date:      1579627416,
				Text:      "Channel Message",
			},
			expected: &bot.Message{
				ID:     32,
				Sent:   time.Unix(1579627416, 0),
				Text:   "Channel Message",
				ChatID: 123456,
				SenderChat: bot.SenderChat{
					ID:       654321,
					UserName: "channelname",
				},
			},
		},
		{
			name: "Message with forward",
			input: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123456},
				From: &tbapi.User{
					ID:        100000001,
					UserName:  "username",
					FirstName: "First",
					LastName:  "Last",
				},
				MessageID:     30,
				Date:          1578627415,
				Text:          "Forwarded message",
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Unix(1578627415, 0).Unix()},
			},
			expected: &bot.Message{
				ID: 30,
				From: bot.User{
					ID:          100000001,
					Username:    "username",
					DisplayName: "First Last",
					FirstName:   "First",
					LastName:    "Last",
				},
				Sent:        time.Unix(1578627415, 0),
				Text:        "Forwarded message",
				ChatID:      123456,
				WithForward: true,
			},
		},
		{
			name: "Message with reply",
			input: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123456},
				From: &tbapi.User{
					ID:        100000001,
					UserName:  "username",
					FirstName: "First",
					LastName:  "Last",
				},
				MessageID: 30,
				Date:      1578627415,
				Text:      "Reply to message",
				ReplyToMessage: &tbapi.Message{
					MessageID: 29,
					Date:      1578627400,
					Text:      "Original message",
					From: &tbapi.User{
						ID:        100000002,
						UserName:  "original_user",
						FirstName: "Original",
						LastName:  "User",
					},
				},
			},
			expected: &bot.Message{
				ID: 30,
				From: bot.User{
					ID:          100000001,
					Username:    "username",
					DisplayName: "First Last",
					FirstName:   "First",
					LastName:    "Last",
				},
				Sent:   time.Unix(1578627415, 0),
				Text:   "Reply to message",
				ChatID: 123456,
				ReplyTo: struct {
					From       bot.User
					Text       string `json:",omitempty"`
					Sent       time.Time
					SenderChat bot.SenderChat `json:"sender_chat,omitzero"`
				}{
					Sent: time.Unix(1578627400, 0),
					Text: "Original message",
					From: bot.User{
						ID:          100000002,
						Username:    "original_user",
						DisplayName: "Original User",
						FirstName:   "Original",
						LastName:    "User",
					},
				},
			},
		},
		{
			name: "Message with story",
			input: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123456},
				From: &tbapi.User{
					ID:        100000001,
					UserName:  "username",
					FirstName: "First",
					LastName:  "Last",
				},
				MessageID: 30,
				Date:      1578627415,
				Text:      "Message with story",
				Story:     &tbapi.Story{},
			},
			expected: &bot.Message{
				ID: 30,
				From: bot.User{
					ID:          100000001,
					Username:    "username",
					DisplayName: "First Last",
					FirstName:   "First",
					LastName:    "Last",
				},
				Sent:      time.Unix(1578627415, 0),
				Text:      "Message with story",
				ChatID:    123456,
				WithVideo: true,
			},
		},
		{
			name: "Message with audio",
			input: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123456},
				From: &tbapi.User{
					ID:        100000001,
					UserName:  "username",
					FirstName: "First",
					LastName:  "Last",
				},
				MessageID: 30,
				Date:      1578627415,
				Audio:     &tbapi.Audio{},
			},
			expected: &bot.Message{
				ID: 30,
				From: bot.User{
					ID:          100000001,
					Username:    "username",
					DisplayName: "First Last",
					FirstName:   "First",
					LastName:    "Last",
				},
				Sent:      time.Unix(1578627415, 0),
				ChatID:    123456,
				WithAudio: true,
			},
		},
		{
			name: "Message with giveaway",
			input: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123456},
				From: &tbapi.User{
					ID:        100000001,
					UserName:  "username",
					FirstName: "First",
					LastName:  "Last",
				},
				MessageID: 30,
				Date:      1578627415,
				Giveaway:  &tbapi.Giveaway{},
			},
			expected: &bot.Message{
				ID: 30,
				From: bot.User{
					ID:          100000001,
					Username:    "username",
					DisplayName: "First Last",
					FirstName:   "First",
					LastName:    "Last",
				},
				Sent:         time.Unix(1578627415, 0),
				ChatID:       123456,
				WithGiveaway: true,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, transform(tt.input))
		})
	}
}

func TestTelegramListener_transformPhoto(t *testing.T) {
	assert.Equal(t,
		&bot.Message{
			Text: "caption",
			Sent: time.Unix(1578627415, 0),
			Image: &bot.Image{
				FileID:  "AgADAgADFKwxG8r0qUiQByxwp9Gi4s1qwQ8ABAEAAwIAA3kAA5K9AgABFgQ",
				Width:   1280,
				Height:  597,
				Caption: "caption",
				Entities: &[]bot.Entity{
					{
						Type:   "bold",
						Offset: 0,
						Length: 7,
					},
				},
			},
		},
		transform(
			&tbapi.Message{
				Date: 1578627415,
				Photo: []tbapi.PhotoSize{
					{
						FileID:   "AgADAgADFKwxG8r0qUiQByxwp9Gi4s1qwQ8ABAEAAwIAA20AA5C9AgABFgQ",
						Width:    320,
						Height:   149,
						FileSize: 6262,
					},
					{
						FileID:   "AgADAgADFKwxG8r0qUiQByxwp9Gi4s1qwQ8ABAEAAwIAA3gAA5G9AgABFgQ",
						Width:    800,
						Height:   373,
						FileSize: 30240,
					},
					{
						FileID:   "AgADAgADFKwxG8r0qUiQByxwp9Gi4s1qwQ8ABAEAAwIAA3kAA5K9AgABFgQ",
						Width:    1280,
						Height:   597,
						FileSize: 55267,
					},
				},
				Caption: "caption",
				CaptionEntities: []tbapi.MessageEntity{
					{
						Type:   "bold",
						Offset: 0,
						Length: 7,
					},
				},
			},
		),
	)
}

func TestTelegramListener_transformEntities(t *testing.T) {
	tests := []struct {
		name     string
		input    *tbapi.Message
		expected *bot.Message
	}{
		{
			name: "Message with mentions and italics",
			input: &tbapi.Message{
				Date: 1578627415,
				Text: "@username тебя слишком много, отдохни...",
				Entities: []tbapi.MessageEntity{
					{
						Type:   "mention",
						Offset: 0,
						Length: 9,
					},
					{
						Type:   "italic",
						Offset: 10,
						Length: 30,
					},
				},
			},
			expected: &bot.Message{
				Sent: time.Unix(1578627415, 0),
				Text: "@username тебя слишком много, отдохни...",
				Entities: &[]bot.Entity{
					{
						Type:   "mention",
						Offset: 0,
						Length: 9,
					},
					{
						Type:   "italic",
						Offset: 10,
						Length: 30,
					},
				},
			},
		},
		{
			name: "Message with URL entity",
			input: &tbapi.Message{
				Date: 1578627416,
				Text: "Check this link",
				Entities: []tbapi.MessageEntity{
					{
						Type:   "url",
						Offset: 6,
						Length: 4,
						URL:    "https://example.com",
					},
				},
			},
			expected: &bot.Message{
				Sent: time.Unix(1578627416, 0),
				Text: "Check this link",
				Entities: &[]bot.Entity{
					{
						Type:   "url",
						Offset: 6,
						Length: 4,
						URL:    "https://example.com",
					},
				},
			},
		},
		{
			name: "Message with user entity",
			input: &tbapi.Message{
				Date: 1578627417,
				Text: "Message mentioning @user",
				Entities: []tbapi.MessageEntity{
					{
						Type:   "mention",
						Offset: 18,
						Length: 5,
						User: &tbapi.User{
							ID:        100000002,
							UserName:  "user",
							FirstName: "First",
							LastName:  "User",
							IsPremium: true,
						},
					},
				},
			},
			expected: &bot.Message{
				Sent: time.Unix(1578627417, 0),
				Text: "Message mentioning @user",
				Entities: &[]bot.Entity{
					{
						Type:   "mention",
						Offset: 18,
						Length: 5,
						User: &bot.User{
							ID:          100000002,
							Username:    "user",
							DisplayName: "First User",
							FirstName:   "First",
							LastName:    "User",
							IsPremium:   true,
						},
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, transform(tt.input))
		})
	}
}

func TestTelegramListener_transformRichMessage(t *testing.T) {
	// rich_message (bot api 10.2 "article" compose type) decodes as generic json, so each
	// case is unmarshaled from raw json to exercise the real decode->flatten path in transform
	tests := []struct {
		name     string
		rich     string // rich_message json value (object or null)
		baseText string // pre-existing msg.Text
		expected string // expected flattened message.Text
	}{
		{
			name: "paragraphs flattened in order",
			rich: `{"blocks":[{"type":"paragraph","text":"Лучший бесплатный ВПН!"},` +
				`{"type":"paragraph","text":"Обход белых списков"},` +
				`{"type":"paragraph","text":"Первые 3 дня бесплатно"},` +
				`{"type":"paragraph","text":"Стабильный доступ в интернет"}]}`,
			expected: "Лучший бесплатный ВПН!\nОбход белых списков\nПервые 3 дня бесплатно\nСтабильный доступ в интернет",
		},
		{
			name: "inline spans in one run concatenate so a split word rejoins",
			rich: `{"blocks":[{"type":"paragraph","text":[{"type":"bold","text":"ка"},` +
				`{"type":"italic","text":"зи"},"но"]}]}`,
			expected: "казино",
		},
		{
			name: "inline spans preserve spacing, url anchor kept and target dropped",
			rich: `{"blocks":[{"type":"paragraph","text":["free ",` +
				`{"type":"url","text":"vpn","url":"http://spam.example"}]}]}`,
			expected: "free vpn",
		},
		{
			name: "details block summary and body collected",
			rich: `{"blocks":[{"type":"details","summary":"more",` +
				`"blocks":[{"type":"paragraph","text":"body"}]}]}`,
			expected: "body\nmore",
		},
		{
			name:     "pull quotation credit and text in sorted-key order",
			rich:     `{"blocks":[{"type":"pull_quotation","text":"quote","credit":"author"}]}`,
			expected: "author\nquote",
		},
		{
			name:     "math expression collected",
			rich:     `{"blocks":[{"type":"mathematical_expression","expression":"E=mc^2"}]}`,
			expected: "E=mc^2",
		},
		{
			name:     "table caption collected",
			rich:     `{"blocks":[{"type":"table","caption":"totals","cells":[[{"text":"c"}]]}]}`,
			expected: "totals\nc",
		},
		{
			name: "whitespace-only span dropped, padding trimmed",
			rich: `{"blocks":[{"type":"paragraph","text":"   "},` +
				`{"type":"paragraph","text":"  free vpn  "}]}`,
			expected: "free vpn",
		},
		{
			name: "table cells collected in row order",
			rich: `{"blocks":[{"type":"table","cells":[[{"text":"test","is_header":true},{"text":"test"}],` +
				`[{"text":"test2"},{"text":"test2"}]]}]}`,
			expected: "test\ntest\ntest2\ntest2",
		},
		{
			name: "list item block text collected, marker label ignored",
			rich: `{"blocks":[{"type":"list","items":[{"label":"1.","blocks":[{"type":"paragraph","text":"first"}]},` +
				`{"label":"2.","blocks":[{"type":"paragraph","text":"second"}]}]}]}`,
			expected: "first\nsecond",
		},
		{
			name:     "custom emoji alternative text collected",
			rich:     `{"blocks":[{"type":"paragraph","text":[{"type":"custom_emoji","alternative_text":"👍","custom_emoji_id":"5"}]}]}`,
			expected: "👍",
		},
		{
			name:     "appended to existing text",
			rich:     `{"blocks":[{"type":"paragraph","text":"free vpn"}]}`,
			baseText: "hello",
			expected: "hello\nfree vpn",
		},
		{name: "empty blocks leave text unchanged", rich: `{"blocks":[]}`, baseText: "keep me", expected: "keep me"},
		{name: "no rich message leaves text unchanged", rich: `null`, baseText: "plain text", expected: "plain text"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"message_id":1,"date":1578627415,"chat":{"id":1},"from":{"id":2},"text":%q,"rich_message":%s}`,
				tt.baseText, tt.rich)
			var msg tbapi.Message
			require.NoError(t, json.Unmarshal([]byte(raw), &msg))
			assert.Equal(t, tt.expected, transform(&msg).Text)
		})
	}
}

func TestTelegramListener_transformChecklist(t *testing.T) {
	tests := []struct {
		name      string
		checklist string
		baseText  string
		caption   string
		expected  string
	}{
		{
			name: "title and tasks in order",
			checklist: `{"title":"一手假钞假币包过验钞机可找妹","tasks":[{"id":1,"text":"一手假钞假币包过验钞机"},` +
				`{"id":2,"text":"可面交 可快递"},{"id":3,"text":"https://t.me/dfg321dfgdf",` +
				`"text_entities":[{"type":"url","offset":0,"length":24}]}]}`,
			expected: "一手假钞假币包过验钞机可找妹\n一手假钞假币包过验钞机\n可面交 可快递\nhttps://t.me/dfg321dfgdf",
		},
		{name: "title only", checklist: `{"title":"free vpn","tasks":[]}`, expected: "free vpn"},
		{name: "tasks only", checklist: `{"title":"","tasks":[{"id":1,"text":"one"},{"id":2,"text":"two"}]}`, expected: "one\ntwo"},
		{name: "empty task skipped", checklist: `{"title":"t","tasks":[{"id":1,"text":""},{"id":2,"text":"two"}]}`, expected: "t\ntwo"},
		{name: "empty checklist leaves text unchanged", checklist: `{"title":"","tasks":[]}`, baseText: "keep", expected: "keep"},
		{name: "no checklist leaves text unchanged", checklist: `null`, baseText: "plain text", expected: "plain text"},
		{
			name:      "appended after text and caption",
			checklist: `{"title":"title","tasks":[{"id":1,"text":"task"}]}`,
			baseText:  "hello",
			caption:   "caption",
			expected:  "hello\ncaption\ntitle\ntask",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"message_id":1,"date":1578627415,"chat":{"id":1},"from":{"id":2},"text":%q,"caption":%q,`+
				`"checklist":%s}`, tt.baseText, tt.caption, tt.checklist)
			var msg tbapi.Message
			require.NoError(t, json.Unmarshal([]byte(raw), &msg))
			assert.Equal(t, tt.expected, transform(&msg).Text)
		})
	}
}

func TestTelegramListener_transformPoll(t *testing.T) {
	tests := []struct {
		name     string
		poll     string
		baseText string
		caption  string
		expected string
	}{
		{
			name: "question, description, options and explanation in order",
			poll: `{"id":"1","question":"q","description":"d","options":[{"text":"o1"},{"text":"o2"}],` +
				`"type":"quiz","explanation":"e"}`,
			expected: "q\nd\no1\no2\ne",
		},
		{name: "question only", poll: `{"id":"1","question":"join t.me/spam","options":[]}`, expected: "join t.me/spam"},
		{name: "options only", poll: `{"id":"1","question":"","options":[{"text":"a"},{"text":"b"}]}`, expected: "a\nb"},
		{name: "description only", poll: `{"id":"1","question":"","description":"desc","options":[]}`, expected: "desc"},
		{name: "explanation only", poll: `{"id":"1","question":"","options":[],"explanation":"expl"}`, expected: "expl"},
		{name: "empty option skipped", poll: `{"id":"1","question":"q","options":[{"text":""},{"text":"b"}]}`, expected: "q\nb"},
		{name: "empty poll leaves text unchanged", poll: `{"id":"1","question":"","options":[]}`, baseText: "keep", expected: "keep"},
		{name: "no poll leaves text unchanged", poll: `null`, baseText: "plain text", expected: "plain text"},
		{
			name:     "appended after text and caption",
			poll:     `{"id":"1","question":"q","options":[{"text":"o"}]}`,
			baseText: "hello",
			caption:  "caption",
			expected: "hello\ncaption\nq\no",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"message_id":1,"date":1578627415,"chat":{"id":1},"from":{"id":2},"text":%q,"caption":%q,`+
				`"poll":%s}`, tt.baseText, tt.caption, tt.poll)
			var msg tbapi.Message
			require.NoError(t, json.Unmarshal([]byte(raw), &msg))
			assert.Equal(t, tt.expected, transform(&msg).Text)
		})
	}
}

func TestTelegramListener_transformStructuredContentOrder(t *testing.T) {
	raw := `{"message_id":1,"date":1578627415,"chat":{"id":1},"from":{"id":2},"text":"text","caption":"caption",` +
		`"rich_message":{"blocks":[{"type":"paragraph","text":"rich"}]},` +
		`"checklist":{"title":"checklist","tasks":[]},"poll":{"id":"1","question":"poll","options":[]}}`
	var msg tbapi.Message
	require.NoError(t, json.Unmarshal([]byte(raw), &msg))
	assert.Equal(t, "text\ncaption\nrich\nchecklist\npoll", transform(&msg).Text)
}

func TestTelegramListener_transformReplyTo(t *testing.T) {
	tbl := []struct {
		name string
		in   *tbapi.Message
		out  bot.Message
	}{
		{
			name: "reply with spaces in display name",
			in: &tbapi.Message{
				MessageID: 100,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "reply message",
				From:      &tbapi.User{ID: 456, UserName: "user1"},
				ReplyToMessage: &tbapi.Message{
					Text: "original message",
					From: &tbapi.User{
						ID:        789,
						UserName:  "user2",
						FirstName: "  John  ",
						LastName:  " Doe ",
					},
				},
			},
			out: bot.Message{
				ID:     100,
				ChatID: 123,
				Text:   "reply message",
				From:   bot.User{ID: 456, Username: "user1"},
				ReplyTo: struct {
					From       bot.User
					Text       string `json:",omitempty"`
					Sent       time.Time
					SenderChat bot.SenderChat `json:"sender_chat,omitzero"`
				}{
					Text: "original message",
					From: bot.User{
						ID:          789,
						Username:    "user2",
						DisplayName: "John Doe",
						FirstName:   "John",
						LastName:    "Doe",
					},
				},
			},
		},
		{
			name: "reply with empty last name",
			in: &tbapi.Message{
				MessageID: 101,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "reply message",
				From:      &tbapi.User{ID: 456, UserName: "user1"},
				ReplyToMessage: &tbapi.Message{
					Text: "original message",
					From: &tbapi.User{
						ID:        789,
						UserName:  "user2",
						FirstName: "John",
						LastName:  "",
					},
				},
			},
			out: bot.Message{
				ID:     101,
				ChatID: 123,
				Text:   "reply message",
				From:   bot.User{ID: 456, Username: "user1"},
				ReplyTo: struct {
					From       bot.User
					Text       string `json:",omitempty"`
					Sent       time.Time
					SenderChat bot.SenderChat `json:"sender_chat,omitzero"`
				}{
					Text: "original message",
					From: bot.User{
						ID:          789,
						Username:    "user2",
						DisplayName: "John",
						FirstName:   "John",
					},
				},
			},
		},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			res := transform(tt.in)
			assert.Equal(t, tt.out.ReplyTo.From, res.ReplyTo.From)
			assert.Equal(t, tt.out.ReplyTo.Text, res.ReplyTo.Text)
		})
	}
}

func TestTelegramListener_transformQuote(t *testing.T) {
	tbl := []struct {
		name  string
		in    *tbapi.Message
		quote string
	}{
		{
			name: "message with Quote (TextQuote)",
			in: &tbapi.Message{
				MessageID: 100,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "user message",
				From:      &tbapi.User{ID: 456, UserName: "user1"},
				Quote: &tbapi.TextQuote{
					Text:     "quoted spam text",
					Position: 18,
				},
			},
			quote: "quoted spam text",
		},
		{
			name: "message without Quote",
			in: &tbapi.Message{
				MessageID: 101,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "user message",
				From:      &tbapi.User{ID: 456, UserName: "user1"},
			},
			quote: "",
		},
		{
			name: "message with empty Quote text",
			in: &tbapi.Message{
				MessageID: 102,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "user message",
				From:      &tbapi.User{ID: 456, UserName: "user1"},
				Quote:     &tbapi.TextQuote{Text: ""},
			},
			quote: "",
		},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			res := transform(tt.in)
			assert.Equal(t, tt.quote, res.Quote)
		})
	}
}

func TestTelegramListener_transformForward(t *testing.T) {
	tbl := []struct {
		name string
		in   *tbapi.Message
		out  bot.Message
	}{
		{
			name: "forward from channel with ForwardOrigin",
			in: &tbapi.Message{
				MessageID:     1,
				From:          &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:          tbapi.Chat{ID: 456},
				Text:          "text",
				ForwardOrigin: &tbapi.MessageOrigin{},
			},
			out: bot.Message{
				ID:          1,
				From:        bot.User{ID: 123, Username: "user_name"},
				ChatID:      456,
				Text:        "text",
				WithForward: true,
			},
		},
		{
			name: "real message with video and forward",
			in: &tbapi.Message{
				MessageID: 600627,
				From: &tbapi.User{
					ID:        2010123477,
					UserName:  "Zxcdaun",
					FirstName: "Yaroslav",
				},
				Chat: tbapi.Chat{
					ID:       -1001358715993,
					Type:     "supergroup",
					Title:    "radio-t chat",
					UserName: "radio_t_chat",
				},
				ForwardOrigin: &tbapi.MessageOrigin{
					Type: "channel",
					Chat: &tbapi.Chat{
						ID:       -1002160119872,
						Type:     "channel",
						Title:    "sdhjrt",
						UserName: "srdfjtj",
					},
					MessageID: 2,
				},
				Video: &tbapi.Video{
					FileID:       "BAACAgIAAx0CUPxcWQABCSozZ5_mO2Yf-5dx-_6m_kiz7-kcJ4IAAt5wAAKsCwFJz-NbffiygqI2BA",
					FileUniqueID: "AgAD3nAAAqwLAUk",
					Width:        464,
					Height:       848,
					Duration:     18,
				},
				Caption: "👁‍🗨Гᴧᴀɜ Бᴏᴦᴀ 3.0👁‍🗨\n✅ГОЛЫЕ ЖОПЫПЕР🍑\n✅СЛИВЫ ПРЕРЕПИСОКЛИС📨\n✅ИНТИМА💋 \n❗️И ЕЩЕ МНОГОЕ В ОБНОВЛЕННОМ ИНТИМ ПОИСКЕ❗️\n\n➡️t.me/glaz_Fahjhe_bot⬅️",
			},
			out: bot.Message{
				ID:          600627,
				From:        bot.User{ID: 2010123477, Username: "Zxcdaun", DisplayName: "Yaroslav", FirstName: "Yaroslav"},
				ChatID:      -1001358715993,
				Text:        "👁‍🗨Гᴧᴀɜ Бᴏᴦᴀ 3.0👁‍🗨\n✅ГОЛЫЕ ЖОПЫПЕР🍑\n✅СЛИВЫ ПРЕРЕПИСОКЛИС📨\n✅ИНТИМА💋 \n❗️И ЕЩЕ МНОГОЕ В ОБНОВЛЕННОМ ИНТИМ ПОИСКЕ❗️\n\n➡️t.me/glaz_Fahjhe_bot⬅️",
				WithVideo:   true,
				WithForward: true,
			},
		},
		{
			name: "no forward",
			in: &tbapi.Message{
				MessageID: 1,
				From:      &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:      tbapi.Chat{ID: 456},
				Text:      "text",
			},
			out: bot.Message{
				ID:          1,
				From:        bot.User{ID: 123, Username: "user_name"},
				ChatID:      456,
				Text:        "text",
				WithForward: false,
			},
		},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			res := transform(tt.in)
			assert.Equal(t, tt.out.ID, res.ID)
			assert.Equal(t, tt.out.From, res.From)
			assert.Equal(t, tt.out.ChatID, res.ChatID)
			assert.Equal(t, tt.out.Text, res.Text)
			assert.Equal(t, tt.out.WithForward, res.WithForward)
			assert.Equal(t, tt.out.WithVideo, res.WithVideo)
		})
	}
}

func TestTelegramListener_transformDocument(t *testing.T) {
	tbl := []struct {
		name string
		in   *tbapi.Message
		out  bot.Message
	}{
		{
			name: "message with document",
			in: &tbapi.Message{
				MessageID: 1,
				From:      &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:      tbapi.Chat{ID: 456},
				Document:  &tbapi.Document{FileID: "doc1"},
			},
			out: bot.Message{
				ID:           1,
				From:         bot.User{ID: 123, Username: "user_name"},
				ChatID:       456,
				WithDocument: true,
			},
		},
		{
			name: "message with animation (GIF), telegram also sets document",
			in: &tbapi.Message{
				MessageID: 2,
				From:      &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:      tbapi.Chat{ID: 456},
				Animation: &tbapi.Animation{FileID: "anim1"},
				Document:  &tbapi.Document{FileID: "anim1"},
			},
			out: bot.Message{
				ID:           2,
				From:         bot.User{ID: 123, Username: "user_name"},
				ChatID:       456,
				WithDocument: true,
			},
		},
		{
			name: "plain text message has no document",
			in: &tbapi.Message{
				MessageID: 3,
				From:      &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:      tbapi.Chat{ID: 456},
				Text:      "text",
			},
			out: bot.Message{
				ID:           3,
				From:         bot.User{ID: 123, Username: "user_name"},
				ChatID:       456,
				Text:         "text",
				WithDocument: false,
			},
		},
		{
			name: "forwarded document carries caption, forward and document flags",
			in: &tbapi.Message{
				MessageID:     4,
				From:          &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:          tbapi.Chat{ID: 456},
				Document:      &tbapi.Document{FileID: "doc2"},
				Caption:       "original caption",
				ForwardOrigin: &tbapi.MessageOrigin{Type: "channel"},
			},
			out: bot.Message{
				ID:           4,
				From:         bot.User{ID: 123, Username: "user_name"},
				ChatID:       456,
				Text:         "original caption",
				WithDocument: true,
				WithForward:  true,
			},
		},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			res := transform(tt.in)
			assert.Equal(t, tt.out.ID, res.ID)
			assert.Equal(t, tt.out.From, res.From)
			assert.Equal(t, tt.out.ChatID, res.ChatID)
			assert.Equal(t, tt.out.Text, res.Text)
			assert.Equal(t, tt.out.WithDocument, res.WithDocument)
			assert.Equal(t, tt.out.WithForward, res.WithForward)
		})
	}
}

func TestTelegramListener_transformSticker(t *testing.T) {
	tbl := []struct {
		name        string
		in          *tbapi.Message
		wantSticker bool
		wantForward bool
	}{
		{
			name: "sticker message",
			in: &tbapi.Message{MessageID: 1, From: &tbapi.User{ID: 123}, Chat: tbapi.Chat{ID: 456},
				Sticker: &tbapi.Sticker{FileID: "st1", SetName: "xcvgf45kjhg"}},
			wantSticker: true,
		},
		{
			name: "forwarded sticker",
			in: &tbapi.Message{MessageID: 2, From: &tbapi.User{ID: 123}, Chat: tbapi.Chat{ID: 456},
				Sticker: &tbapi.Sticker{FileID: "st1"}, ForwardOrigin: &tbapi.MessageOrigin{Type: "user"}},
			wantSticker: true,
			wantForward: true,
		},
		{
			name: "plain text message",
			in:   &tbapi.Message{MessageID: 3, From: &tbapi.User{ID: 123}, Chat: tbapi.Chat{ID: 456}, Text: "text"},
		},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			res := transform(tt.in)
			assert.Equal(t, tt.wantSticker, res.WithSticker)
			assert.Equal(t, tt.wantForward, res.WithForward)
			assert.Equal(t, tt.in.Text, res.Text)
		})
	}
}

func TestTelegramListener_transformExternalReply(t *testing.T) {
	tbl := []struct {
		name string
		in   *tbapi.Message
		out  bot.Message
	}{
		{
			name: "reply to a message from another chat",
			in: &tbapi.Message{
				MessageID: 1,
				From:      &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:      tbapi.Chat{ID: 456},
				Text:      "Пришло быстро!",
				Quote:     &tbapi.TextQuote{Text: "Написать менеджеру: @Beeline"},
				ExternalReply: &tbapi.ExternalReplyInfo{
					Chat:      &tbapi.Chat{ID: -1004353023986, Type: "channel", Title: "Билайн Информация", UserName: "belbvbotz"},
					MessageID: 4,
				},
			},
			out: bot.Message{
				ID:                1,
				From:              bot.User{ID: 123, Username: "user_name"},
				ChatID:            456,
				Text:              "Пришло быстро!",
				Quote:             "Написать менеджеру: @Beeline",
				WithExternalReply: true,
			},
		},
		{
			name: "reply across forum topics within the same chat is not flagged",
			in: &tbapi.Message{
				MessageID: 1,
				From:      &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:      tbapi.Chat{ID: 456},
				Text:      "text",
				ExternalReply: &tbapi.ExternalReplyInfo{
					Chat:      &tbapi.Chat{ID: 456, Type: "supergroup"},
					MessageID: 7,
				},
			},
			out: bot.Message{
				ID:                1,
				From:              bot.User{ID: 123, Username: "user_name"},
				ChatID:            456,
				Text:              "text",
				WithExternalReply: false,
			},
		},
		{
			name: "external reply with hidden origin chat is flagged",
			in: &tbapi.Message{
				MessageID:     1,
				From:          &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:          tbapi.Chat{ID: 456},
				Text:          "text",
				ExternalReply: &tbapi.ExternalReplyInfo{MessageID: 4},
			},
			out: bot.Message{
				ID:                1,
				From:              bot.User{ID: 123, Username: "user_name"},
				ChatID:            456,
				Text:              "text",
				WithExternalReply: true,
			},
		},
		{
			name: "no external reply",
			in: &tbapi.Message{
				MessageID: 1,
				From:      &tbapi.User{ID: 123, UserName: "user_name"},
				Chat:      tbapi.Chat{ID: 456},
				Text:      "text",
			},
			out: bot.Message{
				ID:                1,
				From:              bot.User{ID: 123, Username: "user_name"},
				ChatID:            456,
				Text:              "text",
				WithExternalReply: false,
			},
		},
	}

	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			res := transform(tt.in)
			assert.Equal(t, tt.out.Text, res.Text)
			assert.Equal(t, tt.out.Quote, res.Quote)
			assert.Equal(t, tt.out.WithExternalReply, res.WithExternalReply)
		})
	}
}

func Test_parseCallbackData(t *testing.T) {
	var tests = []struct {
		name       string
		data       string
		wantUserID int64
		wantMsgID  int
		wantErr    bool
	}{
		{"Valid data", "12345:678", 12345, 678, false},
		{"Data too short", "12", 0, 0, true},
		{"No colon separator", "12345678", 0, 0, true},
		{"Invalid userID", "abc:678", 0, 0, true},
		{"Invalid msgID", "12345:xyz", 0, 0, true},
		{"wrong prefix with valid data", "c12345:678", 0, 0, true},
		{"valid prefix+ with valid data", "+12345:678", 12345, 678, false},
		{"valid prefix! with valid data", "!12345:678", 12345, 678, false},
		{"valid prefix? with valid data", "?12345:678", 12345, 678, false},
		{"valid prefix R+ with valid data", "R+12345:678", 12345, 678, false},
		{"valid prefix R- with valid data", "R-12345:678", 12345, 678, false},
		{"valid prefix R? with valid data", "R?12345:678", 12345, 678, false},
		{"valid prefix R! with valid data", "R!12345:678", 12345, 678, false},
		{"valid prefix RX with valid data", "RX12345:678", 12345, 678, false},
		{"negative channel ID", "-100123456:678", -100123456, 678, false},
		{"negative channel ID with prefix", "?-100123456:678", -100123456, 678, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotUserID, gotMsgID, err := parseCallbackData(tt.data)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.wantUserID, gotUserID)
				assert.Equal(t, tt.wantMsgID, gotMsgID)
			}
		})
	}
}

func Test_channelIDFromCallback(t *testing.T) {
	tests := []struct {
		name string
		id   int64
		want int64
	}{
		{"positive user ID", 12345, 0},
		{"zero ID", 0, 0},
		{"negative channel ID", -100123456, -100123456},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, channelIDFromCallback(tt.id))
		})
	}
}

func TestRedactBotToken(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{name: "token in a request url",
			in:   `failed to ban user: Post "https://api.telegram.org/bot1234567890:AAH_fake-token-abcdefghijklmnopqrstu/banChatMember": dial tcp: i/o timeout`,
			want: `failed to ban user: Post "https://api.telegram.org/botxxxxx/banChatMember": dial tcp: i/o timeout`},
		{name: "no token", in: "Bad Request: USER_ID_INVALID", want: "Bad Request: USER_ID_INVALID"},
		{name: "time and ids are left alone", in: "banned at 12:30, user 123456:42", want: "banned at 12:30, user 123456:42"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, redactBotToken(tt.in))
		})
	}
}
