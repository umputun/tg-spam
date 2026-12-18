package events

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	tbapi "github.com/OvyFlash/telegram-bot-api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/tg-spam/app/bot"
	"github.com/umputun/tg-spam/app/events/mocks"
	"github.com/umputun/tg-spam/app/storage"
	"github.com/umputun/tg-spam/lib/spamcheck"
)

func TestAdmin_reportBan(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{}, nil
		},
	}

	adm := admin{
		tbAPI:       mockAPI,
		adminChatID: 123,
	}

	msg := &bot.Message{
		From: bot.User{
			ID: 456,
		},
		Text: "Test\n\n_message_",
	}

	t.Run("normal user name", func(t *testing.T) {
		mockAPI.ResetCalls()
		adm.ReportBan("testUser", msg)

		require.Len(t, mockAPI.SendCalls(), 1)
		sent := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(123), sent.ChatID)
		assert.Equal(t, "permanently banned testUser\n\nTest  _message_", sent.Text)
		assert.Empty(t, sent.ParseMode)
		assert.Equal(t, []tbapi.MessageEntity{
			{Type: "bold", Offset: 0, Length: 27},
			{Type: "text_link", Offset: 19, Length: 8, URL: "tg://user?id=456"},
		}, sent.Entities)
		require.NotNil(t, sent.ReplyMarkup)
		assert.Equal(t, "⛔︎ change ban", sent.ReplyMarkup.(tbapi.InlineKeyboardMarkup).InlineKeyboard[0][0].Text)
	})

	t.Run("name with md chars", func(t *testing.T) {
		mockAPI.ResetCalls()
		adm.ReportBan("test_User", msg)

		require.Len(t, mockAPI.SendCalls(), 1)
		sent := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, "permanently banned test_User\n\nTest  _message_", sent.Text)
		assert.Equal(t, []tbapi.MessageEntity{
			{Type: "bold", Offset: 0, Length: 28},
			{Type: "text_link", Offset: 19, Length: 9, URL: "tg://user?id=456"},
		}, sent.Entities)
	})

	t.Run("no links puts spam text in pre", func(t *testing.T) {
		mockAPI.ResetCalls()
		nl := admin{tbAPI: mockAPI, adminChatID: 123, noLinks: true}
		nl.ReportBan("testUser", &bot.Message{From: bot.User{ID: 456}, Text: "buy at https://phish.example\n@scam"})

		require.Len(t, mockAPI.SendCalls(), 1)
		sent := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, "permanently banned testUser\n\nbuy at https://phish.example @scam", sent.Text)
		assert.Equal(t, []tbapi.MessageEntity{
			{Type: "bold", Offset: 0, Length: 27},
			{Type: "text_link", Offset: 19, Length: 8, URL: "tg://user?id=456"},
			{Type: "pre", Offset: 29, Length: 34},
		}, sent.Entities)
	})

	t.Run("dry run header", func(t *testing.T) {
		mockAPI.ResetCalls()
		dry := admin{tbAPI: mockAPI, adminChatID: 123, dry: true}
		dry.ReportBan("testUser", msg)

		require.Len(t, mockAPI.SendCalls(), 1)
		sent := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, "would have permanently banned testUser\n\nTest  _message_", sent.Text)
		assert.Equal(t, tbapi.MessageEntity{Type: "bold", Offset: 0, Length: 38}, sent.Entities[0])
	})

	t.Run("message with quote", func(t *testing.T) {
		mockAPI.ResetCalls()
		msgWithQuote := &bot.Message{
			From:  bot.User{ID: 456},
			Text:  "Спасибо!!",
			Quote: "Бесплатный VPN для Telegram",
		}
		adm.ReportBan("spammer", msgWithQuote)

		require.Len(t, mockAPI.SendCalls(), 1)
		sentText := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text
		assert.Equal(t, "permanently banned spammer\n\nСпасибо!! Бесплатный VPN для Telegram", sentText)
	})

	t.Run("primary chat message keeps buttons", func(t *testing.T) {
		mockAPI.ResetCalls()
		prim := admin{tbAPI: mockAPI, adminChatID: 123, primChatID: 100}
		prim.ReportBan("testUser", &bot.Message{From: bot.User{ID: 456}, ChatID: 100, Text: "spam"})

		require.Len(t, mockAPI.SendCalls(), 1)
		sent := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, "permanently banned testUser\n\nspam", sent.Text)
		assert.NotNil(t, sent.ReplyMarkup)
	})

	// regression: testing-chat ban buttons unbanned and deleted messages in the primary chat
	t.Run("testing chat message has no buttons", func(t *testing.T) {
		mockAPI.ResetCalls()
		prim := admin{tbAPI: mockAPI, adminChatID: 123, primChatID: 100}
		prim.ReportBan("testUser", &bot.Message{From: bot.User{ID: 456}, ChatID: 200, Text: "spam"})

		require.Len(t, mockAPI.SendCalls(), 1)
		sent := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, "permanently banned testUser\n\nspam\n\nin testing chat 200, handle it there", sent.Text)
		assert.Nil(t, sent.ReplyMarkup)
		assert.Equal(t, []tbapi.MessageEntity{
			{Type: "bold", Offset: 0, Length: 27},
			{Type: "text_link", Offset: 19, Length: 8, URL: "tg://user?id=456"},
			{Type: "italic", Offset: 35, Length: 36},
		}, sent.Entities)
	})
}

func TestAdmin_getCleanMessage(t *testing.T) {
	a := &admin{}

	tests := []struct {
		name     string
		input    string
		expected string
		err      bool
	}{
		{
			name:     "with spam detection results",
			input:    "Line 1\n\nLine 2\nLine3\n\nspam detection results:\nLine 4",
			expected: "Line 2\nLine3",
			err:      false,
		},
		{
			name:     "without spam detection results",
			input:    "Line 1\n\nLine 2\nLine 3",
			expected: "Line 2\nLine 3",
			err:      false,
		},
		{
			name:     "without spam detection results, single line",
			input:    "Line 1\n\nLine 2",
			expected: "Line 2",
			err:      false,
		},
		{
			name:     "with spam detection results, single line",
			input:    "Line 1\n\nLine 2\n\nspam detection results:\nLine 4",
			expected: "Line 2",
			err:      false,
		},
		{
			name:     "only one line",
			input:    "Line 1",
			expected: "",
			err:      true,
		},
		{
			name:     "spam detection results immediately after header",
			input:    "Line 1\n\nspam detection results:\nLine 3",
			expected: "",
			err:      true,
		},
		{
			name:     "entity-built ban notification after info",
			input:    "permanently banned spammer\n\n[Support](https://phish.example) a_b\n\nspam detection results\n- stopword: spam, x",
			expected: "[Support](https://phish.example) a_b",
		},
		{
			name:     "reaction ban notification has no body",
			input:    "permanently banned @spammer (42) reaction spammer",
			expected: "",
			err:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := a.getCleanMessage(tt.input)
			if tt.err {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expected, result)
			}
		})
	}
}

func TestAdmin_getCleanMessage2(t *testing.T) {
	msg := `permanently banned {157419590 new_Nikita Νικήτας}

и да, этим надо заниматься каждый день по несколько часов. За месяц увидишь ощутимый результат

**spam detection results**
- stopword: ham, not found
- emoji: ham, 0/2
- similarity: ham, 0.15/0.50
- classifier: spam, probability of spam: 71.70%
- cas: ham, record not found

_unbanned by umputun in 1m5s_`

	a := &admin{}
	result, err := a.getCleanMessage(msg)
	require.NoError(t, err)
	assert.Equal(t, "и да, этим надо заниматься каждый день по несколько часов. За месяц увидишь ощутимый результат", result)
}

func TestAdmin_extractUsername(t *testing.T) {
	tests := []struct {
		name           string
		banMessage     string
		expectedResult string
		expectError    bool
	}{
		{name: "markdown format", banMessage: "**permanently banned [John_Doe](tg://user?id=123456)** some text", expectedResult: "John_Doe"},
		{name: "plain format", banMessage: "permanently banned {200312168 umputun Umputun U} some text", expectedResult: "umputun"},
		{name: "t.me channel link", banMessage: "**permanently banned [spamchannel](https://t.me/spamchannel)**\n\nspam text", expectedResult: "spamchannel"},
		{name: "plain channel with ID", banMessage: "**permanently banned mychannel (-100999888)**\n\nspam text", expectedResult: "mychannel"},
		{name: "plain channel multi-word title", banMessage: "**permanently banned Spam News Channel (-100999888)**\n\ntext", expectedResult: "Spam News Channel"},
		{name: "reaction markdown", banMessage: "**permanently banned [@spammer (42)](tg://user?id=42) reaction spammer**\n\n", expectedResult: "@spammer (42)"},
		{name: "reaction rendered", banMessage: "permanently banned @spammer (42) reaction spammer", expectedResult: "@spammer"},
		{name: "reaction rendered dry", banMessage: "[dry run] would have permanently banned @spammer (42) reaction spammer", expectedResult: "@spammer"},
		{name: "reaction rendered training", banMessage: "[training] would have permanently banned @spammer (42) reaction spammer", expectedResult: "@spammer"},
		{name: "join rendered soft-ban", banMessage: "restricted @spammer (42) on join by lua-names", expectedResult: "@spammer"},
		{name: "join rendered", banMessage: "permanently banned Green Shop (42) on join by lua-names", expectedResult: "Green Shop"},
		{name: "ban with restricted in body", banMessage: "permanently banned @spammer (42)\n\nrestricted foo (123) text",
			expectedResult: "@spammer"},
		{name: "valid format but a parsable link is in the body", banMessage: "**permanently banned {200312168 umputun Umputun U}**\n\n[John_Doe](tg://user?id=123456)", expectedResult: "umputun"},
		{name: "invalid format but a parsable link is in the body", banMessage: "permanently banned John_Doe some message text\n\n[John_Doe](tg://user?id=123456)", expectError: true},
		{name: "invalid format", banMessage: "permanently banned John_Doe some message text", expectError: true},
	}

	a := admin{}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			username, err := a.extractUsername(test.banMessage)
			if test.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, test.expectedResult, username)
			}
		})
	}
}

func TestAdmin_dryModeForwardMessage(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{}, nil
		},
	}
	adm := admin{
		tbAPI: mockAPI,
		dry:   true,
	}
	msg := &bot.Message{}

	adm.ReportBan("testUser", msg)
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text, "would have permanently banned testUser")
}

func TestAdmin_reportBanChannel(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{}, nil
		},
	}

	adm := admin{tbAPI: mockAPI, adminChatID: 123}

	t.Run("channel message uses SenderChat.ID in callback data", func(t *testing.T) {
		mockAPI.ResetCalls()
		msg := &bot.Message{
			From:       bot.User{ID: 136817688, Username: "Channel_Bot"},
			SenderChat: bot.SenderChat{ID: -100999888, UserName: "spamchannel"},
			Text:       "spam from channel",
		}
		adm.ReportBan("spamchannel", msg)

		require.Len(t, mockAPI.SendCalls(), 1)
		sentText := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text
		markup := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ReplyMarkup.(tbapi.InlineKeyboardMarkup)
		// callback data should contain channel ID (-100999888), not Channel_Bot (136817688)
		require.NotNil(t, markup.InlineKeyboard[0][0].CallbackData)
		assert.Contains(t, *markup.InlineKeyboard[0][0].CallbackData, "-100999888:")
		assert.NotContains(t, *markup.InlineKeyboard[0][0].CallbackData, "136817688")
		assert.Equal(t, "permanently banned spamchannel\n\nspam from channel", sentText)
		assert.Equal(t, []tbapi.MessageEntity{
			{Type: "bold", Offset: 0, Length: 30},
			{Type: "text_link", Offset: 19, Length: 11, URL: "https://t.me/spamchannel"},
		}, mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Entities)
	})

	t.Run("channel message without username uses plain text with ID", func(t *testing.T) {
		mockAPI.ResetCalls()
		msg := &bot.Message{
			From:       bot.User{ID: 136817688, Username: "Channel_Bot"},
			SenderChat: bot.SenderChat{ID: -100999888},
			Text:       "spam from channel",
		}
		adm.ReportBan("Some Channel", msg)

		require.Len(t, mockAPI.SendCalls(), 1)
		sentText := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text
		assert.Equal(t, "permanently banned Some Channel (-100999888)\n\nspam from channel", sentText)
		assert.Equal(t, []tbapi.MessageEntity{{Type: "bold", Offset: 0, Length: 44}},
			mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Entities)
	})

	t.Run("regular user message uses From.ID in callback data", func(t *testing.T) {
		mockAPI.ResetCalls()
		msg := &bot.Message{
			From: bot.User{ID: 456, Username: "spammer"},
			Text: "spam from user",
		}
		adm.ReportBan("spammer", msg)

		require.Len(t, mockAPI.SendCalls(), 1)
		sentText := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text
		markup := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ReplyMarkup.(tbapi.InlineKeyboardMarkup)
		require.NotNil(t, markup.InlineKeyboard[0][0].CallbackData)
		assert.Contains(t, *markup.InlineKeyboard[0][0].CallbackData, "456:")
		assert.Equal(t, "permanently banned spammer\n\nspam from user", sentText)
		assert.Equal(t, "tg://user?id=456", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Entities[1].URL)
	})
}

func TestAdmin_DirectCommands(t *testing.T) {
	// setup common mock objects and test data
	setupTest := func() (*mocks.TbAPIMock, *mocks.BotMock, *admin, func()) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				// return success API response with Ok set to true
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				// handle different types of Chattable
				switch v := c.(type) {
				case tbapi.MessageConfig:
					return tbapi.Message{Text: v.Text}, nil
				case tbapi.EditMessageTextConfig:
					return tbapi.Message{Text: v.Text}, nil
				default:
					return tbapi.Message{}, nil
				}
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error {
				return nil
			},
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{
					CheckResults: []spamcheck.Response{
						{Name: "test", Spam: true, Details: "test details"},
					},
				}
			},
			UpdateSpamFunc: func(msg string) error {
				return nil
			},
		}

		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, true
			},
			SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
				return storage.SpamData{}, true
			},
			UserNameByIDFunc: func(ctx context.Context, userID int64) string {
				return "testuser"
			},
		}

		adm := &admin{
			tbAPI:       mockAPI,
			bot:         botMock,
			primChatID:  123,
			adminChatID: 456,
			locator:     locatorMock,
			superUsers:  SuperUsers{"superuser"},
			warnMsg:     "please follow our rules",
		}

		teardown := func() {} // no teardown needed when using mocks
		return mockAPI, botMock, adm, teardown
	}

	// verify common responses from a direct report command
	verifyDirectReportResults := func(t *testing.T, mockAPI *mocks.TbAPIMock, botMock *mocks.BotMock) {
		// check that the API was called to delete messages and ban user (3 requests)
		require.GreaterOrEqual(t, len(mockAPI.RequestCalls()), 3)
		// first delete should be the original message
		assert.Equal(t, 999, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).MessageID)
		// second delete should be the admin's command message
		assert.Equal(t, 789, mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).MessageID)

		// check that the admin was notified
		require.Len(t, mockAPI.SendCalls(), 1)
		adminMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(456), adminMsg.ChatID) // should be sent to admin chat
		assert.Contains(t, adminMsg.Text, "original detection results for spammer (222)")
		assert.Contains(t, adminMsg.Text, "the user banned by")

		// check that appropriate bot methods were called
		require.Len(t, botMock.RemoveApprovedUserCalls(), 1)
		assert.Equal(t, int64(222), botMock.RemoveApprovedUserCalls()[0].ID)

		// check OnMessage was called to get spam detection results
		require.Len(t, botMock.OnMessageCalls(), 1)
		assert.Equal(t, "spam message text", botMock.OnMessageCalls()[0].Msg.Text)
		assert.Equal(t, int64(222), botMock.OnMessageCalls()[0].Msg.From.ID)
		assert.True(t, botMock.OnMessageCalls()[0].CheckOnly)
	}

	// helper function to create a test update
	createReplyUpdate := func(adminName string, adminID int64, spammerName string, spammerID int64, text string) tbapi.Update {
		return tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: adminName, ID: adminID},
				ReplyToMessage: &tbapi.Message{
					MessageID: 999,
					From:      &tbapi.User{UserName: spammerName, ID: spammerID},
					Text:      text,
				},
			},
		}
	}

	t.Run("DirectBanReport", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()

		update := createReplyUpdate("admin", 111, "spammer", 222, "spam message text")

		// test the DirectBanReport function
		err := adm.DirectBanReport(update)
		require.NoError(t, err)

		verifyDirectReportResults(t, mockAPI, botMock)

		// UpdateSpam should NOT be called for ban (only for spam)
		assert.Empty(t, botMock.UpdateSpamCalls())
	})

	t.Run("DirectSpamReport", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()

		update := createReplyUpdate("admin", 111, "spammer", 222, "spam message text")

		// test the DirectSpamReport function
		err := adm.DirectSpamReport(update)
		require.NoError(t, err)

		verifyDirectReportResults(t, mockAPI, botMock)

		// UpdateSpam should be called for DirectSpamReport
		require.Len(t, botMock.UpdateSpamCalls(), 1)
		assert.Equal(t, "spam message text", botMock.UpdateSpamCalls()[0].Msg)
	})

	t.Run("DirectSpamReport_KeepsMarkdownInTextLiteral", func(t *testing.T) {
		// regression: the reported text went into the markdown notification unescaped, so a literal link hid its url
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()

		spamText := "get [Support](https://phish.example) now_fast"
		update := createReplyUpdate("admin", 111, "spammer", 222, spamText)
		require.NoError(t, adm.DirectSpamReport(update))

		require.Len(t, mockAPI.SendCalls(), 1)
		adminMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Empty(t, adminMsg.ParseMode)
		assert.Equal(t, "original detection results for spammer (222)\n\n"+spamText+"\n\n- test: spam, test details\n\n\n"+
			`the user banned by "admin" and message deleted`, adminMsg.Text)
		for _, ent := range adminMsg.Entities {
			assert.NotEqual(t, "text_link", ent.Type)
		}

		require.Len(t, botMock.UpdateSpamCalls(), 1)
		assert.Equal(t, spamText, botMock.UpdateSpamCalls()[0].Msg)
	})

	t.Run("DirectSpamReport_NoLinks", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()
		adm.noLinks = true
		botMock.OnMessageFunc = func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{CheckResults: []spamcheck.Response{
				{Name: "stopword", Spam: true, Details: "https://phish.example"}}}
		}

		update := createReplyUpdate("admin", 111, "spammer", 222, "line one\nhttps://phish.example")
		require.NoError(t, adm.DirectSpamReport(update))

		require.Len(t, mockAPI.SendCalls(), 1)
		adminMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		header := "original detection results for spammer (222)"
		body := "line one\nhttps://phish.example"
		checks := "- stopword: spam, https://phish.example"
		outcome := `the user banned by "admin" and message deleted`
		assert.Equal(t, header+"\n\n"+body+"\n\n"+checks+"\n\n\n"+outcome, adminMsg.Text)
		assert.Equal(t, []tbapi.MessageEntity{
			{Type: "bold", Offset: 0, Length: len(header)},
			{Type: "pre", Offset: len(header) + 2, Length: len(body)},
			{Type: "pre", Offset: len(header) + 2 + len(body) + 2, Length: len(checks)},
			{Type: "bold", Offset: len(header) + 2 + len(body) + 2 + len(checks) + 3, Length: len(outcome)},
		}, adminMsg.Entities)
	})

	t.Run("DirectSpamReport_NoSpamInfo", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()
		botMock.OnMessageFunc = func(msg bot.Message, checkOnly bool) bot.Response { return bot.Response{} }

		update := createReplyUpdate("admin", 111, "spammer", 222, "spam message text")
		require.NoError(t, adm.DirectSpamReport(update))

		require.Len(t, mockAPI.SendCalls(), 1)
		adminMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Contains(t, adminMsg.Text, "\n\ncan't get spam info\n\n")
		assert.NotContains(t, adminMsg.Text, "*")
		offset := strings.Index(adminMsg.Text, "can't get spam info")
		assert.Contains(t, adminMsg.Entities, tbapi.MessageEntity{Type: "bold", Offset: offset, Length: len("can't get spam info")})
	})

	t.Run("DirectReport_DryMode", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()
		adm.dry = true // enable dry mode

		update := createReplyUpdate("admin", 111, "spammer", 222, "spam message text")

		// test the DirectSpamReport function in dry mode
		err := adm.DirectSpamReport(update)
		require.NoError(t, err)

		// check that admin was notified
		require.Len(t, mockAPI.SendCalls(), 1)
		adminMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(456), adminMsg.ChatID)
		assert.Contains(t, adminMsg.Text, "original detection results for spammer (222)")

		// in dry mode, no message deletions or bans should occur
		assert.Empty(t, mockAPI.RequestCalls())
		assert.Empty(t, botMock.UpdateSpamCalls())
	})

	t.Run("DirectWarnReport", func(t *testing.T) {
		mockAPI, _, adm, teardown := setupTest()
		defer teardown()

		// create update with non-superuser to not trigger superuser check
		update := createReplyUpdate("admin", 111, "user", 222, "inappropriate message")

		// test the DirectWarnReport function
		err := adm.DirectWarnReport(update)
		require.NoError(t, err)

		// check that the API was called to delete messages
		require.Len(t, mockAPI.RequestCalls(), 2)
		// first delete should be the original message
		assert.Equal(t, 999, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).MessageID)
		// second delete should be the admin's command message
		assert.Equal(t, 789, mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).MessageID)

		// check that warning was sent to the main chat
		require.Len(t, mockAPI.SendCalls(), 1)
		warnMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(123), warnMsg.ChatID) // should be sent to the primary chat
		assert.Contains(t, warnMsg.Text, "warning from admin")
		assert.Contains(t, warnMsg.Text, "@user please follow our rules")
	})

	t.Run("DirectSpamReport_ChannelMessage", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()

		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "Channel_Bot", ID: 136817688},
					SenderChat: &tbapi.Chat{ID: 12345, UserName: "spam_channel"},
					Text:       "spam message text",
				},
			},
		}

		err := adm.DirectSpamReport(update)
		require.NoError(t, err)

		// verify ban used BanChatSenderChatConfig with channel ID, not BanChatMemberConfig
		var foundChannelBan bool
		for _, call := range mockAPI.RequestCalls() {
			if banCfg, ok := call.C.(tbapi.BanChatSenderChatConfig); ok {
				foundChannelBan = true
				assert.Equal(t, int64(12345), banCfg.SenderChatID)
				assert.Equal(t, int64(123), banCfg.ChatID)
			}
		}
		assert.True(t, foundChannelBan, "expected BanChatSenderChatConfig for channel message")

		// verify BanChatMemberConfig was NOT used (should ban channel, not user)
		for _, call := range mockAPI.RequestCalls() {
			_, isMemberBan := call.C.(tbapi.BanChatMemberConfig)
			assert.False(t, isMemberBan, "should not use BanChatMemberConfig for channel message")
		}

		require.Len(t, botMock.UpdateSpamCalls(), 1)

		// verify admin notification contains actual channel name and ID, not Channel_Bot
		require.Len(t, mockAPI.SendCalls(), 1)
		adminMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Contains(t, adminMsg.Text, "original detection results for spam_channel (12345)")
		assert.NotContains(t, adminMsg.Text, "Channel_Bot")
		assert.NotContains(t, adminMsg.Text, "136817688")
	})

	t.Run("DirectSpamReport_AnonymousAdmin", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()

		// anonymous admin post where SenderChat.ID equals the group chat ID (123)
		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "GroupLinkedChannel", ID: 136817688},
					SenderChat: &tbapi.Chat{ID: 123, UserName: "the_group"}, // same as group chat ID
					Text:       "admin message",
				},
			},
		}

		err := adm.DirectSpamReport(update)
		require.NoError(t, err)

		// should NOT use BanChatSenderChatConfig (would ban the group from itself)
		for _, call := range mockAPI.RequestCalls() {
			_, isChannelBan := call.C.(tbapi.BanChatSenderChatConfig)
			assert.False(t, isChannelBan, "should not use BanChatSenderChatConfig for anonymous admin post")
		}

		require.Len(t, botMock.UpdateSpamCalls(), 1)
		require.Len(t, mockAPI.SendCalls(), 1)
		assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text, "ban skipped")
	})

	t.Run("DirectSpamReport_LinkedChannel", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()
		adm.linkedChannelID = -1001234567890

		// post made by the channel linked to the group, e.g. an automatic forward of a channel post
		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "Channel_Bot", ID: 136817688},
					SenderChat: &tbapi.Chat{ID: -1001234567890, UserName: "linked_channel", Type: "channel"},
					Text:       "channel post",
				},
			},
		}

		err := adm.DirectSpamReport(update)
		require.NoError(t, err)

		// only the two deletes, no ban: banning the linked channel stops it posting in its own discussion group
		require.Len(t, mockAPI.RequestCalls(), 2)
		assert.Equal(t, 999, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).MessageID)
		assert.Equal(t, 789, mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).MessageID)
		require.Len(t, botMock.UpdateSpamCalls(), 1)

		// the admin chat is told the ban was skipped, not that it happened
		require.Len(t, mockAPI.SendCalls(), 1)
		adminMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text
		assert.Contains(t, adminMsg, "ban skipped")
		assert.NotContains(t, adminMsg, "the user banned")
	})

	t.Run("DirectSpamReport_OtherChannelWithLinkedChannelSet", func(t *testing.T) {
		mockAPI, _, adm, teardown := setupTest()
		defer teardown()
		adm.linkedChannelID = -1001234567890

		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "Channel_Bot", ID: 136817688},
					SenderChat: &tbapi.Chat{ID: -1009999999999, UserName: "spam_channel", Type: "channel"},
					Text:       "spam message text",
				},
			},
		}

		err := adm.DirectSpamReport(update)
		require.NoError(t, err)

		// any other channel is still banned
		var bannedChannels []int64
		for _, call := range mockAPI.RequestCalls() {
			if banCfg, ok := call.C.(tbapi.BanChatSenderChatConfig); ok {
				bannedChannels = append(bannedChannels, banCfg.SenderChatID)
			}
		}
		assert.Equal(t, []int64{-1009999999999}, bannedChannels)
	})

	t.Run("DirectWarnReport_ChannelMessage", func(t *testing.T) {
		mockAPI, _, adm, teardown := setupTest()
		defer teardown()

		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "Channel_Bot", ID: 136817688},
					SenderChat: &tbapi.Chat{ID: -100999888, UserName: "spam_channel"},
					Text:       "inappropriate channel message",
				},
			},
		}

		err := adm.DirectWarnReport(update)
		require.NoError(t, err)

		require.Len(t, mockAPI.SendCalls(), 1)
		warnMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(123), warnMsg.ChatID)
		assert.Contains(t, warnMsg.Text, "@spam\\_channel") // escaped markdown
		assert.NotContains(t, warnMsg.Text, "@Channel\\_Bot")
		assert.Contains(t, warnMsg.Text, "please follow our rules")
	})

	t.Run("DirectWarnReport_ChannelMessage_TitleOnly", func(t *testing.T) {
		mockAPI, _, adm, teardown := setupTest()
		defer teardown()

		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "Channel_Bot", ID: 136817688},
					SenderChat: &tbapi.Chat{ID: -100999888, Title: "Spam Channel"},
					Text:       "inappropriate channel message",
				},
			},
		}

		err := adm.DirectWarnReport(update)
		require.NoError(t, err)

		require.Len(t, mockAPI.SendCalls(), 1)
		warnMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(123), warnMsg.ChatID)
		// title-only channel should not have @ prefix
		assert.Contains(t, warnMsg.Text, "Spam Channel")
		assert.NotContains(t, warnMsg.Text, "@Spam Channel")
		assert.NotContains(t, warnMsg.Text, "@Channel")
		assert.Contains(t, warnMsg.Text, "please follow our rules")
	})

	t.Run("DirectSpamReport_ChannelMessage_TitleOnly", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()

		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "Channel_Bot", ID: 136817688},
					SenderChat: &tbapi.Chat{ID: 12345, Title: "Spam Channel"},
					Text:       "spam message text",
				},
			},
		}

		err := adm.DirectSpamReport(update)
		require.NoError(t, err)

		require.Len(t, mockAPI.SendCalls(), 1)
		adminMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Contains(t, adminMsg.Text, "Spam Channel")
		assert.Contains(t, adminMsg.Text, "12345")
		assert.NotContains(t, adminMsg.Text, "Channel\\_Bot")

		require.Len(t, botMock.UpdateSpamCalls(), 1)
	})

	t.Run("DirectWarnReport_SuperUser", func(t *testing.T) {
		mockAPI, _, adm, teardown := setupTest()
		defer teardown()

		// create update with superuser to trigger superuser check
		update := createReplyUpdate("admin", 111, "superuser", 222, "inappropriate message")

		// test the DirectWarnReport function with superuser
		err := adm.DirectWarnReport(update)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "warn message is from super-user")

		// check that no API calls were made
		assert.Empty(t, mockAPI.RequestCalls())
		assert.Empty(t, mockAPI.SendCalls())
	})

	t.Run("DirectWarnReport_SuperUserByIDWithoutUsername", func(t *testing.T) {
		mockAPI, _, adm, teardown := setupTest()
		defer teardown()
		adm.superUsers = SuperUsers{"222"}

		err := adm.DirectWarnReport(createReplyUpdate("admin", 111, "", 222, "inappropriate message"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "warn message is from super-user")
		assert.Empty(t, mockAPI.RequestCalls())
		assert.Empty(t, mockAPI.SendCalls())
	})

	t.Run("DirectSpamReport_SuperUserByIDWithoutUsername", func(t *testing.T) {
		mockAPI, botMock, adm, teardown := setupTest()
		defer teardown()
		adm.superUsers = SuperUsers{"222"}

		err := adm.DirectSpamReport(createReplyUpdate("admin", 111, "", 222, "spam message text"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "banned message is from super-user")
		assert.Empty(t, mockAPI.RequestCalls())
		assert.Empty(t, mockAPI.SendCalls())
		assert.Empty(t, botMock.RemoveApprovedUserCalls())
		assert.Empty(t, botMock.UpdateSpamCalls())
	})
}

func TestAdmin_DirectWarnReport_AutoBan(t *testing.T) {
	setupTest := func() (*mocks.TbAPIMock, *mocks.WarningsMock, *admin) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				switch v := c.(type) {
				case tbapi.MessageConfig:
					return tbapi.Message{Text: v.Text}, nil
				default:
					return tbapi.Message{}, nil
				}
			},
		}
		warningsMock := &mocks.WarningsMock{
			AddFunc: func(ctx context.Context, userID int64, userName string) error { return nil },
			CountWithinFunc: func(ctx context.Context, userID int64, window time.Duration) (int, error) {
				return 1, nil
			},
		}
		adm := &admin{
			tbAPI:         mockAPI,
			primChatID:    123,
			adminChatID:   456,
			superUsers:    SuperUsers{"superuser"},
			warnMsg:       "please follow our rules",
			warnings:      warningsMock,
			warnThreshold: 2,
			warnWindow:    24 * time.Hour,
		}
		return mockAPI, warningsMock, adm
	}

	createReplyUpdate := func(spammerName string, spammerID int64) tbapi.Update {
		return tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID: 999,
					From:      &tbapi.User{UserName: spammerName, ID: spammerID},
					Text:      "inappropriate message",
				},
			},
		}
	}

	createChannelReplyUpdate := func(channelID int64, channelName string) tbapi.Update {
		return tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "Channel_Bot", ID: 136817688},
					SenderChat: &tbapi.Chat{ID: channelID, UserName: channelName},
					Text:       "inappropriate channel message",
				},
			},
		}
	}

	// helper: count BanChatMemberConfig requests
	countMemberBans := func(mockAPI *mocks.TbAPIMock) int {
		n := 0
		for _, c := range mockAPI.RequestCalls() {
			if _, ok := c.C.(tbapi.BanChatMemberConfig); ok {
				n++
			}
		}
		return n
	}
	countChannelBans := func(mockAPI *mocks.TbAPIMock) int {
		n := 0
		for _, c := range mockAPI.RequestCalls() {
			if _, ok := c.C.(tbapi.BanChatSenderChatConfig); ok {
				n++
			}
		}
		return n
	}

	t.Run("threshold zero disables auto-ban", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		adm.warnThreshold = 0

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		// no calls to warnings storage
		assert.Empty(t, warningsMock.AddCalls())
		assert.Empty(t, warningsMock.CountWithinCalls())
		// only the warn-message send to main chat (no admin notification)
		require.Len(t, mockAPI.SendCalls(), 1)
		assert.Equal(t, int64(123), mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ChatID)
		assert.Equal(t, 0, countMemberBans(mockAPI))
	})

	t.Run("negative threshold is treated as disabled", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		adm.warnThreshold = -1

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		assert.Empty(t, warningsMock.AddCalls())
		assert.Empty(t, warningsMock.CountWithinCalls())
		require.Len(t, mockAPI.SendCalls(), 1) // only warn message
		assert.Equal(t, 0, countMemberBans(mockAPI))
	})

	t.Run("nil warnings storage behaves like disabled", func(t *testing.T) {
		mockAPI, _, adm := setupTest()
		adm.warnings = nil

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		require.Len(t, mockAPI.SendCalls(), 1) // only warn message
		assert.Equal(t, 0, countMemberBans(mockAPI))
	})

	t.Run("count below threshold posts warn but no ban", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 1, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		require.Len(t, warningsMock.AddCalls(), 1)
		assert.Equal(t, int64(222), warningsMock.AddCalls()[0].UserID)
		assert.Equal(t, "user", warningsMock.AddCalls()[0].UserName)
		require.Len(t, warningsMock.CountWithinCalls(), 1)
		assert.Equal(t, int64(222), warningsMock.CountWithinCalls()[0].UserID)
		assert.Equal(t, 24*time.Hour, warningsMock.CountWithinCalls()[0].Window)

		// only warn message, no admin notification, no ban
		require.Len(t, mockAPI.SendCalls(), 1)
		assert.Equal(t, int64(123), mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ChatID)
		assert.Equal(t, 0, countMemberBans(mockAPI))
	})

	t.Run("count meets threshold triggers user ban and admin notification", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		require.Len(t, warningsMock.AddCalls(), 1)
		require.Len(t, warningsMock.CountWithinCalls(), 1)

		// expect 1 user ban (BanChatMemberConfig)
		assert.Equal(t, 1, countMemberBans(mockAPI))
		// admin notification posted
		var adminMsgs []tbapi.MessageConfig
		for _, c := range mockAPI.SendCalls() {
			if m, ok := c.C.(tbapi.MessageConfig); ok && m.ChatID == 456 {
				adminMsgs = append(adminMsgs, m)
			}
		}
		require.Len(t, adminMsgs, 1)
		assert.Contains(t, adminMsgs[0].Text, "warn auto-banned")
		assert.Contains(t, adminMsgs[0].Text, "@user")
		assert.Contains(t, adminMsgs[0].Text, "2 warns")
	})

	t.Run("count above threshold also triggers ban (repeat offender)", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 5, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		assert.Equal(t, 1, countMemberBans(mockAPI))
	})

	t.Run("channel target uses channel ban path", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createChannelReplyUpdate(-100999888, "spam_channel"))
		require.NoError(t, err)

		// warning recorded under channel ID, not the Channel_Bot user
		require.Len(t, warningsMock.AddCalls(), 1)
		assert.Equal(t, int64(-100999888), warningsMock.AddCalls()[0].UserID)
		assert.Equal(t, "spam_channel", warningsMock.AddCalls()[0].UserName)

		assert.Equal(t, 1, countChannelBans(mockAPI), "channel target must use BanChatSenderChatConfig")
		assert.Equal(t, 0, countMemberBans(mockAPI), "channel target must not ban shared Channel_Bot user")

		var adminMsgs []tbapi.MessageConfig
		for _, c := range mockAPI.SendCalls() {
			if m, ok := c.C.(tbapi.MessageConfig); ok && m.ChatID == 456 {
				adminMsgs = append(adminMsgs, m)
			}
		}
		require.Len(t, adminMsgs, 1)
		assert.Contains(t, adminMsgs[0].Text, "spam\\_channel") // escaped markdown
		assert.NotContains(t, adminMsgs[0].Text, "Channel\\_Bot")
	})

	t.Run("dry mode skips actual ban but still notifies admin", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		adm.dry = true
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		assert.Equal(t, 0, countMemberBans(mockAPI), "dry mode must not issue ban")

		var adminMsgs []tbapi.MessageConfig
		for _, c := range mockAPI.SendCalls() {
			if m, ok := c.C.(tbapi.MessageConfig); ok && m.ChatID == 456 {
				adminMsgs = append(adminMsgs, m)
			}
		}
		require.Len(t, adminMsgs, 1)
		assert.Contains(t, adminMsgs[0].Text, "would have banned")
	})

	t.Run("training mode skips actual ban but notifies admin", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		adm.trainingMode = true
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		assert.Equal(t, 0, countMemberBans(mockAPI), "training mode must not issue ban")

		var adminMsgs []tbapi.MessageConfig
		for _, c := range mockAPI.SendCalls() {
			if m, ok := c.C.(tbapi.MessageConfig); ok && m.ChatID == 456 {
				adminMsgs = append(adminMsgs, m)
			}
		}
		require.Len(t, adminMsgs, 1)
		assert.Contains(t, adminMsgs[0].Text, "training")
	})

	t.Run("soft-ban mode restricts user instead of banning", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		adm.softBan = true
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		// soft-ban uses RestrictChatMemberConfig, not BanChatMemberConfig
		assert.Equal(t, 0, countMemberBans(mockAPI))
		restrictCalls := 0
		for _, c := range mockAPI.RequestCalls() {
			if _, ok := c.C.(tbapi.RestrictChatMemberConfig); ok {
				restrictCalls++
			}
		}
		assert.Equal(t, 1, restrictCalls, "soft-ban must restrict, not hard-ban")

		var adminMsgs []tbapi.MessageConfig
		for _, c := range mockAPI.SendCalls() {
			if m, ok := c.C.(tbapi.MessageConfig); ok && m.ChatID == 456 {
				adminMsgs = append(adminMsgs, m)
			}
		}
		require.Len(t, adminMsgs, 1)
		assert.Contains(t, adminMsgs[0].Text, "restricted")
	})

	t.Run("Warnings.Add error keeps warn flow intact, skips count/ban", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		warningsMock.AddFunc = func(ctx context.Context, userID int64, userName string) error {
			return fmt.Errorf("boom")
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		require.Len(t, warningsMock.AddCalls(), 1)
		assert.Empty(t, warningsMock.CountWithinCalls(), "count must be skipped if Add fails")
		assert.Equal(t, 0, countMemberBans(mockAPI))
		// warn message still sent to main chat
		require.Len(t, mockAPI.SendCalls(), 1)
		assert.Equal(t, int64(123), mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ChatID)
	})

	t.Run("Warnings.CountWithin error keeps warn flow intact, skips ban", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 0, fmt.Errorf("boom")
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		require.Len(t, warningsMock.CountWithinCalls(), 1)
		assert.Equal(t, 0, countMemberBans(mockAPI))
		require.Len(t, mockAPI.SendCalls(), 1) // warn message only
	})

	t.Run("admin chat unset suppresses notification but ban still fires", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		adm.adminChatID = 0
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.NoError(t, err)

		assert.Equal(t, 1, countMemberBans(mockAPI))
		// only the main-chat warn message; no admin notification
		require.Len(t, mockAPI.SendCalls(), 1)
		assert.Equal(t, int64(123), mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).ChatID)
	})

	t.Run("anonymous admin post (SenderChat == primChat) skips auto-ban", func(t *testing.T) {
		// when admins post "as the group" itself, msg.SenderChat.ID equals primChatID.
		// the auto-ban path must not record a warn keyed under the group id, nor try
		// to ban the group itself; otherwise BanChatSenderChatConfig would target the chat.
		mockAPI, warningsMock, adm := setupTest()
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 5, nil // well above threshold
		}

		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "GroupAnonymousBot", ID: 1087968824},
					SenderChat: &tbapi.Chat{ID: 123, Title: "primary group"}, // == primChatID
					Text:       "post by anonymous admin",
				},
			},
		}

		err := adm.DirectWarnReport(update)
		require.NoError(t, err)

		assert.Empty(t, warningsMock.AddCalls(), "anonymous admin posts must not record a warn")
		assert.Empty(t, warningsMock.CountWithinCalls(), "anonymous admin posts must not query count")
		assert.Equal(t, 0, countMemberBans(mockAPI), "must not ban anything")
		assert.Equal(t, 0, countChannelBans(mockAPI), "must not ban the group itself")
	})

	t.Run("linked channel post skips auto-ban", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		adm.linkedChannelID = -1001234567890
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 5, nil // well above threshold
		}

		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID:  999,
					From:       &tbapi.User{UserName: "Channel_Bot", ID: 136817688},
					SenderChat: &tbapi.Chat{ID: -1001234567890, Title: "linked channel", Type: "channel"},
					Text:       "channel post",
				},
			},
		}

		err := adm.DirectWarnReport(update)
		require.NoError(t, err)

		assert.Empty(t, warningsMock.AddCalls(), "linked channel posts must not record a warn")
		assert.Empty(t, warningsMock.CountWithinCalls(), "linked channel posts must not query count")
		assert.Equal(t, 0, countMemberBans(mockAPI), "must not ban anything")
		assert.Equal(t, 0, countChannelBans(mockAPI), "must not ban the linked channel")
	})

	t.Run("soft-ban with channel target falls through to banned (no restrict for channels)", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		adm.softBan = true
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createChannelReplyUpdate(-100999888, "spam_channel"))
		require.NoError(t, err)

		assert.Equal(t, 1, countChannelBans(mockAPI), "channel target must use BanChatSenderChatConfig even in soft-ban mode")
		restrictCalls := 0
		for _, c := range mockAPI.RequestCalls() {
			if _, ok := c.C.(tbapi.RestrictChatMemberConfig); ok {
				restrictCalls++
			}
		}
		assert.Equal(t, 0, restrictCalls, "channels cannot be restricted, must hard-ban")

		var adminMsgs []tbapi.MessageConfig
		for _, c := range mockAPI.SendCalls() {
			if m, ok := c.C.(tbapi.MessageConfig); ok && m.ChatID == 456 {
				adminMsgs = append(adminMsgs, m)
			}
		}
		require.Len(t, adminMsgs, 1)
		assert.Contains(t, adminMsgs[0].Text, "warn auto-banned")
		assert.NotContains(t, adminMsgs[0].Text, "restricted")
	})

	t.Run("empty username renders without orphaned @ in notification", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("", 222))
		require.NoError(t, err)

		var adminMsgs []tbapi.MessageConfig
		for _, c := range mockAPI.SendCalls() {
			if m, ok := c.C.(tbapi.MessageConfig); ok && m.ChatID == 456 {
				adminMsgs = append(adminMsgs, m)
			}
		}
		require.Len(t, adminMsgs, 1)
		assert.NotContains(t, adminMsgs[0].Text, "@ ", "must not render orphaned @ when username is empty")
		assert.Contains(t, adminMsgs[0].Text, "(222)")
		assert.Contains(t, adminMsgs[0].Text, "warn auto-banned")
	})

	t.Run("ban API failure surfaces error to caller", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		mockAPI.RequestFunc = func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			if _, ok := c.(tbapi.BanChatMemberConfig); ok {
				return nil, fmt.Errorf("ban api boom")
			}
			return &tbapi.APIResponse{Ok: true}, nil
		}
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to auto-ban")
	})

	t.Run("admin notification send failure surfaces error to caller", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		mockAPI.SendFunc = func(c tbapi.Chattable) (tbapi.Message, error) {
			if m, ok := c.(tbapi.MessageConfig); ok && m.ChatID == 456 {
				return tbapi.Message{}, fmt.Errorf("admin send boom")
			}
			return tbapi.Message{}, nil
		}
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 2, nil
		}

		err := adm.DirectWarnReport(createReplyUpdate("user", 222))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to send warn auto-ban notification")
		// the ban itself still happened
		assert.Equal(t, 1, countMemberBans(mockAPI))
	})

	t.Run("missing identity (no SenderChat, From.ID == 0) skips auto-ban", func(t *testing.T) {
		mockAPI, warningsMock, adm := setupTest()
		warningsMock.CountWithinFunc = func(ctx context.Context, userID int64, window time.Duration) (int, error) {
			return 5, nil
		}

		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID: 999,
					From:      &tbapi.User{ID: 0, UserName: ""},
					Text:      "ghost message",
				},
			},
		}

		err := adm.DirectWarnReport(update)
		require.NoError(t, err)

		assert.Empty(t, warningsMock.AddCalls(), "must not record warn for missing identity")
		assert.Empty(t, warningsMock.CountWithinCalls(), "must not query count for missing identity")
		assert.Equal(t, 0, countMemberBans(mockAPI), "must not ban anyone")
	})
}

func TestAdmin_InlineCallbacks(t *testing.T) {
	setupCallback := func(trainingMode bool, softBan bool) (*mocks.TbAPIMock, *mocks.BotMock, *admin, *tbapi.CallbackQuery) {
		mockAPI := &mocks.TbAPIMock{
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				// handle different types of Chattable
				switch v := c.(type) {
				case tbapi.MessageConfig:
					return tbapi.Message{Text: v.Text}, nil
				case tbapi.EditMessageTextConfig:
					return tbapi.Message{Text: v.Text}, nil
				default:
					return tbapi.Message{}, nil
				}
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
		}

		botMock := &mocks.BotMock{
			UpdateSpamFunc: func(msg string) error {
				return nil
			},
		}

		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, true
			},
			SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
				return storage.SpamData{}, true
			},
			UserNameByIDFunc: func(ctx context.Context, userID int64) string {
				return "testuser"
			},
		}

		adm := &admin{
			tbAPI:        mockAPI,
			bot:          botMock,
			primChatID:   123,
			adminChatID:  456,
			locator:      locatorMock,
			trainingMode: trainingMode,
			softBan:      softBan,
		}

		// create a test query for the callback
		query := &tbapi.CallbackQuery{
			ID:   "test-callback-id",
			Data: "+12345:999", // ban confirmation with userID and msgID
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 456}, // admin chat
				Text:      "**permanently banned [user_name_with_underscore](tg://user?id=12345)**\n\nSpam message text",
				From:      &tbapi.User{UserName: "bot"},
			},
			From: &tbapi.User{
				UserName: "admin",
				ID:       111,
			},
		}

		return mockAPI, botMock, adm, query
	}

	t.Run("callbackBanConfirmed", func(t *testing.T) {
		mockAPI, botMock, adm, query := setupCallback(false, false)

		// test the callback handler
		err := adm.callbackBanConfirmed(query)
		require.NoError(t, err)

		// check that edit message was called with updated text
		require.Len(t, mockAPI.SendCalls(), 1)
		editMsg := mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig)
		assert.Equal(t, query.Message.Chat.ID, editMsg.ChatID)
		assert.Equal(t, query.Message.MessageID, editMsg.MessageID)
		assert.Contains(t, editMsg.Text, "ban confirmed by admin")
		assert.Empty(t, editMsg.ReplyMarkup.InlineKeyboard)

		// UpdateSpam should be called to update spam samples
		require.Len(t, botMock.UpdateSpamCalls(), 1)
		assert.Equal(t, "Spam message text", botMock.UpdateSpamCalls()[0].Msg)
	})

	t.Run("callbackBanConfirmed_TrainingMode", func(t *testing.T) {
		mockAPI, _, adm, query := setupCallback(true, false)

		// test the callback handler in training mode
		err := adm.callbackBanConfirmed(query)
		require.NoError(t, err)

		// in training mode, deleteAndBan should be called
		// verify the API requests (2 calls - 1 for message edit, 1 for deletion)
		require.GreaterOrEqual(t, len(mockAPI.RequestCalls()), 1)
		// the last call should be DeleteMessageConfig
		lastCall := mockAPI.RequestCalls()[len(mockAPI.RequestCalls())-1]
		assert.Equal(t, 999, lastCall.C.(tbapi.DeleteMessageConfig).MessageID)
		assert.Equal(t, int64(123), lastCall.C.(tbapi.DeleteMessageConfig).ChatID)
	})

	t.Run("callbackBanConfirmed_TrainingMode_reactionNoMsgID", func(t *testing.T) {
		mockAPI, _, adm, query := setupCallback(true, false)
		query.Data = "+12345:0"                                                     // reaction ban has no underlying message to delete
		query.Message.Text = "permanently banned @spammer (12345) reaction spammer" // reaction notif has no message body

		err := adm.callbackBanConfirmed(query)
		require.NoError(t, err)

		banned := false
		for _, c := range mockAPI.RequestCalls() {
			_, isDelete := c.C.(tbapi.DeleteMessageConfig)
			assert.False(t, isDelete, "no message deletion when msgID is 0")
			if _, ok := c.C.(tbapi.BanChatMemberConfig); ok {
				banned = true
			}
		}
		assert.True(t, banned, "user still banned for real on training-mode confirm")

		// admin message is edited to confirm the ban
		require.GreaterOrEqual(t, len(mockAPI.SendCalls()), 1)
		editMsg, ok := mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig)
		require.True(t, ok)
		assert.Contains(t, editMsg.Text, "ban confirmed by admin")
	})

	t.Run("callbackBanConfirmed_TrainingMode_superUserByIDWithoutUsername", func(t *testing.T) {
		mockAPI, _, adm, query := setupCallback(true, false)
		adm.superUsers = SuperUsers{"12345"}
		adm.locator.(*mocks.LocatorMock).UserNameByIDFunc = func(ctx context.Context, userID int64) string { return "" }

		err := adm.callbackBanConfirmed(query)
		require.NoError(t, err)

		deleted := false
		for _, c := range mockAPI.RequestCalls() {
			_, isBan := c.C.(tbapi.BanChatMemberConfig)
			assert.False(t, isBan, "super-user must not be banned")
			if _, ok := c.C.(tbapi.DeleteMessageConfig); ok {
				deleted = true
			}
		}
		assert.True(t, deleted, "message from super-user is still deleted")
		require.GreaterOrEqual(t, len(mockAPI.SendCalls()), 1)
		editMsg, ok := mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig)
		require.True(t, ok)
		assert.Contains(t, editMsg.Text, "ban confirmed by admin")
	})

	t.Run("callbackUnbanConfirmed_reaction", func(t *testing.T) {
		mockAPI, _, adm, _ := setupCallback(false, false)
		botMock := &mocks.BotMock{
			UpdateHamFunc:       func(msg string) error { return nil },
			AddApprovedUserFunc: func(id int64, name string) error { return nil },
		}
		adm.bot = botMock

		// reaction ban: msgID 0, rendered (markdown-stripped) notification text as telegram returns it on callback
		query := &tbapi.CallbackQuery{
			ID:   "test-callback-id",
			Data: "42:0",
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 456},
				Text:      "permanently banned @spammer (42) reaction spammer",
				From:      &tbapi.User{UserName: "bot"},
			},
			From: &tbapi.User{UserName: "admin", ID: 111},
		}

		err := adm.callbackUnbanConfirmed(query)
		require.NoError(t, err)

		// regular user unban uses UnbanChatMemberConfig (not channel), no message deletion for msgID 0
		var foundUnban bool
		for _, call := range mockAPI.RequestCalls() {
			_, isDelete := call.C.(tbapi.DeleteMessageConfig)
			assert.False(t, isDelete, "no message deletion on reaction unban")
			if unbanCall, ok := call.C.(tbapi.UnbanChatMemberConfig); ok {
				foundUnban = true
				assert.Equal(t, int64(42), unbanCall.UserID)
				assert.Equal(t, int64(123), unbanCall.ChatID)
			}
		}
		assert.True(t, foundUnban, "expected UnbanChatMemberConfig for reaction spammer")

		// approved user added with the clean extracted username, not "reaction spammer @spammer"
		require.Len(t, botMock.AddApprovedUserCalls(), 1)
		assert.Equal(t, int64(42), botMock.AddApprovedUserCalls()[0].ID)
		assert.Equal(t, "@spammer", botMock.AddApprovedUserCalls()[0].Name)
	})

	t.Run("callbackBanConfirmed_SoftBan", func(t *testing.T) {
		mockAPI, botMock, adm, query := setupCallback(false, true)

		// test the callback handler in soft ban mode
		err := adm.callbackBanConfirmed(query)
		require.NoError(t, err)

		// in soft ban mode, a real ban should be performed
		// verify the API requests
		require.GreaterOrEqual(t, len(mockAPI.RequestCalls()), 1)

		// find the BanChatMemberConfig call
		var foundBanCall bool
		for _, call := range mockAPI.RequestCalls() {
			banCall, ok := call.C.(tbapi.BanChatMemberConfig)
			if !ok {
				continue
			}
			foundBanCall = true
			assert.Equal(t, int64(12345), banCall.UserID)
			assert.Equal(t, int64(123), banCall.ChatID)
			break
		}

		assert.True(t, foundBanCall, "Expected a BanChatMemberConfig call")

		// UpdateSpam should be called to update spam samples
		require.Len(t, botMock.UpdateSpamCalls(), 1)
		assert.Equal(t, "Spam message text", botMock.UpdateSpamCalls()[0].Msg)
	})

	t.Run("callbackUnbanConfirmed_channel", func(t *testing.T) {
		mockAPI, _, adm, _ := setupCallback(false, false)
		botMock := &mocks.BotMock{
			UpdateHamFunc:       func(msg string) error { return nil },
			AddApprovedUserFunc: func(id int64, name string) error { return nil },
		}
		adm.bot = botMock

		// callback data with negative channel ID (channel unban), using t.me link format
		query := &tbapi.CallbackQuery{
			ID:   "test-callback-id",
			Data: "-100999888:999",
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 456},
				Text:      "**permanently banned [spamchannel](https://t.me/spamchannel)**\n\nSpam from channel",
				From:      &tbapi.User{UserName: "bot"},
			},
			From: &tbapi.User{UserName: "admin", ID: 111},
		}

		err := adm.callbackUnbanConfirmed(query)
		require.NoError(t, err)

		// verify UnbanChatSenderChatConfig was used (not UnbanChatMemberConfig)
		var foundChannelUnban bool
		for _, call := range mockAPI.RequestCalls() {
			if unbanCall, ok := call.C.(tbapi.UnbanChatSenderChatConfig); ok {
				foundChannelUnban = true
				assert.Equal(t, int64(-100999888), unbanCall.SenderChatID)
				assert.Equal(t, int64(123), unbanCall.ChatID)
				break
			}
		}
		assert.True(t, foundChannelUnban, "expected UnbanChatSenderChatConfig for channel ID")

		// verify approved user was added with channel ID and extracted name
		require.Len(t, botMock.AddApprovedUserCalls(), 1)
		assert.Equal(t, int64(-100999888), botMock.AddApprovedUserCalls()[0].ID)
		assert.Equal(t, "spamchannel", botMock.AddApprovedUserCalls()[0].Name)
	})

	t.Run("callbackUnbanConfirmed_channel_plain_title", func(t *testing.T) {
		mockAPI, _, adm, _ := setupCallback(false, false)
		botMock := &mocks.BotMock{
			UpdateHamFunc:       func(msg string) error { return nil },
			AddApprovedUserFunc: func(id int64, name string) error { return nil },
		}
		adm.bot = botMock

		// plain-title channel ban message (no username, multi-word title)
		query := &tbapi.CallbackQuery{
			ID:   "test-callback-id",
			Data: "-100999888:999",
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 456},
				Text:      "**permanently banned Spam News Channel (-100999888)**\n\nSpam from channel",
				From:      &tbapi.User{UserName: "bot"},
			},
			From: &tbapi.User{UserName: "admin", ID: 111},
		}

		err := adm.callbackUnbanConfirmed(query)
		require.NoError(t, err)

		// verify UnbanChatSenderChatConfig was used
		var foundChannelUnban bool
		for _, call := range mockAPI.RequestCalls() {
			if unbanCall, ok := call.C.(tbapi.UnbanChatSenderChatConfig); ok {
				foundChannelUnban = true
				assert.Equal(t, int64(-100999888), unbanCall.SenderChatID)
				break
			}
		}
		assert.True(t, foundChannelUnban, "expected UnbanChatSenderChatConfig for channel ID")

		// verify approved user was added with correct multi-word channel name
		require.Len(t, botMock.AddApprovedUserCalls(), 1)
		assert.Equal(t, int64(-100999888), botMock.AddApprovedUserCalls()[0].ID)
		assert.Equal(t, "Spam News Channel", botMock.AddApprovedUserCalls()[0].Name)
	})

	t.Run("callbackBanConfirmed_SoftBan_channel", func(t *testing.T) {
		mockAPI, botMock, adm, _ := setupCallback(false, true)

		// callback data with negative channel ID
		query := &tbapi.CallbackQuery{
			ID:   "test-callback-id",
			Data: "+-100999888:999",
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 456},
				Text:      "**permanently banned [spamchannel](https://t.me/spamchannel)**\n\nSpam from channel",
				From:      &tbapi.User{UserName: "bot"},
			},
			From: &tbapi.User{UserName: "admin", ID: 111},
		}

		err := adm.callbackBanConfirmed(query)
		require.NoError(t, err)

		// in soft ban mode with channel, should use BanChatSenderChatConfig
		var foundChannelBan bool
		for _, call := range mockAPI.RequestCalls() {
			if banCall, ok := call.C.(tbapi.BanChatSenderChatConfig); ok {
				foundChannelBan = true
				assert.Equal(t, int64(-100999888), banCall.SenderChatID)
				assert.Equal(t, int64(123), banCall.ChatID)
				break
			}
		}
		assert.True(t, foundChannelBan, "expected BanChatSenderChatConfig for channel ID")

		_ = botMock // silence unused
	})
}

func TestAdmin_CallbackEditsKeepEntities(t *testing.T) {
	const header, spam = "permanently banned spammer", "[Support](https://phish.example) a_b"
	orig := header + "\n\n" + spam
	origEnts := []tbapi.MessageEntity{
		{Type: "bold", Offset: 0, Length: len(header)},
		{Type: "text_link", Offset: 19, Length: 7, URL: "tg://user?id=12345"},
		{Type: "pre", Offset: len(header) + 2, Length: len(spam)},
	}
	check := "- stopword: spam, https://phish.example"
	type fixture struct {
		adm   *admin
		api   *mocks.TbAPIMock
		bot   *mocks.BotMock
		query *tbapi.CallbackQuery
	}
	setup := func(data string, noLinks, found bool) fixture {
		mockAPI := &mocks.TbAPIMock{
			SendFunc:    func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil },
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) { return &tbapi.APIResponse{Ok: true}, nil },
		}
		botMock := &mocks.BotMock{
			UpdateSpamFunc:      func(msg string) error { return nil },
			UpdateHamFunc:       func(msg string) error { return nil },
			AddApprovedUserFunc: func(id int64, name string) error { return nil },
		}
		locatorMock := &mocks.LocatorMock{
			SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
				if !found {
					return storage.SpamData{}, false
				}
				return storage.SpamData{Checks: []spamcheck.Response{{Name: "stopword", Spam: true, Details: "https://phish.example"}}}, true
			},
		}
		adm := &admin{tbAPI: mockAPI, bot: botMock, locator: locatorMock, primChatID: 123, adminChatID: 456, noLinks: noLinks}
		query := &tbapi.CallbackQuery{ID: "cb", Data: data, From: &tbapi.User{UserName: "admin_x", ID: 111},
			Message: &tbapi.Message{MessageID: 789, Chat: tbapi.Chat{ID: 456}, Text: orig,
				Entities: append([]tbapi.MessageEntity{{Type: "url", Offset: 38, Length: 21}}, origEnts...),
				ReplyMarkup: &tbapi.InlineKeyboardMarkup{InlineKeyboard: [][]tbapi.InlineKeyboardButton{{
					tbapi.NewInlineKeyboardButtonData("change ban", "?12345:999"), tbapi.NewInlineKeyboardButtonData("info", "!12345:999"),
				}}}}}
		return fixture{adm: adm, api: mockAPI, bot: botMock, query: query}
	}
	lastEdit := func(t *testing.T, mockAPI *mocks.TbAPIMock) tbapi.EditMessageTextConfig {
		t.Helper()
		require.NotEmpty(t, mockAPI.SendCalls())
		edit, ok := mockAPI.SendCalls()[len(mockAPI.SendCalls())-1].C.(tbapi.EditMessageTextConfig)
		require.True(t, ok)
		assert.Empty(t, edit.ParseMode)
		require.True(t, strings.HasPrefix(edit.Text, orig+"\n\n"), "edit keeps the message text, got %q", edit.Text)
		return edit
	}
	with := func(ents ...tbapi.MessageEntity) []tbapi.MessageEntity {
		return append(append([]tbapi.MessageEntity{}, origEnts...), ents...)
	}

	t.Run("ban confirmed", func(t *testing.T) {
		f := setup("+12345:999", false, true)
		require.NoError(t, f.adm.callbackBanConfirmed(f.query))
		edit := lastEdit(t, f.api)
		note := edit.Text[len(orig)+2:]
		assert.True(t, strings.HasPrefix(note, "ban confirmed by admin_x in "), note)
		assert.Equal(t, with(entityAt(edit.Text, note, tbapi.MessageEntity{Type: "italic"})), edit.Entities)
		require.Len(t, f.bot.UpdateSpamCalls(), 1)
		assert.Equal(t, spam, f.bot.UpdateSpamCalls()[0].Msg)
	})

	for _, noLinks := range []bool{false, true} {
		t.Run(fmt.Sprintf("unban confirmed, no links %v", noLinks), func(t *testing.T) {
			f := setup("12345:999", noLinks, true)
			require.NoError(t, f.adm.callbackUnbanConfirmed(f.query))
			edit := lastEdit(t, f.api)
			note, rest, ok := strings.Cut(edit.Text[len(orig)+2:], "\n\n")
			require.True(t, ok, edit.Text)
			assert.True(t, strings.HasPrefix(note, "unbanned by admin_x in "), note)
			assert.Equal(t, "original detection results\n\n"+check, rest)
			want := with(entityAt(edit.Text, note, tbapi.MessageEntity{Type: "italic"}),
				entityAt(edit.Text, "original detection results", tbapi.MessageEntity{Type: "bold"}))
			if noLinks {
				want = append(want, entityAt(edit.Text, check, tbapi.MessageEntity{Type: "pre"}))
			}
			assert.Equal(t, want, edit.Entities)
			require.Len(t, f.bot.UpdateHamCalls(), 1)
			assert.Equal(t, spam, f.bot.UpdateHamCalls()[0].Msg)
		})

		t.Run(fmt.Sprintf("show info, no links %v", noLinks), func(t *testing.T) {
			f := setup("!12345:999", noLinks, true)
			require.NoError(t, f.adm.callbackShowInfo(f.query))
			edit := lastEdit(t, f.api)
			assert.Equal(t, orig+"\n\nspam detection results\n"+check, edit.Text)
			want := with(entityAt(edit.Text, "spam detection results", tbapi.MessageEntity{Type: "bold"}))
			if noLinks {
				want = append(want, entityAt(edit.Text, check, tbapi.MessageEntity{Type: "pre"}))
			}
			assert.Equal(t, want, edit.Entities)
			require.NotNil(t, edit.ReplyMarkup)
			assert.Len(t, edit.ReplyMarkup.InlineKeyboard[0], 1, "info button removed")
		})
	}

	t.Run("show info without checks", func(t *testing.T) {
		f := setup("!12345:999", false, false)
		require.NoError(t, f.adm.callbackShowInfo(f.query))
		edit := lastEdit(t, f.api)
		assert.Equal(t, orig+"\n\nspam detection results\ncan't get spam info", edit.Text)
		assert.Equal(t, with(entityAt(edit.Text, "spam detection results", tbapi.MessageEntity{Type: "bold"}),
			entityAt(edit.Text, "can't get spam info", tbapi.MessageEntity{Type: "bold"})), edit.Entities)
	})
}

func TestAdmin_CallbackShowInfo_PreservesUserLinks(t *testing.T) {
	tests := []struct {
		name, data, text, label, details, check string
		userID                                  int64
	}{
		{name: "username with underscores", data: "!12345:999", userID: 12345,
			text: "permanently banned user_name_with_underscore\n\nSpam message text", label: "user_name_with_underscore",
			details: "test details", check: "- test: spam, test details"},
		{name: "normal username", data: "!6236647121:123", userID: 6236647121,
			text:  "permanently banned Евгения\n\nНужны 2-3 человека совершеннолетних, занятость из дома ! От 8К в день Пиши в лс",
			label: "Евгения", details: "в лс", check: "- test: spam, в лс"},
		{name: "username with underscore and display name", data: "!5519827604:123", userID: 5519827604,
			text:  "permanently banned surkova_vlada Влада Суркова\n\nЕсть способ заработка от 35 000 р в неделю.",
			label: "surkova_vlada Влада Суркова", details: "заработка", check: "- test: spam, заработка"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockAPI := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil }}
			adm := &admin{tbAPI: mockAPI, adminChatID: 456, locator: &mocks.LocatorMock{
				SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
					return storage.SpamData{Checks: []spamcheck.Response{{Name: "test", Spam: true, Details: tt.details}}}, true
				},
			}}
			link := textLink(tt.text, tt.label, fmt.Sprintf("tg://user?id=%d", tt.userID))
			query := &tbapi.CallbackQuery{ID: "test", Data: tt.data, From: &tbapi.User{UserName: "admin", ID: 111},
				Message: &tbapi.Message{MessageID: 789, Chat: tbapi.Chat{ID: 456}, Text: tt.text,
					Entities: []tbapi.MessageEntity{link}}}

			require.NoError(t, adm.callbackShowInfo(query))
			require.Len(t, mockAPI.SendCalls(), 1)
			edit := mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig)
			assert.Empty(t, edit.ParseMode)
			assert.Equal(t, tt.text+"\n\nspam detection results\n"+tt.check, edit.Text)
			assert.Contains(t, edit.Entities, link)
		})
	}
}

func TestAdmin_MsgHandlerWithEmptyText(t *testing.T) {
	tests := []struct {
		name string
		msg  *tbapi.Message
	}{
		{
			name: "audio message without text",
			msg: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123},
				From: &tbapi.User{UserName: "admin", ID: 77},
				ForwardOrigin: &tbapi.MessageOrigin{
					Type: "user",
					SenderUser: &tbapi.User{
						ID:       123,
						UserName: "user",
					},
				},
				Audio: &tbapi.Audio{
					FileID: "123",
				},
				MessageID: 999999,
			},
		},
		{
			name: "video message without text",
			msg: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123},
				From: &tbapi.User{UserName: "admin", ID: 77},
				ForwardOrigin: &tbapi.MessageOrigin{
					Type: "user",
					SenderUser: &tbapi.User{
						ID:       123,
						UserName: "user",
					},
				},
				Video: &tbapi.Video{
					FileID: "123",
				},
				MessageID: 999999,
			},
		},
		{
			name: "photo message without text",
			msg: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123},
				From: &tbapi.User{UserName: "admin", ID: 77},
				ForwardOrigin: &tbapi.MessageOrigin{
					Type: "user",
					SenderUser: &tbapi.User{
						ID:       123,
						UserName: "user",
					},
				},
				Photo: []tbapi.PhotoSize{{
					FileID: "123",
				}},
				MessageID: 999999,
			},
		},
	}

	mockAPI := &mocks.TbAPIMock{
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			// handle different types of Chattable
			switch v := c.(type) {
			case tbapi.MessageConfig:
				return tbapi.Message{Text: v.Text}, nil
			case tbapi.EditMessageTextConfig:
				return tbapi.Message{Text: v.Text}, nil
			default:
				return tbapi.Message{}, nil
			}
		},
	}

	botMock := &mocks.BotMock{
		UpdateSpamFunc: func(msg string) error {
			t.Logf("update-spam: %s", msg)
			return nil
		},
		RemoveApprovedUserFunc: func(id int64) error {
			return nil
		},
	}

	locatorMock := &mocks.LocatorMock{
		AddMessageFunc: func(ctx context.Context, msg string, chatID, userID int64, userName string, msgID int) error {
			return nil
		},
	}

	adminHandler := admin{
		tbAPI:      mockAPI,
		bot:        botMock,
		locator:    locatorMock,
		primChatID: 123,
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// reset mocks for each test
			mockAPI.ResetCalls()
			botMock.ResetCalls()

			update := tbapi.Update{Message: tt.msg}
			err := adminHandler.MsgHandler(update)
			require.Error(t, err)
			assert.Equal(t, "empty message text", err.Error())

			// verify no requests were made to ban or delete
			assert.Empty(t, mockAPI.RequestCalls())
			assert.Empty(t, botMock.UpdateSpamCalls())
		})
	}
}

func TestAdmin_MsgHandler(t *testing.T) {
	t.Run("non-forwarded message", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{}
		locatorMock := &mocks.LocatorMock{}

		adminHandler := admin{
			tbAPI:       mockAPI,
			bot:         botMock,
			locator:     locatorMock,
			primChatID:  123,
			adminChatID: 456,
		}

		// create a non-forwarded message in admin chat
		msg := &tbapi.Message{
			MessageID: 789,
			Chat:      tbapi.Chat{ID: 456}, // admin chat
			From:      &tbapi.User{UserName: "admin", ID: 123},
			Text:      "regular message",
		}

		update := tbapi.Update{Message: msg}
		err := adminHandler.MsgHandler(update)
		require.NoError(t, err)

		// verify no actions were taken
		assert.Empty(t, mockAPI.RequestCalls())
		assert.Empty(t, mockAPI.SendCalls())
		assert.Empty(t, botMock.UpdateSpamCalls())
	})

	t.Run("forwarded message from super-user", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error {
				return nil
			},
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{
					CheckResults: []spamcheck.Response{
						{Name: "test", Spam: true, Details: "test details"},
					},
				}
			},
		}

		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{
					ChatID:   123,
					UserID:   888,
					UserName: "superuser",
					MsgID:    999,
				}, true
			},
		}

		adminHandler := admin{
			tbAPI:       mockAPI,
			bot:         botMock,
			locator:     locatorMock,
			primChatID:  123,
			adminChatID: 456,
			superUsers:  SuperUsers{"superuser"},
		}

		// create a forwarded message in admin chat
		msg := &tbapi.Message{
			MessageID: 789,
			Chat:      tbapi.Chat{ID: 456}, // admin chat
			From:      &tbapi.User{UserName: "admin", ID: 123},
			Text:      "spam message",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type: "user",
				SenderUser: &tbapi.User{
					ID:       555,
					UserName: "user",
				},
			},
		}

		update := tbapi.Update{Message: msg}
		err := adminHandler.MsgHandler(update)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "forwarded message is about super-user")

		// check that API calls were not made (according to admin.go line 106-107)
		// intentionally not checking RemoveApprovedUser since it's called before the super-user check
	})

	t.Run("successful forwarded message processing", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error {
				return nil
			},
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{
					CheckResults: []spamcheck.Response{
						{Name: "test", Spam: true, Details: "test details"},
					},
				}
			},
			UpdateSpamFunc: func(msg string) error {
				return nil
			},
		}

		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{
					ChatID:   123,
					UserID:   888,
					UserName: "regularuser",
					MsgID:    999,
				}, true
			},
			SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
				return storage.SpamData{}, true
			},
		}

		adminHandler := admin{
			tbAPI:       mockAPI,
			bot:         botMock,
			locator:     locatorMock,
			primChatID:  123,
			adminChatID: 456,
			superUsers:  SuperUsers{"superuser"},
		}

		// create a forwarded message in admin chat
		msg := &tbapi.Message{
			MessageID: 789,
			Chat:      tbapi.Chat{ID: 456}, // admin chat
			From:      &tbapi.User{UserName: "admin", ID: 123},
			Text:      "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type: "user",
				SenderUser: &tbapi.User{
					ID:       555,
					UserName: "user",
				},
			},
		}

		update := tbapi.Update{Message: msg}
		err := adminHandler.MsgHandler(update)
		require.NoError(t, err)

		// verify correct sequence of operations
		assert.Len(t, mockAPI.SendCalls(), 1, "Should send detection results to admin")
		// the code makes at least 2 Request calls - one to delete message and one to ban user
		assert.GreaterOrEqual(t, len(mockAPI.RequestCalls()), 2, "Should request to delete the message and ban user")
		assert.Len(t, botMock.UpdateSpamCalls(), 1, "Should update spam samples")
		assert.Len(t, botMock.RemoveApprovedUserCalls(), 1, "Should remove user from approved list")
		assert.Len(t, botMock.OnMessageCalls(), 1, "Should check message for spam")

		// verify ban request called
		assert.Equal(t, int64(888), botMock.RemoveApprovedUserCalls()[0].ID, "Should remove correct user ID")
		assert.Equal(t, "spam message text", botMock.UpdateSpamCalls()[0].Msg, "Should update with correct text")
	})

	t.Run("channel message uses BanChatSenderChatConfig", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error { return nil },
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{CheckResults: []spamcheck.Response{{Name: "test", Spam: true, Details: "spam"}}}
			},
			UpdateSpamFunc: func(msg string) error { return nil },
		}

		// locator returns a negative channel ID (stored by procEvents for channel messages)
		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{ChatID: 123, UserID: -1001261918100, UserName: "spam_channel", MsgID: 999}, true
			},
			SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
				return storage.SpamData{}, true
			},
		}

		adm := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, adminChatID: 456, superUsers: SuperUsers{"superuser"},
		}

		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 111},
			Text: "spam from channel",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:       "channel",
				SenderChat: &tbapi.Chat{ID: -1001261918100, UserName: "spam_channel"},
			},
		}

		err := adm.MsgHandler(tbapi.Update{Message: msg})
		require.NoError(t, err)

		// verify BanChatSenderChatConfig was used with the channel ID
		var foundChannelBan bool
		for _, call := range mockAPI.RequestCalls() {
			if banCfg, ok := call.C.(tbapi.BanChatSenderChatConfig); ok {
				foundChannelBan = true
				assert.Equal(t, int64(-1001261918100), banCfg.SenderChatID)
				assert.Equal(t, int64(123), banCfg.ChatID)
			}
		}
		assert.True(t, foundChannelBan, "expected BanChatSenderChatConfig for channel message")

		// verify BanChatMemberConfig was NOT used
		for _, call := range mockAPI.RequestCalls() {
			_, isMemberBan := call.C.(tbapi.BanChatMemberConfig)
			assert.False(t, isMemberBan, "should not use BanChatMemberConfig for channel message")
		}
	})

	t.Run("anonymous admin post skips ban in MsgHandler", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error { return nil },
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{CheckResults: []spamcheck.Response{{Name: "test", Spam: true, Details: "spam"}}}
			},
			UpdateSpamFunc: func(msg string) error { return nil },
		}

		// locator returns user ID matching the group chat ID (anonymous admin post)
		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{ChatID: 123, UserID: 123, UserName: "the_group", MsgID: 999}, true
			},
			SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
				return storage.SpamData{}, true
			},
		}

		adm := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, adminChatID: 456, superUsers: SuperUsers{"superuser"},
		}

		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 111},
			Text: "admin message forwarded",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:           "hidden_user",
				SenderUserName: "the_group",
			},
		}

		err := adm.MsgHandler(tbapi.Update{Message: msg})
		require.NoError(t, err)

		// verify the handler reached the locator (not exited early)
		require.Len(t, locatorMock.MessageCalls(), 1)

		// should NOT attempt any ban (no BanChatSenderChatConfig or BanChatMemberConfig)
		for _, call := range mockAPI.RequestCalls() {
			_, isChannelBan := call.C.(tbapi.BanChatSenderChatConfig)
			assert.False(t, isChannelBan, "should not ban channel when user ID matches group chat")
			_, isMemberBan := call.C.(tbapi.BanChatMemberConfig)
			assert.False(t, isMemberBan, "should not ban member when user ID matches group chat")
		}
	})

	t.Run("linked channel post skips ban in MsgHandler", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error { return nil },
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{CheckResults: []spamcheck.Response{{Name: "test", Spam: true, Details: "spam"}}}
			},
			UpdateSpamFunc: func(msg string) error { return nil },
		}

		// locator stores linked channel posts under the channel ID
		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{ChatID: 123, UserID: -1001234567890, UserName: "linked_channel", MsgID: 999}, true
			},
			SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
				return storage.SpamData{}, true
			},
		}

		adm := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, linkedChannelID: -1001234567890, adminChatID: 456, superUsers: SuperUsers{"superuser"},
		}

		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 111},
			Text: "channel post forwarded",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:      "channel",
				Chat:      &tbapi.Chat{ID: -1001234567890, UserName: "linked_channel", Type: "channel"},
				MessageID: 42,
			},
		}

		err := adm.MsgHandler(tbapi.Update{Message: msg})
		require.NoError(t, err)
		require.Len(t, locatorMock.MessageCalls(), 1)

		for _, call := range mockAPI.RequestCalls() {
			_, isChannelBan := call.C.(tbapi.BanChatSenderChatConfig)
			assert.False(t, isChannelBan, "should not ban the linked channel")
			_, isMemberBan := call.C.(tbapi.BanChatMemberConfig)
			assert.False(t, isMemberBan, "should not ban member for a linked channel post")
		}
		require.Len(t, mockAPI.SendCalls(), 1)
		adminMsg := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text
		assert.Contains(t, adminMsg, "ban skipped")
		assert.NotContains(t, adminMsg, "the user banned")
	})

	t.Run("message not found in locator with hidden user", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{}
		botMock := &mocks.BotMock{}
		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, false
			},
		}

		adminHandler := admin{
			tbAPI:       mockAPI,
			bot:         botMock,
			locator:     locatorMock,
			primChatID:  123,
			adminChatID: 456,
		}

		// forwarded message with hidden user (fwdID=0), should return error
		msg := &tbapi.Message{
			MessageID: 789,
			Chat:      tbapi.Chat{ID: 456},
			From:      &tbapi.User{UserName: "admin", ID: 123},
			Text:      "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:           "hidden_user",
				SenderUserName: "hidden",
			},
		}

		update := tbapi.Update{Message: msg}
		err := adminHandler.MsgHandler(update)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
		assert.NotContains(t, err.Error(), "spam message text")
	})

	t.Run("dry mode", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error {
				return nil
			},
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{
					CheckResults: []spamcheck.Response{
						{Name: "test", Spam: true, Details: "test details"},
					},
				}
			},
		}

		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{
					ChatID:   123,
					UserID:   888,
					UserName: "regularuser",
					MsgID:    999,
				}, true
			},
			SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
				return storage.SpamData{}, true
			},
		}

		adminHandler := admin{
			tbAPI:       mockAPI,
			bot:         botMock,
			locator:     locatorMock,
			primChatID:  123,
			adminChatID: 456,
			superUsers:  SuperUsers{"superuser"},
			dry:         true, // enable dry mode
		}

		// create a forwarded message in admin chat
		msg := &tbapi.Message{
			MessageID: 789,
			Chat:      tbapi.Chat{ID: 456}, // admin chat
			From:      &tbapi.User{UserName: "admin", ID: 123},
			Text:      "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type: "user",
				SenderUser: &tbapi.User{
					ID:       555,
					UserName: "user",
				},
			},
		}

		update := tbapi.Update{Message: msg}
		err := adminHandler.MsgHandler(update)
		require.NoError(t, err)

		// in dry mode, we should only notify admin but not delete or ban
		assert.Len(t, mockAPI.SendCalls(), 1, "Should send detection results to admin")
		assert.Empty(t, mockAPI.RequestCalls(), "Should not make request calls in dry mode")
		assert.Empty(t, botMock.UpdateSpamCalls(), "Should not update spam in dry mode")
	})

	t.Run("error removing approved user", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error {
				return fmt.Errorf("failed to remove user")
			},
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{
					CheckResults: []spamcheck.Response{
						{Name: "test", Spam: true, Details: "test details"},
					},
				}
			},
			UpdateSpamFunc: func(msg string) error {
				return nil
			},
		}

		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{
					ChatID:   123,
					UserID:   888,
					UserName: "regularuser",
					MsgID:    999,
				}, true
			},
			SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
				return storage.SpamData{}, true
			},
		}

		adminHandler := admin{
			tbAPI:       mockAPI,
			bot:         botMock,
			locator:     locatorMock,
			primChatID:  123,
			adminChatID: 456,
			superUsers:  SuperUsers{"superuser"},
		}

		// create a forwarded message in admin chat
		msg := &tbapi.Message{
			MessageID: 789,
			Chat:      tbapi.Chat{ID: 456}, // admin chat
			From:      &tbapi.User{UserName: "admin", ID: 123},
			Text:      "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type: "user",
				SenderUser: &tbapi.User{
					ID:       555,
					UserName: "user",
				},
			},
		}

		update := tbapi.Update{Message: msg}
		err := adminHandler.MsgHandler(update)

		// in the actual code, the error from RemoveApprovedUser is collected in a multierror
		// so the final error should include that failure
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to remove user")

		// other operations should still proceed
		assert.Len(t, mockAPI.SendCalls(), 1, "Should send detection results to admin")
		// the code makes at least 2 Request calls - one to delete message and one to ban user
		assert.GreaterOrEqual(t, len(mockAPI.RequestCalls()), 2, "Should request to delete the message and ban user")
		assert.Len(t, botMock.UpdateSpamCalls(), 1, "Should update spam samples")
	})
}

func TestAdmin_MsgHandlerLocatorChat(t *testing.T) {
	const primChatID, adminChatID, userID, originID = int64(123), int64(456), int64(888), int64(777)

	tests := []struct {
		name      string
		meta      storage.MsgMeta
		found     bool
		wantErr   string
		wantBan   int64
		wantDelID int
	}{
		{name: "match from another chat acts on nothing", found: true,
			meta:    storage.MsgMeta{ChatID: 999, UserID: userID, UserName: "tester", MsgID: 42},
			wantErr: "reply to the message with /spam in the main group"},
		{name: "match from the primary chat with another origin bans the poster", found: true,
			meta:    storage.MsgMeta{ChatID: primChatID, UserID: userID, UserName: "poster", MsgID: 42},
			wantBan: userID, wantDelID: 42},
		{name: "no match falls back to the origin", wantBan: originID},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockAPI := &mocks.TbAPIMock{
				RequestFunc: func(tbapi.Chattable) (*tbapi.APIResponse, error) { return &tbapi.APIResponse{Ok: true}, nil },
				SendFunc:    func(tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil },
			}
			botMock := &mocks.BotMock{
				RemoveApprovedUserFunc: func(int64) error { return nil },
				UpdateSpamFunc:         func(string) error { return nil },
				OnMessageFunc:          func(bot.Message, bool) bot.Response { return bot.Response{} },
			}
			locatorMock := &mocks.LocatorMock{
				MessageFunc: func(context.Context, string) (storage.MsgMeta, bool) { return tt.meta, tt.found },
			}
			adm := admin{tbAPI: mockAPI, bot: botMock, locator: locatorMock, primChatID: primChatID, adminChatID: adminChatID}

			err := adm.MsgHandler(tbapi.Update{Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: adminChatID}, From: &tbapi.User{UserName: "admin", ID: 1}, Text: "spam http://example.com",
				ForwardOrigin: &tbapi.MessageOrigin{Type: "user", SenderUser: &tbapi.User{ID: originID, UserName: "author"}},
			}})

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.NotContains(t, err.Error(), "example.com")
				assert.Empty(t, mockAPI.RequestCalls())
				assert.Empty(t, mockAPI.SendCalls())
				assert.Empty(t, botMock.RemoveApprovedUserCalls())
				assert.Empty(t, botMock.UpdateSpamCalls())
				return
			}

			require.NoError(t, err)
			var banned int64
			var deleted int
			for _, call := range mockAPI.RequestCalls() {
				switch c := call.C.(type) {
				case tbapi.BanChatMemberConfig:
					banned = c.UserID
				case tbapi.DeleteMessageConfig:
					deleted = c.MessageID
				}
			}
			assert.Equal(t, tt.wantBan, banned)
			assert.Equal(t, tt.wantDelID, deleted)
			assert.Len(t, botMock.UpdateSpamCalls(), 1)
		})
	}
}

func TestAdmin_MsgHandlerFallback(t *testing.T) {
	t.Run("locator fails, ForwardOrigin has user ID", func(t *testing.T) {
		var sentMessages []string
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				if msg, ok := c.(tbapi.MessageConfig); ok {
					sentMessages = append(sentMessages, msg.Text)
				}
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error { return nil },
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{CheckResults: []spamcheck.Response{
					{Name: "test", Spam: true, Details: "test details"},
				}}
			},
			UpdateSpamFunc: func(msg string) error { return nil },
		}

		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, false // locator fails
			},
		}

		adminHandler := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, adminChatID: 456, superUsers: SuperUsers{"superuser"},
		}

		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 123}, Text: "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:       "user",
				SenderUser: &tbapi.User{ID: 555, UserName: "spammer"},
			},
		}

		err := adminHandler.MsgHandler(tbapi.Update{Message: msg})
		require.NoError(t, err)

		// verify ban, spam update, remove approved all called
		assert.Len(t, botMock.RemoveApprovedUserCalls(), 1)
		assert.Equal(t, int64(555), botMock.RemoveApprovedUserCalls()[0].ID)
		assert.Len(t, botMock.UpdateSpamCalls(), 1)
		assert.Equal(t, "spam message text", botMock.UpdateSpamCalls()[0].Msg)
		assert.Len(t, botMock.OnMessageCalls(), 1)
		assert.True(t, botMock.OnMessageCalls()[0].CheckOnly)

		// verify ban request was made
		assert.GreaterOrEqual(t, len(mockAPI.RequestCalls()), 1, "should make ban request")

		// verify detection results and warning messages sent
		require.Len(t, sentMessages, 2, "should send detection results and fallback warning")
		assert.Contains(t, sentMessages[0], `original detection results for "spammer" (555)`)
		assert.Contains(t, sentMessages[1], "locator fallback")
		assert.Contains(t, sentMessages[1], "manual deletion")
		assert.Contains(t, sentMessages[1], "spammer")
	})

	t.Run("locator fails, hidden user (fwdID=0)", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{}
		botMock := &mocks.BotMock{}
		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, false
			},
		}

		adminHandler := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, adminChatID: 456,
		}

		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 123}, Text: "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:           "hidden_user",
				SenderUserName: "hidden_name",
			},
		}

		err := adminHandler.MsgHandler(tbapi.Update{Message: msg})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")

		// verify no actions were taken
		assert.Empty(t, mockAPI.RequestCalls())
		assert.Empty(t, botMock.UpdateSpamCalls())
	})

	t.Run("locator fails, channel forward (fwdID=0)", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{}
		botMock := &mocks.BotMock{}
		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, false
			},
		}

		adminHandler := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, adminChatID: 456,
		}

		// channel forward - ForwardOrigin exists but no SenderUser, so getForwardUsernameAndID returns 0
		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 123}, Text: "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type: "channel",
			},
		}

		err := adminHandler.MsgHandler(tbapi.Update{Message: msg})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})

	t.Run("locator fails, ForwardOrigin has user ID, dry mode", func(t *testing.T) {
		var sentMessages []string
		mockAPI := &mocks.TbAPIMock{
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				if msg, ok := c.(tbapi.MessageConfig); ok {
					sentMessages = append(sentMessages, msg.Text)
				}
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error { return nil },
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{CheckResults: []spamcheck.Response{
					{Name: "test", Spam: true, Details: "test details"},
				}}
			},
		}

		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, false
			},
		}

		adminHandler := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, adminChatID: 456, dry: true,
		}

		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 123}, Text: "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:       "user",
				SenderUser: &tbapi.User{ID: 555, UserName: "spammer"},
			},
		}

		err := adminHandler.MsgHandler(tbapi.Update{Message: msg})
		require.NoError(t, err)

		// in dry mode: no ban, no spam update
		assert.Empty(t, mockAPI.RequestCalls(), "should not ban in dry mode")
		assert.Empty(t, botMock.UpdateSpamCalls(), "should not update spam in dry mode")

		// detection results and warning still sent
		require.Len(t, sentMessages, 2)
		assert.Contains(t, sentMessages[0], "original detection results")
		assert.Contains(t, sentMessages[1], "locator fallback")
		assert.Contains(t, sentMessages[1], "dry mode")
	})

	t.Run("locator fails, ForwardOrigin has user ID, training mode", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "test"}, nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error { return nil },
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{CheckResults: []spamcheck.Response{
					{Name: "test", Spam: true, Details: "test details"},
				}}
			},
			UpdateSpamFunc: func(msg string) error { return nil },
		}

		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, false
			},
		}

		adminHandler := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, adminChatID: 456, trainingMode: true,
		}

		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 123}, Text: "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:       "user",
				SenderUser: &tbapi.User{ID: 555, UserName: "spammer"},
			},
		}

		err := adminHandler.MsgHandler(tbapi.Update{Message: msg})
		require.NoError(t, err)

		// training mode: UpdateSpam called, ban is a no-op (logged only, no tbAPI.Request)
		assert.Len(t, botMock.UpdateSpamCalls(), 1, "should update spam in training mode")
		assert.Len(t, botMock.RemoveApprovedUserCalls(), 1, "should remove approved user")
		assert.Len(t, botMock.OnMessageCalls(), 1, "should check message")
		assert.Empty(t, mockAPI.RequestCalls(), "training mode ban is a no-op, no request calls")
	})

	t.Run("locator fails, ForwardOrigin has user ID, super-user", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{}
		botMock := &mocks.BotMock{}
		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, false
			},
		}

		adminHandler := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, adminChatID: 456, superUsers: SuperUsers{"superuser"},
		}

		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 123}, Text: "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:       "user",
				SenderUser: &tbapi.User{ID: 555, UserName: "superuser"},
			},
		}

		err := adminHandler.MsgHandler(tbapi.Update{Message: msg})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "super-user")
		assert.Contains(t, err.Error(), "ignored")

		// verify no actions were taken
		assert.Empty(t, mockAPI.RequestCalls())
		assert.Empty(t, botMock.UpdateSpamCalls())
	})

	t.Run("locator fails, ForwardOrigin has user ID, super-user by ID only (no username)", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{}
		botMock := &mocks.BotMock{}
		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{}, false
			},
		}

		adminHandler := admin{
			tbAPI: mockAPI, bot: botMock, locator: locatorMock,
			primChatID: 123, adminChatID: 456, superUsers: SuperUsers{"555"},
		}

		msg := &tbapi.Message{
			MessageID: 789, Chat: tbapi.Chat{ID: 456},
			From: &tbapi.User{UserName: "admin", ID: 123}, Text: "spam message text",
			ForwardOrigin: &tbapi.MessageOrigin{
				Type:       "user",
				SenderUser: &tbapi.User{ID: 555, UserName: ""},
			},
		}

		err := adminHandler.MsgHandler(tbapi.Update{Message: msg})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "super-user")
		assert.Contains(t, err.Error(), "ignored")

		// verify no actions were taken
		assert.Empty(t, mockAPI.RequestCalls())
		assert.Empty(t, botMock.UpdateSpamCalls())
	})
}

func TestAdmin_MsgHandlerChecksTransformedText(t *testing.T) {
	tests := []struct {
		name       string
		locatorHit bool
		msg        tbapi.Message
		expected   string
	}{
		{
			name: "checklist, locator hit", locatorHit: true,
			msg:      tbapi.Message{Checklist: &tbapi.Checklist{Title: "title", Tasks: []tbapi.ChecklistTask{{Text: "task"}}}},
			expected: "title\ntask",
		},
		{
			name: "checklist, locator fallback", locatorHit: false,
			msg:      tbapi.Message{Checklist: &tbapi.Checklist{Title: "title", Tasks: []tbapi.ChecklistTask{{Text: "task"}}}},
			expected: "title\ntask",
		},
		{
			name: "caption-only photo, locator hit", locatorHit: true,
			msg:      tbapi.Message{Photo: []tbapi.PhotoSize{{FileID: "1"}}, Caption: "spam caption"},
			expected: "spam caption",
		},
		{
			name: "caption-only photo, locator fallback", locatorHit: false,
			msg:      tbapi.Message{Photo: []tbapi.PhotoSize{{FileID: "1"}}, Caption: "spam caption"},
			expected: "spam caption",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockAPI := &mocks.TbAPIMock{
				RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) { return &tbapi.APIResponse{Ok: true}, nil },
				SendFunc:    func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{Text: "test"}, nil },
			}
			botMock := &mocks.BotMock{
				RemoveApprovedUserFunc: func(id int64) error { return nil },
				OnMessageFunc:          func(msg bot.Message, checkOnly bool) bot.Response { return bot.Response{} },
				UpdateSpamFunc:         func(msg string) error { return nil },
			}
			locatorMock := &mocks.LocatorMock{
				MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
					return storage.MsgMeta{ChatID: 123, UserID: 888, UserName: "spammer", MsgID: 999}, tt.locatorHit
				},
				SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) { return storage.SpamData{}, true },
			}
			adminHandler := admin{tbAPI: mockAPI, bot: botMock, locator: locatorMock, primChatID: 123, adminChatID: 456}

			msg := tt.msg
			msg.MessageID, msg.Chat, msg.From = 789, tbapi.Chat{ID: 456}, &tbapi.User{UserName: "admin", ID: 123}
			msg.ForwardOrigin = &tbapi.MessageOrigin{Type: "user", SenderUser: &tbapi.User{ID: 555, UserName: "spammer"}}

			require.NoError(t, adminHandler.MsgHandler(tbapi.Update{Message: &msg}))
			require.Len(t, botMock.OnMessageCalls(), 1)
			assert.Equal(t, tt.expected, botMock.OnMessageCalls()[0].Msg.Text)
			assert.True(t, botMock.OnMessageCalls()[0].CheckOnly)
			require.Len(t, botMock.UpdateSpamCalls(), 1)
			assert.Equal(t, tt.expected, botMock.UpdateSpamCalls()[0].Msg)
		})
	}
}

func TestAdmin_DirectSpamReport_ImageOnly(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
	}

	botMock := &mocks.BotMock{
		RemoveApprovedUserFunc: func(id int64) error {
			return nil
		},
		OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{
				CheckResults: []spamcheck.Response{
					{Name: "image-spam", Spam: true, Details: "First message with image"},
				},
			}
		},
		UpdateSpamFunc: func(msg string) error {
			if msg == "" {
				return fmt.Errorf("can't update spam samples: message can't be empty")
			}
			return nil
		},
	}

	locatorMock := &mocks.LocatorMock{}

	adm := &admin{
		tbAPI:       mockAPI,
		bot:         botMock,
		primChatID:  123,
		adminChatID: 456,
		locator:     locatorMock,
		superUsers:  SuperUsers{},
	}

	update := tbapi.Update{
		Message: &tbapi.Message{
			MessageID: 789,
			Chat:      tbapi.Chat{ID: 123},
			Text:      "/spam",
			From:      &tbapi.User{UserName: "admin", ID: 111},
			ReplyToMessage: &tbapi.Message{
				MessageID: 999,
				From:      &tbapi.User{ID: 666, UserName: "spammer"},
				Text:      "",
				Photo:     []tbapi.PhotoSize{{FileID: "photo123"}},
			},
		},
	}

	err := adm.directReport(update, true)
	require.NoError(t, err, "Should handle image-only spam without error")

	assert.Len(t, botMock.RemoveApprovedUserCalls(), 1, "Should remove user from approved list")
	assert.Equal(t, int64(666), botMock.RemoveApprovedUserCalls()[0].ID)

	assert.Len(t, mockAPI.SendCalls(), 1, "Should send detection results to admin")

	assert.GreaterOrEqual(t, len(mockAPI.RequestCalls()), 2, "Should delete message and ban user")

	assert.Empty(t, botMock.UpdateSpamCalls(), "Should not update spam samples for empty messages")
}

func TestAdmin_DirectSpamReport_QuoteHandling(t *testing.T) {
	setup := func() (*mocks.TbAPIMock, *mocks.BotMock, *admin) {
		mockAPI := &mocks.TbAPIMock{
			SendFunc:    func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil },
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) { return &tbapi.APIResponse{Ok: true}, nil },
		}
		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error { return nil },
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{CheckResults: []spamcheck.Response{{Name: "test", Spam: true, Details: "spam"}}}
			},
			UpdateSpamFunc: func(msg string) error { return nil },
		}
		adm := &admin{
			tbAPI: mockAPI, bot: botMock, primChatID: 123, adminChatID: 456,
			locator: &mocks.LocatorMock{}, superUsers: SuperUsers{},
		}
		return mockAPI, botMock, adm
	}

	t.Run("message with quote text", func(t *testing.T) {
		_, botMock, adm := setup()
		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789, Chat: tbapi.Chat{ID: 123}, Text: "/spam",
				From: &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID: 999, From: &tbapi.User{ID: 666, UserName: "spammer"},
					Text:  "Thank you",
					Quote: &tbapi.TextQuote{Text: "Buy cheap stuff at spam.com"},
				},
			},
		}
		err := adm.directReport(update, true)
		require.NoError(t, err)
		require.Len(t, botMock.UpdateSpamCalls(), 1)
		assert.Equal(t, "Thank you\nBuy cheap stuff at spam.com", botMock.UpdateSpamCalls()[0].Msg)
		require.Len(t, botMock.OnMessageCalls(), 1)
		// diagnostic gets authored text and quote separately so its checks match the live path
		assert.Equal(t, "Thank you", botMock.OnMessageCalls()[0].Msg.Text)
		assert.Equal(t, "Buy cheap stuff at spam.com", botMock.OnMessageCalls()[0].Msg.Quote)
	})

	t.Run("message with empty quote text", func(t *testing.T) {
		_, botMock, adm := setup()
		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789, Chat: tbapi.Chat{ID: 123}, Text: "/spam",
				From: &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID: 999, From: &tbapi.User{ID: 666, UserName: "spammer"},
					Text:  "some text",
					Quote: &tbapi.TextQuote{Text: ""},
				},
			},
		}
		err := adm.directReport(update, true)
		require.NoError(t, err)
		require.Len(t, botMock.UpdateSpamCalls(), 1)
		assert.Equal(t, "some text", botMock.UpdateSpamCalls()[0].Msg)
	})

	t.Run("message without quote", func(t *testing.T) {
		_, botMock, adm := setup()
		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789, Chat: tbapi.Chat{ID: 123}, Text: "/spam",
				From: &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID: 999, From: &tbapi.User{ID: 666, UserName: "spammer"},
					Text: "plain spam text",
				},
			},
		}
		err := adm.directReport(update, true)
		require.NoError(t, err)
		require.Len(t, botMock.UpdateSpamCalls(), 1)
		assert.Equal(t, "plain spam text", botMock.UpdateSpamCalls()[0].Msg)
	})

	t.Run("empty text with quote present uses transform fallback plus quote", func(t *testing.T) {
		_, botMock, adm := setup()
		update := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789, Chat: tbapi.Chat{ID: 123}, Text: "/spam",
				From: &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID: 999, From: &tbapi.User{ID: 666, UserName: "spammer"},
					Text:    "",
					Caption: "image caption",
					Photo:   []tbapi.PhotoSize{{FileID: "photo123"}},
					Quote:   &tbapi.TextQuote{Text: "quoted spam content"},
				},
			},
		}
		err := adm.directReport(update, true)
		require.NoError(t, err)
		require.Len(t, botMock.UpdateSpamCalls(), 1)
		assert.Equal(t, "image caption\nquoted spam content", botMock.UpdateSpamCalls()[0].Msg)
	})
}

func TestAdmin_DirectReportWithAggressiveCleanup(t *testing.T) {
	// setup helper function for aggressive cleanup tests
	setupAggressiveCleanupTest := func(aggressiveCleanup bool, dry bool, messageIDs []int) (*mocks.TbAPIMock, *mocks.LocatorMock, *admin) {
		mockAPI := &mocks.TbAPIMock{
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
		}

		botMock := &mocks.BotMock{
			OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{
					Send:        true,
					BanInterval: bot.PermanentBanDuration,
					CheckResults: []spamcheck.Response{
						{Name: "test", Spam: true, Details: "spam detected"},
					},
				}
			},
			RemoveApprovedUserFunc: func(id int64) error {
				return nil
			},
			UpdateSpamFunc: func(msg string) error {
				return nil
			},
		}

		locatorMock := &mocks.LocatorMock{
			GetUserMessageIDsFunc: func(ctx context.Context, userID int64, limit int) ([]int, error) {
				return messageIDs, nil
			},
		}

		adm := &admin{
			tbAPI:                  mockAPI,
			bot:                    botMock,
			primChatID:             123,
			adminChatID:            456,
			locator:                locatorMock,
			superUsers:             SuperUsers{},
			aggressiveCleanup:      aggressiveCleanup,
			aggressiveCleanupLimit: 100,
			dry:                    dry,
		}

		return mockAPI, locatorMock, adm
	}

	// helper to create test update
	createSpamReportUpdate := func() tbapi.Update {
		return tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 789,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "/spam",
				From:      &tbapi.User{UserName: "admin", ID: 111},
				ReplyToMessage: &tbapi.Message{
					MessageID: 999,
					From:      &tbapi.User{ID: 666, UserName: "spammer"},
					Text:      "spam message",
				},
			},
		}
	}

	t.Run("aggressive cleanup enabled", func(t *testing.T) {
		mockAPI, locatorMock, adm := setupAggressiveCleanupTest(true, false, []int{100, 101, 102})
		update := createSpamReportUpdate()

		err := adm.directReport(update, true)
		require.NoError(t, err)

		// wait for async cleanup goroutine to complete
		time.Sleep(200 * time.Millisecond)

		// verify GetUserMessageIDs was called
		assert.Len(t, locatorMock.GetUserMessageIDsCalls(), 1)
		assert.Equal(t, int64(666), locatorMock.GetUserMessageIDsCalls()[0].UserID)
		assert.Equal(t, 100, locatorMock.GetUserMessageIDsCalls()[0].Limit)

		// verify deletion messages were sent (2 for original+admin messages, 3 for aggressive cleanup)
		requestCalls := mockAPI.RequestCalls()
		deleteCount := 0
		for _, call := range requestCalls {
			if _, ok := call.C.(tbapi.DeleteMessageConfig); ok {
				deleteCount++
			}
		}
		assert.Equal(t, 5, deleteCount, "Should delete original + admin messages and 3 additional messages")

		// verify notification was sent with correct format
		sendCalls := mockAPI.SendCalls()
		foundNotification := false
		var notificationMsg string
		for _, call := range sendCalls {
			if msg, ok := call.C.(tbapi.MessageConfig); ok {
				if strings.Contains(msg.Text, "deleted 3 messages from spammer") {
					foundNotification = true
					notificationMsg = msg.Text
					break
				}
			}
		}
		assert.True(t, foundNotification, "Should send notification about deleted messages")
		assert.Contains(t, notificationMsg, "deleted 3 messages from spammer \"spammer\" (666)", "Notification should include username and ID")
	})

	t.Run("aggressive cleanup disabled", func(t *testing.T) {
		mockAPI, locatorMock, adm := setupAggressiveCleanupTest(false, false, []int{})
		update := createSpamReportUpdate()

		err := adm.directReport(update, true)
		require.NoError(t, err)

		// verify GetUserMessageIDs was NOT called
		assert.Empty(t, locatorMock.GetUserMessageIDsCalls())

		// verify only original and admin messages were deleted (no aggressive cleanup)
		requestCalls := mockAPI.RequestCalls()
		deleteCount := 0
		for _, call := range requestCalls {
			if _, ok := call.C.(tbapi.DeleteMessageConfig); ok {
				deleteCount++
			}
		}
		assert.Equal(t, 2, deleteCount, "Should only delete original and admin messages")
	})

	t.Run("aggressive cleanup in dry mode", func(t *testing.T) {
		_, locatorMock, adm := setupAggressiveCleanupTest(true, true, []int{})
		update := createSpamReportUpdate()

		err := adm.directReport(update, false)
		require.NoError(t, err)

		// verify GetUserMessageIDs was NOT called in dry mode
		assert.Empty(t, locatorMock.GetUserMessageIDsCalls())
	})

	t.Run("aggressive cleanup skips linked channel post", func(t *testing.T) {
		_, locatorMock, adm := setupAggressiveCleanupTest(true, false, []int{100, 101, 102})
		adm.linkedChannelID = -1001234567890
		update := createSpamReportUpdate()
		update.Message.ReplyToMessage.From = &tbapi.User{ID: 136817688, UserName: "Channel_Bot"}
		update.Message.ReplyToMessage.SenderChat = &tbapi.Chat{ID: -1001234567890, UserName: "linked_channel", Type: "channel"}

		err := adm.directReport(update, true)
		require.NoError(t, err)

		// wait for a cleanup goroutine, if one was started
		time.Sleep(200 * time.Millisecond)

		// deleting every message of the linked channel would wipe the channel posts from the discussion group
		assert.Empty(t, locatorMock.GetUserMessageIDsCalls())
	})
}

func TestAdmin_DeleteUserMessages(t *testing.T) {
	t.Run("successful deletion", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				// simulate successful deletion
				return &tbapi.APIResponse{Ok: true}, nil
			},
		}

		locatorMock := &mocks.LocatorMock{
			GetUserMessageIDsFunc: func(ctx context.Context, userID int64, limit int) ([]int, error) {
				assert.Equal(t, int64(666), userID)
				assert.Equal(t, 100, limit)
				return []int{101, 102, 103}, nil
			},
		}

		adm := &admin{
			tbAPI:                  mockAPI,
			locator:                locatorMock,
			primChatID:             123456789,
			aggressiveCleanupLimit: 100,
		}

		deleted, err := adm.deleteUserMessages(666)
		require.NoError(t, err)
		assert.Equal(t, 3, deleted)

		// verify all messages were attempted to be deleted
		requestCalls := mockAPI.RequestCalls()
		assert.Len(t, requestCalls, 3)
		for i, call := range requestCalls {
			deleteConfig, ok := call.C.(tbapi.DeleteMessageConfig)
			require.True(t, ok)
			assert.Equal(t, 101+i, deleteConfig.MessageID)
			assert.Equal(t, int64(123456789), deleteConfig.ChatID)
		}
	})

	t.Run("locator error", func(t *testing.T) {
		locatorMock := &mocks.LocatorMock{
			GetUserMessageIDsFunc: func(ctx context.Context, userID int64, limit int) ([]int, error) {
				return nil, fmt.Errorf("database error")
			},
		}

		adm := &admin{
			locator:                locatorMock,
			aggressiveCleanupLimit: 100,
		}

		deleted, err := adm.deleteUserMessages(666)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to get user messages")
		assert.Equal(t, 0, deleted)
	})

	t.Run("partial deletion success", func(t *testing.T) {
		callCount := 0
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				callCount++
				// fail on second message
				if callCount == 2 {
					return nil, fmt.Errorf("message already deleted")
				}
				return &tbapi.APIResponse{Ok: true}, nil
			},
		}

		locatorMock := &mocks.LocatorMock{
			GetUserMessageIDsFunc: func(ctx context.Context, userID int64, limit int) ([]int, error) {
				return []int{201, 202, 203}, nil
			},
		}

		adm := &admin{
			tbAPI:                  mockAPI,
			locator:                locatorMock,
			primChatID:             123456789,
			aggressiveCleanupLimit: 100,
		}

		deleted, err := adm.deleteUserMessages(666)
		require.NoError(t, err)
		assert.Equal(t, 2, deleted) // only 2 successful deletions

		// verify all 3 were attempted
		assert.Len(t, mockAPI.RequestCalls(), 3)
	})

	t.Run("too many consecutive failures", func(t *testing.T) {
		failCount := 0
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				failCount++
				return nil, fmt.Errorf("failed to delete")
			},
		}

		locatorMock := &mocks.LocatorMock{
			GetUserMessageIDsFunc: func(ctx context.Context, userID int64, limit int) ([]int, error) {
				return []int{301, 302, 303, 304, 305, 306, 307}, nil
			},
		}

		adm := &admin{
			tbAPI:                  mockAPI,
			locator:                locatorMock,
			primChatID:             123456789,
			aggressiveCleanupLimit: 100,
		}

		deleted, err := adm.deleteUserMessages(666)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "stopped after 5 consecutive failures")
		assert.Equal(t, 0, deleted)
		assert.Len(t, mockAPI.RequestCalls(), 5) // stopped after 5 failures
	})

	t.Run("empty message list", func(t *testing.T) {
		locatorMock := &mocks.LocatorMock{
			GetUserMessageIDsFunc: func(ctx context.Context, userID int64, limit int) ([]int, error) {
				return []int{}, nil
			},
		}

		adm := &admin{
			locator:                locatorMock,
			aggressiveCleanupLimit: 100,
		}

		deleted, err := adm.deleteUserMessages(666)
		require.NoError(t, err)
		assert.Equal(t, 0, deleted)
	})
}

func TestAdmin_isOwnChatSender(t *testing.T) {
	tests := []struct {
		name            string
		linkedChannelID int64
		senderChatID    int64
		want            bool
	}{
		{name: "group itself", linkedChannelID: -1001234567890, senderChatID: 123, want: true},
		{name: "linked channel", linkedChannelID: -1001234567890, senderChatID: -1001234567890, want: true},
		{name: "other channel", linkedChannelID: -1001234567890, senderChatID: -1009999999999, want: false},
		{name: "other channel, no linked channel", linkedChannelID: 0, senderChatID: -1009999999999, want: false},
		{name: "no sender chat, no linked channel", linkedChannelID: 0, senderChatID: 0, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adm := &admin{primChatID: 123, linkedChannelID: tt.linkedChannelID}
			assert.Equal(t, tt.want, adm.isOwnChatSender(tt.senderChatID))
		})
	}
}

func TestAdmin_channelDisplayName(t *testing.T) {
	adm := &admin{}

	tests := []struct {
		name     string
		chat     *tbapi.Chat
		expected string
	}{
		{name: "nil chat", chat: nil, expected: ""},
		{name: "username set", chat: &tbapi.Chat{ID: 123, UserName: "mychannel", Title: "My Channel"}, expected: "mychannel"},
		{name: "title only", chat: &tbapi.Chat{ID: 123, Title: "My Channel"}, expected: "My Channel"},
		{name: "neither username nor title", chat: &tbapi.Chat{ID: 123}, expected: "channel_123"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, adm.channelDisplayName(tt.chat))
		})
	}
}

func TestAdmin_ReportUserBan(t *testing.T) {
	user := bot.User{ID: 42, Username: "spammer"}
	tests := []struct {
		name     string
		training bool
		dry      bool
		softBan  bool
		user     *bot.User
		cause    string
		want     string
		label    string
	}{
		{name: "reaction", cause: "reaction spammer",
			want: "permanently banned @spammer (42) reaction spammer", label: "@spammer (42)"},
		{name: "join", cause: "on join by lua-names, lua-premium",
			want: "permanently banned @spammer (42) on join by lua-names, lua-premium", label: "@spammer (42)"},
		{name: "join keeps cause literal", cause: "on join by lua-bad_names",
			want: "permanently banned @spammer (42) on join by lua-bad_names", label: "@spammer (42)"},
		{name: "training", training: true, softBan: true, cause: "on join by lua-names",
			want: "[training] would have permanently banned @spammer (42) on join by lua-names", label: "@spammer (42)"},
		{name: "dry", dry: true, softBan: true, cause: "reaction spammer",
			want: "[dry run] would have permanently banned @spammer (42) reaction spammer", label: "@spammer (42)"},
		{name: "soft-ban join", softBan: true, cause: "on join by lua-names",
			want: "restricted @spammer (42) on join by lua-names", label: "@spammer (42)"},
		{name: "soft-ban reaction", softBan: true, cause: "reaction spammer",
			want: "restricted @spammer (42) reaction spammer", label: "@spammer (42)"},
		{name: "display name with closing bracket", user: &bot.User{ID: 7, DisplayName: "Shop] 24/7"}, cause: "on join by lua-names",
			want: "permanently banned Shop] 24/7 (7) on join by lua-names", label: "Shop] 24/7 (7)"},
		{name: "markdown link in display name stays text", user: &bot.User{ID: 7, DisplayName: "Admin](https://scam.example)"},
			cause: "on join by lua-names", want: "permanently banned Admin](https://scam.example) (7) on join by lua-names",
			label: "Admin](https://scam.example) (7)"},
		{name: "username with underscore", user: &bot.User{ID: 8, Username: "spam_bot"},
			cause: "reaction spammer", want: "permanently banned @spam_bot (8) reaction spammer", label: "@spam_bot (8)"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			user := user
			if tc.user != nil {
				user = *tc.user
			}
			mockAPI := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil }}
			adm := &admin{tbAPI: mockAPI, adminChatID: 999, primChatID: 123, trainingMode: tc.training, dry: tc.dry,
				softBan: tc.softBan}

			adm.ReportUserBan(user.String(), user, tc.cause)

			require.Len(t, mockAPI.SendCalls(), 1)
			sent, ok := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
			require.True(t, ok)
			assert.Equal(t, int64(999), sent.ChatID)
			assert.Equal(t, tc.want, sent.Text)
			assert.Empty(t, sent.ParseMode)
			assert.Equal(t, []tbapi.MessageEntity{
				{Type: "bold", Offset: 0, Length: len(tc.want)},
				{Type: "text_link", Offset: strings.Index(tc.want, tc.label), Length: len(tc.label),
					URL: fmt.Sprintf("tg://user?id=%d", user.ID)},
			}, sent.Entities)

			markup, ok := sent.ReplyMarkup.(tbapi.InlineKeyboardMarkup)
			require.True(t, ok)
			require.Len(t, markup.InlineKeyboard, 1)
			require.Len(t, markup.InlineKeyboard[0], 2)
			assert.Equal(t, fmt.Sprintf("?%d:0", user.ID), *markup.InlineKeyboard[0][0].CallbackData)
			assert.Equal(t, fmt.Sprintf("!%d:0", user.ID), *markup.InlineKeyboard[0][1].CallbackData)
		})
	}
}

func TestAdmin_UnbanJoinNotification(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		SendFunc:    func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil },
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) { return &tbapi.APIResponse{Ok: true}, nil },
	}
	botMock := &mocks.BotMock{
		UpdateHamFunc:       func(msg string) error { return nil },
		AddApprovedUserFunc: func(id int64, name string) error { return nil },
	}
	locatorMock := &mocks.LocatorMock{
		SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) { return storage.SpamData{}, false },
	}
	adm := &admin{tbAPI: mockAPI, bot: botMock, locator: locatorMock, primChatID: 123, adminChatID: 456, softBan: true}

	// rendered (markdown-stripped) soft-ban join notification as telegram returns it on callback
	query := &tbapi.CallbackQuery{
		ID:   "cb",
		Data: "42:0",
		Message: &tbapi.Message{MessageID: 789, Chat: tbapi.Chat{ID: 456},
			Text: "restricted @spammer (42) on join by lua-names", From: &tbapi.User{UserName: "bot"}},
		From: &tbapi.User{UserName: "admin", ID: 111},
	}

	require.NoError(t, adm.callbackUnbanConfirmed(query))

	assert.Empty(t, botMock.UpdateHamCalls(), "join notification text must not become a ham sample")
	require.Len(t, botMock.AddApprovedUserCalls(), 1)
	assert.Equal(t, int64(42), botMock.AddApprovedUserCalls()[0].ID)
	assert.Equal(t, "@spammer", botMock.AddApprovedUserCalls()[0].Name)
}

func TestAdmin_unbanSoftBanLiftsAllPermissions(t *testing.T) {
	// regression: a soft-ban unban omitted five permissions, so polls, reactions and previews stayed off
	mockAPI := &mocks.TbAPIMock{
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) { return &tbapi.APIResponse{Ok: true}, nil },
	}
	adm := &admin{tbAPI: mockAPI, primChatID: 123, softBan: true}

	require.NoError(t, adm.unban(42))

	require.Len(t, mockAPI.RequestCalls(), 1)
	cfg, ok := mockAPI.RequestCalls()[0].C.(tbapi.RestrictChatMemberConfig)
	require.True(t, ok, "soft-ban unban must send RestrictChatMemberConfig")
	assert.Equal(t, int64(42), cfg.UserID)
	assert.Equal(t, int64(123), cfg.ChatID)
	require.NotNil(t, cfg.Permissions)
	perms := reflect.ValueOf(*cfg.Permissions)
	for i := range perms.NumField() {
		assert.True(t, perms.Field(i).Bool(), "permission %s must be granted", perms.Type().Field(i).Name)
	}
}

func TestAdmin_sendWithUnbanMarkupMigrationHint(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
		return tbapi.Message{}, &tbapi.Error{Code: 400, Message: "Bad Request: group chat was upgraded to a supergroup chat",
			MigrateToChatID: -1001432162429}
	}}
	adm := admin{tbAPI: mockAPI, adminChatID: -403767890}
	e := &entityText{}
	e.plain("banned")
	err := adm.sendWithUnbanMarkup(e, bot.User{ID: 42, Username: "spammer"}, 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "group chat was upgraded to a supergroup chat, new chat id is -1001432162429")
}

func TestAdmin_ModerationOutcome(t *testing.T) {
	const spamText = "buy crypto https://spam.example"

	type env struct {
		adm    *admin
		events *[]string
		bot    *mocks.BotMock
	}
	newEnv := func(t *testing.T, sampleErr, deleteErr, banErr error, locatorFound bool, senderID int64) env {
		t.Helper()
		var events []string
		mockAPI := &mocks.TbAPIMock{
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				if m, ok := c.(tbapi.MessageConfig); ok {
					events = append(events, "send: "+m.Text)
				}
				return tbapi.Message{}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				switch v := c.(type) {
				case tbapi.DeleteMessageConfig:
					events = append(events, fmt.Sprintf("delete: %d", v.MessageID))
					if v.MessageID == 999 && deleteErr != nil {
						return nil, deleteErr
					}
				case tbapi.BanChatMemberConfig:
					events = append(events, fmt.Sprintf("ban: %d", v.UserID))
					if banErr != nil {
						return nil, banErr
					}
				}
				return &tbapi.APIResponse{Ok: true}, nil
			},
		}
		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error { return nil },
			OnMessageFunc:          func(msg bot.Message, checkOnly bool) bot.Response { return bot.Response{} },
			UpdateSpamFunc:         func(msg string) error { return sampleErr },
		}
		locatorMock := &mocks.LocatorMock{
			MessageFunc: func(ctx context.Context, msg string) (storage.MsgMeta, bool) {
				return storage.MsgMeta{ChatID: 123, UserID: senderID, UserName: "spammer", MsgID: 999}, locatorFound
			},
		}
		adm := &admin{tbAPI: mockAPI, bot: botMock, primChatID: 123, adminChatID: 456, locator: locatorMock,
			superUsers: SuperUsers{}}
		return env{adm: adm, events: &events, bot: botMock}
	}
	replyUpdate := func(ownChat bool) tbapi.Update {
		orig := &tbapi.Message{MessageID: 999, From: &tbapi.User{ID: 666, UserName: "spammer"}, Text: spamText}
		if ownChat {
			orig.SenderChat = &tbapi.Chat{ID: 123}
		}
		return tbapi.Update{Message: &tbapi.Message{MessageID: 789, Chat: tbapi.Chat{ID: 123}, Text: "/spam",
			From: &tbapi.User{UserName: "admin", ID: 111}, ReplyToMessage: orig}}
	}
	forwardUpdate := tbapi.Update{Message: &tbapi.Message{MessageID: 789, Chat: tbapi.Chat{ID: 456}, Text: spamText,
		From:          &tbapi.User{UserName: "admin", ID: 111},
		ForwardOrigin: &tbapi.MessageOrigin{Type: "user", SenderUser: &tbapi.User{ID: 666, UserName: "spammer"}}}}
	readOnly := fmt.Errorf("attempt to write a readonly database (8)")
	rejected := fmt.Errorf("telegram rejected the request")

	tests := []struct {
		name                 string
		forward, found       bool
		ownChat              bool
		dry, training        bool
		sampleErr, delErr    error
		banErr               error
		wantEvents           []string
		wantOutcome, wantErr string
	}{
		{name: "reply, sample save fails", sampleErr: readOnly,
			wantEvents:  []string{"delete: 999", "delete: 789", "ban: 666"},
			wantOutcome: `the user banned by "admin" and message deleted`, wantErr: "failed to update spam samples"},
		{name: "reply, delete rejected", delErr: rejected,
			wantEvents:  []string{"delete: 999", "delete: 789", "ban: 666"},
			wantOutcome: `requested by "admin": message not deleted, user banned`, wantErr: "failed to delete message 999"},
		{name: "reply, ban rejected", banErr: rejected,
			wantEvents:  []string{"delete: 999", "delete: 789", "ban: 666"},
			wantOutcome: `requested by "admin": message deleted, user not banned`, wantErr: "failed to ban user 666"},
		{name: "reply from own chat, delete rejected", ownChat: true, delErr: rejected,
			wantEvents:  []string{"delete: 999", "delete: 789"},
			wantOutcome: `requested by "admin": message not deleted, ban skipped for the group or its linked channel`,
			wantErr:     "failed to delete message 999"},
		{name: "forward, sample save fails", forward: true, found: true, sampleErr: readOnly,
			wantEvents:  []string{"delete: 999", "ban: 666"},
			wantOutcome: "the user banned and message deleted", wantErr: "failed to update spam samples"},
		{name: "forward, delete and ban rejected", forward: true, found: true, delErr: rejected, banErr: rejected,
			wantEvents:  []string{"delete: 999", "ban: 666"},
			wantOutcome: "message not deleted, user not banned", wantErr: "failed to ban user 666"},
		{name: "forward from own chat, delete rejected", forward: true, found: true, ownChat: true, delErr: rejected,
			wantEvents:  []string{"delete: 999"},
			wantOutcome: "message not deleted, ban skipped for the group or its linked channel",
			wantErr:     "failed to delete message 999"},
		{name: "forward fallback, sample save fails", forward: true, sampleErr: readOnly,
			wantEvents:  []string{"ban: 666"},
			wantOutcome: "the user banned", wantErr: "failed to update spam samples"},
		{name: "forward fallback, ban rejected", forward: true, banErr: rejected,
			wantEvents:  []string{"ban: 666"},
			wantOutcome: "the user not banned", wantErr: "failed to ban user 666"},
		{name: "reply, dry", dry: true,
			wantOutcome: `[dry run] requested by "admin": message would have been deleted, user would have been banned`},
		{name: "reply, dry takes precedence over training", dry: true, training: true,
			wantOutcome: `[dry run] requested by "admin": message would have been deleted, user would have been banned`},
		{name: "reply from own chat, dry", ownChat: true, dry: true,
			wantOutcome: `[dry run] requested by "admin": message would have been deleted, ban skipped for the group or its linked channel`},
		{name: "reply, training", training: true, wantEvents: []string{"delete: 999", "delete: 789"},
			wantOutcome: `[training] requested by "admin": message deleted, user would have been banned`},
		{name: "reply, training, delete rejected", training: true, delErr: rejected,
			wantEvents:  []string{"delete: 999", "delete: 789"},
			wantOutcome: `[training] requested by "admin": message not deleted, user would have been banned`,
			wantErr:     "failed to delete message 999"},
		{name: "forward, dry", forward: true, found: true, dry: true,
			wantOutcome: "[dry run] message would have been deleted, user would have been banned"},
		{name: "forward, training", forward: true, found: true, training: true, wantEvents: []string{"delete: 999"},
			wantOutcome: "[training] message deleted, user would have been banned"},
		{name: "forward from own chat, training", forward: true, found: true, ownChat: true, training: true,
			wantEvents:  []string{"delete: 999"},
			wantOutcome: "[training] message deleted, ban skipped for the group or its linked channel"},
		{name: "forward fallback, dry", forward: true, dry: true, wantOutcome: "[dry run] user would have been banned"},
		{name: "forward fallback, training", forward: true, training: true,
			wantOutcome: "[training] user would have been banned"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			senderID := int64(666)
			if tt.ownChat {
				senderID = 123
			}
			e := newEnv(t, tt.sampleErr, tt.delErr, tt.banErr, tt.found, senderID)
			e.adm.dry, e.adm.trainingMode = tt.dry, tt.training
			var err error
			if tt.forward {
				err = e.adm.MsgHandler(forwardUpdate)
			} else {
				err = e.adm.directReport(replyUpdate(tt.ownChat), true)
			}
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.NotContains(t, err.Error(), spamText)
			}
			if tt.dry {
				assert.Empty(t, e.bot.UpdateSpamCalls())
			} else {
				require.Len(t, e.bot.UpdateSpamCalls(), 1)
			}

			var actions []string
			noticeAt, lastAction := -1, -1
			for i, ev := range *e.events {
				if strings.HasPrefix(ev, "send: ") {
					if noticeAt < 0 {
						noticeAt = i
					}
					continue
				}
				actions = append(actions, ev)
				lastAction = i
			}
			assert.Equal(t, tt.wantEvents, actions)
			require.GreaterOrEqual(t, noticeAt, 0, "detection notice must be sent")
			assert.Greater(t, noticeAt, lastAction, "notice must follow the delete and ban attempts")
			assert.Contains(t, (*e.events)[noticeAt], tt.wantOutcome)
			if tt.forward && !tt.found {
				assert.Contains(t, (*e.events)[len(*e.events)-1], "needs manual deletion")
			}
		})
	}
}

func TestAdmin_CallbackUnbanConfirmed_UnbanMessageForUser(t *testing.T) {
	cases := []struct {
		name          string
		wantSent      bool
		wantLabel     string // won't be checked unless wantSent is true
		userID        int64
		banMsg        string // the one in the callback, i.e. what admin sees in the admin chat
		usernameLabel string
		unbanMsg      string
		trainingMode  bool
		dry           bool
	}{
		{
			name:          "message sent with username as unbanMsg is present",
			wantSent:      true,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with username as unbanMsg is present but username label is not default",
			wantSent:      true,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "Subscriber",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with username as unbanMsg is present but username label is empty",
			wantSent:      true,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with username when another username is present in the ban message body",
			wantSent:      true,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\n@spammer_id (123)",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with username when another username is present in the body in another format",
			wantSent:      true,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\n[channelname](https://t.me/channelname)",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with username in the plain format",
			wantSent:      true,
			wantLabel:     "john_doe",
			userID:        1,
			banMsg:        "permanently banned {%d john_doe John Doe}\n\nsomewhere",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with username when username is in the plain format and another username is present in another format",
			wantSent:      true,
			wantLabel:     "john_doe",
			userID:        1,
			banMsg:        "permanently banned {%d john_doe John Doe}\n\n[channelname](https://t.me/channelname)",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with username when another username is in the markdown format",
			wantSent:      true,
			wantLabel:     "john_doe",
			userID:        1,
			banMsg:        "permanently banned [john_doe](https://t.me/channelname)\n\nsomething %d",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with multiword non-username name when no username is available",
			wantSent:      true,
			wantLabel:     "John Doe",
			userID:        1,
			banMsg:        "permanently banned John Doe (%d)\n\nsomewhere",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with non-latin display name",
			wantSent:      true,
			wantLabel:     "Иван Петров 🚀",
			userID:        1,
			banMsg:        "permanently banned Иван Петров 🚀 (%d)\n\nsomewhere",
			usernameLabel: "User",
			unbanMsg:      "Извините",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with multiword non username name when no username is available and another username is in the ban message",
			wantSent:      true,
			wantLabel:     "John Doe",
			userID:        1,
			banMsg:        "permanently banned John Doe (%d)\n\n@spammer_id (123)",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with placeholder",
			wantSent:      true,
			wantLabel:     "User",
			userID:        1,
			banMsg:        "permanently banned id:%d\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with another placeholder",
			wantSent:      true,
			wantLabel:     "Subscriber",
			userID:        1,
			banMsg:        "permanently banned id:%d\n\nsomething",
			usernameLabel: "Subscriber",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with the most default placeholder",
			wantSent:      true,
			wantLabel:     "User",
			userID:        1,
			banMsg:        "permanently banned id:%d\n\nsomething",
			usernameLabel: "",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with the default placeholder when another username is present in the ban message body",
			wantSent:      true,
			wantLabel:     "User",
			userID:        1,
			banMsg:        "permanently banned id:%d\n\n@spammer_id (123)",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "message sent with the default placeholder when another username is present in another format",
			wantSent:      true,
			wantLabel:     "User",
			userID:        1,
			banMsg:        "permanently banned id:%d\n\n[channelname](https://t.me/channelname)",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "no message sent because no unbanMsg",
			wantSent:      false,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "no message sent because negative user ID (channel)",
			wantSent:      false,
			wantLabel:     "",
			userID:        -1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "no message sent because negative user ID and no unbanMsg",
			wantSent:      false,
			wantLabel:     "",
			userID:        -1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "",
			trainingMode:  false,
			dry:           false,
		},
		{
			name:          "no message sent because training mode",
			wantSent:      false,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  true,
			dry:           false,
		},
		{
			name:          "no message sent because training mode and no unbanMsg",
			wantSent:      false,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "",
			trainingMode:  true,
			dry:           false,
		},
		{
			name:          "no message sent because dry mode",
			wantSent:      false,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  false,
			dry:           true,
		},
		{
			name:          "no message sent because dry mode and no unbanMsg",
			wantSent:      false,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "",
			trainingMode:  false,
			dry:           true,
		},
		{
			name:          "no message sent because dry and training modes",
			wantSent:      false,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "Sorry",
			trainingMode:  true,
			dry:           true,
		},
		{
			name:          "no message sent because dry and training modes and no unbanMsg",
			wantSent:      false,
			wantLabel:     "@john_doe",
			userID:        1,
			banMsg:        "permanently banned @john_doe (%d)\n\nsomething",
			usernameLabel: "User",
			unbanMsg:      "",
			trainingMode:  true,
			dry:           true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI := &mocks.TbAPIMock{
				SendFunc:    func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil },
				RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) { return &tbapi.APIResponse{Ok: true}, nil },
			}
			adm := &admin{
				tbAPI: mockAPI,
				bot: &mocks.BotMock{
					UpdateHamFunc:       func(msg string) error { return nil },
					AddApprovedUserFunc: func(id int64, name string) error { return nil },
				},
				locator: &mocks.LocatorMock{
					SpamFunc: func(ctx context.Context, userID int64) (storage.SpamData, bool) {
						return storage.SpamData{}, false
					},
				},
				primChatID:    12345,
				usernameLabel: tc.usernameLabel,
				unbanMsg:      tc.unbanMsg,
				trainingMode:  tc.trainingMode,
				dry:           tc.dry,
			}

			query := &tbapi.CallbackQuery{
				ID:   "cbid",
				Data: fmt.Sprintf("%d:0", tc.userID),
				Message: &tbapi.Message{
					MessageID: 2,
					Chat:      tbapi.Chat{ID: 999},
					Text:      fmt.Sprintf(tc.banMsg, tc.userID),
					From:      &tbapi.User{UserName: "bot"},
				},
				From: &tbapi.User{UserName: "admin1", ID: 2},
			}

			require.NoError(t, adm.callbackUnbanConfirmed(query))
			sent := mockAPI.SendCalls()

			msgs := []tbapi.MessageConfig{}
			for _, call := range sent {
				if mc, ok := call.C.(tbapi.MessageConfig); ok && mc.ChatID == 12345 {
					msgs = append(msgs, mc)
				}
			}

			if tc.wantSent {
				require.Len(t, msgs, 1, "expect only the unban message sent to the group")

				msg := msgs[0]
				require.Equal(t, tc.wantLabel+"\n"+tc.unbanMsg, msg.Text)
				link := textLink(msg.Text, tc.wantLabel, fmt.Sprintf("tg://user?id=%d", tc.userID))
				require.Equal(t, []tbapi.MessageEntity{link}, msg.Entities)
			} else {
				require.Empty(t, msgs, "expect no messages sent to the group")
			}
		})
	}
}
