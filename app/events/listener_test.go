package events

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	tbapi "github.com/OvyFlash/telegram-bot-api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/umputun/tg-spam/app/bot"
	"github.com/umputun/tg-spam/app/events/mocks"
	"github.com/umputun/tg-spam/app/storage"
	"github.com/umputun/tg-spam/app/storage/engine"
	"github.com/umputun/tg-spam/lib/spamcheck"
	"github.com/umputun/tg-spam/lib/tgspam"
	tgspamMocks "github.com/umputun/tg-spam/lib/tgspam/mocks"
)

func TestTelegramListener_Do(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return []tbapi.ChatMember{
				{
					User: &tbapi.User{
						UserName: "admin",
						ID:       1,
					},
					Status: "administrator",
				},
			}, nil
		},
	}
	botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		t.Logf("on-message: %+v", msg)
		if msg.Text == "text 123" && msg.From.Username == "user" {
			return bot.Response{Send: true, Text: "bot's answer"}
		}
		return bot.Response{}
	}}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        botMock,
		Group:      "gr",
		AdminGroup: "987654321",
		StartupMsg: "startup",
		Locator:    locator,
		SuperUsers: SuperUsers{"super"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat: tbapi.Chat{ID: 123},
			Text: "text 123",
			From: &tbapi.User{UserName: "user"},
			Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix(),
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	assert.Equal(t, SuperUsers{"super", "1"}, l.SuperUsers)

	assert.Empty(t, mockLogger.SaveCalls())
	require.Len(t, mockAPI.SendCalls(), 2)
	assert.Equal(t, "startup", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
	assert.Equal(t, "bot's answer", mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).Text)
	assert.Len(t, mockAPI.GetChatAdministratorsCalls(), 1)
	require.Len(t, mockAPI.GetUpdatesChanCalls(), 1)
	assert.Contains(t, mockAPI.GetUpdatesChanCalls()[0].Config.AllowedUpdates, "message_reaction")

	require.Len(t, botMock.OnMessageCalls(), 1)
	assert.Equal(t, "text 123", botMock.OnMessageCalls()[0].Msg.Text)
	assert.Equal(t, "user", botMock.OnMessageCalls()[0].Msg.From.Username)
	assert.False(t, botMock.OnMessageCalls()[0].CheckOnly)

}

func TestTelegramListener_PollTimeout(t *testing.T) {
	for _, tt := range []struct {
		name        string
		httpTimeout time.Duration
		pollSeconds int
	}{
		{name: "zero uses default", pollSeconds: 25},
		{name: "default", httpTimeout: 30 * time.Second, pollSeconds: 25},
		{name: "minimum", httpTimeout: 2 * time.Second, pollSeconds: 1},
		{name: "fractional", httpTimeout: 7500 * time.Millisecond, pollSeconds: 3},
		{name: "capped", httpTimeout: 90 * time.Second, pollSeconds: 60},
	} {
		t.Run(tt.name, func(t *testing.T) {
			updates := make(chan tbapi.Update)
			close(updates)
			api := &mocks.TbAPIMock{
				GetChatFunc: func(tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: -123}, nil
				},
				GetChatAdministratorsFunc: func(tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
				GetUpdatesChanFunc: func(tbapi.UpdateConfig) tbapi.UpdatesChannel { return updates },
			}
			listener := TelegramListener{TbAPI: api, Group: "-123", HTTPTimeout: tt.httpTimeout}
			require.EqualError(t, listener.Do(t.Context()), "telegram update chan closed")
			require.Len(t, api.GetUpdatesChanCalls(), 1)
			assert.Equal(t, tt.pollSeconds, api.GetUpdatesChanCalls()[0].Config.Timeout)
		})
	}
}

func TestTelegramListener_GroupLookupTimeouts(t *testing.T) {
	for _, group := range []string{"@primary", "@admin"} {
		t.Run(group, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				updates := make(chan tbapi.Update)
				close(updates)
				attempts := make(map[string]int)
				api := &mocks.TbAPIMock{
					GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
						name := config.SuperGroupUsername
						attempts[name]++
						if name == group && attempts[name] == 1 {
							return tbapi.ChatFullInfo{}, context.DeadlineExceeded
						}
						if name == "@admin" {
							return tbapi.ChatFullInfo{ID: -456}, nil
						}
						return tbapi.ChatFullInfo{ID: -123}, nil
					},
					GetChatAdministratorsFunc: func(tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
						return nil, nil
					},
					GetUpdatesChanFunc: func(tbapi.UpdateConfig) tbapi.UpdatesChannel { return updates },
				}
				listener := TelegramListener{TbAPI: api, Group: "primary", AdminGroup: "admin"}
				require.EqualError(t, listener.Do(t.Context()), "telegram update chan closed")
				assert.Equal(t, 2, attempts[group])
				assert.Equal(t, int64(-123), listener.chatID)
				assert.Equal(t, int64(-456), listener.adminChatID)
			})
		})
	}
}

func TestTelegramListener_StartupLookupTimeouts(t *testing.T) {
	t.Run("recovers before polling", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			updates := make(chan tbapi.Update)
			close(updates)
			listener := TelegramListener{Group: "-123", SuperUsers: SuperUsers{"configured"}}
			api := &mocks.TbAPIMock{}
			api.GetChatFunc = func(tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				if len(api.GetChatCalls()) == 1 {
					return tbapi.ChatFullInfo{}, fmt.Errorf("getChat: %w", context.DeadlineExceeded)
				}
				return tbapi.ChatFullInfo{ID: -123, LinkedChatID: -456}, nil
			}
			api.GetChatAdministratorsFunc = func(tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				if len(api.GetChatAdministratorsCalls()) == 1 {
					return nil, fmt.Errorf("getChatAdministrators: %w", context.DeadlineExceeded)
				}
				return []tbapi.ChatMember{{User: &tbapi.User{ID: 789}}}, nil
			}
			api.GetUpdatesChanFunc = func(tbapi.UpdateConfig) tbapi.UpdatesChannel {
				assert.Equal(t, int64(-456), listener.linkedChannelID)
				assert.Equal(t, SuperUsers{"configured", "789"}, listener.SuperUsers)
				return updates
			}
			listener.TbAPI = api
			require.EqualError(t, listener.Do(t.Context()), "telegram update chan closed")
			assert.Len(t, api.GetChatCalls(), 2)
			assert.Len(t, api.GetChatAdministratorsCalls(), 2)
			assert.Len(t, api.GetUpdatesChanCalls(), 1)
		})
	})

	for _, operation := range []string{"resolve linked channel", "update superusers"} {
		t.Run(operation+" fails after three attempts", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := &mocks.TbAPIMock{
					GetChatFunc: func(tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
						if operation == "resolve linked channel" {
							return tbapi.ChatFullInfo{}, context.DeadlineExceeded
						}
						return tbapi.ChatFullInfo{ID: -123}, nil
					},
					GetChatAdministratorsFunc: func(tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
						return nil, context.DeadlineExceeded
					},
				}
				listener := TelegramListener{TbAPI: api, Group: "-123"}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				err := listener.Do(ctx)
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.ErrorContains(t, err, "after 3 attempts")
				require.NoError(t, ctx.Err())
				assert.Empty(t, api.GetUpdatesChanCalls())
				if operation == "resolve linked channel" {
					assert.Len(t, api.GetChatCalls(), 3)
					assert.Empty(t, api.GetChatAdministratorsCalls())
				} else {
					assert.Len(t, api.GetChatAdministratorsCalls(), 3)
				}
			})
		})
	}

	t.Run("cancellation stops retries", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			updates := make(chan tbapi.Update)
			close(updates)
			api := &mocks.TbAPIMock{
				GetChatFunc: func(tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{}, context.DeadlineExceeded
				},
				GetChatAdministratorsFunc: func(tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
				GetUpdatesChanFunc: func(tbapi.UpdateConfig) tbapi.UpdatesChannel { return updates },
			}
			listener := TelegramListener{TbAPI: api, Group: "-123"}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			require.ErrorIs(t, listener.Do(ctx), context.DeadlineExceeded)
			assert.Len(t, api.GetChatCalls(), 1)
			assert.Empty(t, api.GetChatAdministratorsCalls())
			assert.Empty(t, api.GetUpdatesChanCalls())
		})
	})
}

func TestTelegramListener_DoNilFrom(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return []tbapi.ChatMember{}, nil
		},
	}
	botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		return bot.Response{}
	}}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        botMock,
		Group:      "gr",
		AdminGroup: "987654321",
		Locator:    locator,
		SuperUsers: SuperUsers{"super"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	// group message without a sender must pass through the Do loop without panicking,
	// both on the admin-chat check and on the superuser/report checks
	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat: tbapi.Chat{ID: 123, Type: "supergroup"},
			Text: "text 123",
			Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix(),
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, botMock.OnMessageCalls(), 1, "nil-From message should still reach regular processing")
	assert.Equal(t, "text 123", botMock.OnMessageCalls()[0].Msg.Text)
}

func TestTelegramListener_DoPassesNoLinks(t *testing.T) {
	for _, noLinks := range []bool{false, true} {
		t.Run(fmt.Sprintf("no links %v", noLinks), func(t *testing.T) {
			updChan := make(chan tbapi.Update)
			close(updChan)
			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: 123}, nil
				},
				SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil },
				GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return []tbapi.ChatMember{}, nil
				},
				GetUpdatesChanFunc: func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan },
			}
			locator, teardown := prepTestLocator(t)
			defer teardown()
			l := TelegramListener{TbAPI: mockAPI, Bot: &mocks.BotMock{}, Group: "gr", AdminGroup: "987654321",
				Locator: locator, SpamLogger: &mocks.SpamLoggerMock{}, NoLinks: noLinks}

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			require.EqualError(t, l.Do(ctx), "telegram update chan closed")
			assert.Equal(t, noLinks, l.adminHandler.noLinks)
			assert.Equal(t, noLinks, l.reportsHandler.noLinks)
		})
	}
}

func TestTelegramListener_DoUserReportCommand(t *testing.T) {
	// covers the procUserReply dispatch from the Do loop: report commands suppressed when the feature
	// is disabled, delegated to the reports handler when enabled, with the spam aliases behaving
	// identically (superuser /spam goes through procSuperReply instead, covered by
	// TestTelegramListener_DoWithDirectSpamReport)

	prep := func(reports *mocks.ReportsMock, enabled bool) (*mocks.TbAPIMock, *mocks.BotMock, *TelegramListener, func()) {
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: "answer", From: &tbapi.User{UserName: "bot"}}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return nil, nil
			},
		}
		botMock := &mocks.BotMock{
			OnMessageFunc:      func(msg bot.Message, checkOnly bool) bot.Response { return bot.Response{} },
			IsApprovedUserFunc: func(userID int64) bool { return true },
		}
		locator, teardown := prepTestLocator(t)
		l := &TelegramListener{
			SpamLogger: &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}},
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      "gr",
			Locator:    locator,
			ReportConfig: ReportConfig{
				Enabled:   enabled,
				Storage:   reports,
				Threshold: 2,
			},
		}
		return mockAPI, botMock, l, teardown
	}

	reportUpdate := func(command string) tbapi.Update {
		return tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 50,
				Chat:      tbapi.Chat{ID: 123},
				Text:      command,
				From:      &tbapi.User{UserName: "user", ID: 2},
				ReplyToMessage: &tbapi.Message{
					MessageID: 40,
					Chat:      tbapi.Chat{ID: 123},
					Text:      "spam text",
					From:      &tbapi.User{UserName: "spammer", ID: 3},
				},
				Date: time.Now().Unix(),
			},
		}
	}

	t.Run("report disabled suppresses the command", func(t *testing.T) {
		reports := &mocks.ReportsMock{}
		mockAPI, botMock, l, teardown := prep(reports, false)
		defer teardown()

		updChan := make(chan tbapi.Update, 1)
		updChan <- reportUpdate("/report")
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		assert.Empty(t, botMock.OnMessageCalls(), "suppressed /report must not reach spam check")
		assert.Empty(t, reports.AddCalls(), "no report should be stored when disabled")
	})

	t.Run("report enabled delegates to reports handler", func(t *testing.T) {
		reports := &mocks.ReportsMock{
			AddFunc: func(ctx context.Context, report storage.Report) error { return nil },
			GetByMessageFunc: func(ctx context.Context, msgID int, chatID int64) ([]storage.Report, error) {
				return []storage.Report{{MsgID: msgID, ChatID: chatID, ReporterUserID: 2}}, nil
			},
		}
		mockAPI, botMock, l, teardown := prep(reports, true)
		defer teardown()

		updChan := make(chan tbapi.Update, 1)
		updChan <- reportUpdate("/report")
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		assert.Empty(t, botMock.OnMessageCalls(), "handled /report must not reach spam check")
		require.Len(t, reports.AddCalls(), 1, "report should be stored")
		assert.Equal(t, 40, reports.AddCalls()[0].Report.MsgID)
		assert.EqualValues(t, 2, reports.AddCalls()[0].Report.ReporterUserID)
	})

	t.Run("non-admin spam delegates to reports handler", func(t *testing.T) {
		reports := &mocks.ReportsMock{
			AddFunc: func(ctx context.Context, report storage.Report) error { return nil },
			GetByMessageFunc: func(ctx context.Context, msgID int, chatID int64) ([]storage.Report, error) {
				return []storage.Report{{MsgID: msgID, ChatID: chatID, ReporterUserID: 2}}, nil
			},
		}
		mockAPI, botMock, l, teardown := prep(reports, true)
		defer teardown()

		updChan := make(chan tbapi.Update, 1)
		updChan <- reportUpdate("/spam")
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		assert.Empty(t, botMock.OnMessageCalls(), "handled /spam must not reach spam check")
		require.Len(t, reports.AddCalls(), 1, "report should be stored")
		assert.Equal(t, 40, reports.AddCalls()[0].Report.MsgID)
		assert.EqualValues(t, 2, reports.AddCalls()[0].Report.ReporterUserID)
	})

	t.Run("anonymous admin reply is routed through the super path, never the user-report path", func(t *testing.T) {
		// From is the GroupAnonymousBot pseudo-user and sender_chat == chat, so the message was
		// posted "as the group", which the Bot API allows only for admins. spam and /spam are
		// admin commands handled by procSuperReply; /report is not a super command and ends in
		// procEvents's "skip spam check for anonymous admin post" branch without side effects.
		// the user-report handler never fires, since the pseudo-user can never become an
		// approved reporter.
		type expect struct {
			delete    bool
			onMessage bool
		}
		cases := map[string]expect{
			"spam":    {delete: true, onMessage: true},
			"/spam":   {delete: true, onMessage: true},
			"/report": {delete: false, onMessage: false},
		}
		for command, exp := range cases {
			t.Run(command, func(t *testing.T) {
				reports := &mocks.ReportsMock{}
				mockAPI, botMock, l, teardown := prep(reports, true)
				defer teardown()

				deleteCalled := false
				mockAPI.RequestFunc = func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
					if _, ok := c.(tbapi.DeleteMessageConfig); ok {
						deleteCalled = true
					}
					return &tbapi.APIResponse{Ok: true}, nil
				}
				botMock.IsApprovedUserFunc = func(userID int64) bool { return false }
				botMock.UpdateSpamFunc = func(msg string) error { return nil }
				botMock.RemoveApprovedUserFunc = func(id int64) error { return nil }
				botMock.OnMessageFunc = func(msg bot.Message, checkOnly bool) bot.Response {
					return bot.Response{Send: false}
				}

				upd := reportUpdate(command)
				upd.Message.From = &tbapi.User{UserName: "GroupAnonymousBot", ID: 1087968824}
				upd.Message.SenderChat = &tbapi.Chat{ID: 123}

				updChan := make(chan tbapi.Update, 1)
				updChan <- upd
				close(updChan)
				mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				err := l.Do(ctx)
				require.EqualError(t, err, "telegram update chan closed")

				assert.Equal(t, exp.delete, deleteCalled, "delete expectation for %q", command)
				assert.Empty(t, reports.AddCalls(), "user-report storage must stay untouched (pseudo-user can't be an approved reporter)")
				if exp.onMessage {
					assert.NotEmpty(t, botMock.OnMessageCalls(), "super /spam calls OnMessage for diagnostics")
				} else {
					assert.Empty(t, botMock.OnMessageCalls(), "non-super command must not reach the spam check")
				}
			})
		}
	})

	t.Run("post-as-channel reply is left alone, not consumed as a report", func(t *testing.T) {
		// regression: the user-report handler deleted the command of a Channel_Bot pseudo-user and filed nothing
		reports := &mocks.ReportsMock{}
		mockAPI, botMock, l, teardown := prep(reports, true)
		defer teardown()

		deleteCalled := false
		mockAPI.RequestFunc = func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			if _, ok := c.(tbapi.DeleteMessageConfig); ok {
				deleteCalled = true
			}
			return &tbapi.APIResponse{Ok: true}, nil
		}
		botMock.IsApprovedUserFunc = func(userID int64) bool { return false }

		upd := reportUpdate("/report")
		upd.Message.From = &tbapi.User{UserName: "Channel_Bot", ID: 136817688}
		upd.Message.SenderChat = &tbapi.Chat{ID: -1001234567890, Type: "channel", UserName: "some_channel"}

		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		assert.False(t, deleteCalled)
		assert.Empty(t, reports.AddCalls())
	})

	t.Run("report sent outside the monitored group is dropped", func(t *testing.T) {
		// regression: a report from any other chat deleted and banned by foreign ids in the monitored group,
		// and in a testing chat the spam check could ban the reporter for the reported text
		type tc struct {
			name       string
			chatID     int64
			command    string
			enabled    bool
			senderChat *tbapi.Chat
		}
		cases := make([]tc, 0, 12)
		for chatName, chatID := range map[string]int64{"other group": 456, "testing chat": 789} {
			for _, command := range []string{"/report", "report", "spam", "/spam", "/report@testbot"} {
				cases = append(cases, tc{name: chatName + " " + command, chatID: chatID, command: command, enabled: true})
			}
		}
		cases = append(cases,
			tc{name: "testing chat, reporting disabled", chatID: 789, command: "/report", enabled: false},
			tc{name: "testing chat, post as channel", chatID: 789, command: "/report", enabled: true,
				senderChat: &tbapi.Chat{ID: -1001234567890, Type: "channel", UserName: "some_channel"}},
		)
		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				reports := &mocks.ReportsMock{}
				mockAPI, botMock, l, teardown := prep(reports, tt.enabled)
				defer teardown()
				l.TestingIDs = []int64{789}
				l.BotUsername = "testbot"

				deleteCalled := false
				mockAPI.RequestFunc = func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
					if _, ok := c.(tbapi.DeleteMessageConfig); ok {
						deleteCalled = true
					}
					return &tbapi.APIResponse{Ok: true}, nil
				}

				upd := reportUpdate(tt.command)
				upd.Message.Chat = tbapi.Chat{ID: tt.chatID}
				upd.Message.ReplyToMessage.Chat = tbapi.Chat{ID: tt.chatID}
				if tt.senderChat != nil {
					upd.Message.From = &tbapi.User{UserName: "Channel_Bot", ID: 136817688}
					upd.Message.SenderChat = tt.senderChat
				}

				updChan := make(chan tbapi.Update, 1)
				updChan <- upd
				close(updChan)
				mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				err := l.Do(ctx)
				require.EqualError(t, err, "telegram update chan closed")

				assert.False(t, deleteCalled)
				assert.Empty(t, reports.AddCalls())
				assert.Empty(t, botMock.OnMessageCalls())
			})
		}
	})

	t.Run("spam alias is suppressed when reporting is disabled, same as /report", func(t *testing.T) {
		// the aliases are equivalent to the report forms in every path, so with the feature off they
		// are suppressed rather than passed to the spam check
		for _, command := range []string{"spam", "/spam"} {
			t.Run(command, func(t *testing.T) {
				reports := &mocks.ReportsMock{}
				mockAPI, botMock, l, teardown := prep(reports, false)
				defer teardown()

				updChan := make(chan tbapi.Update, 1)
				updChan <- reportUpdate(command)
				close(updChan)
				mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				err := l.Do(ctx)
				require.EqualError(t, err, "telegram update chan closed")

				assert.Empty(t, botMock.OnMessageCalls(), "suppressed alias must not reach spam check")
				assert.Empty(t, reports.AddCalls(), "no report should be stored when disabled")
			})
		}
	})
}

func TestTelegramListener_UserReportChannelTarget(t *testing.T) {
	const groupID, linkedID, otherID = int64(-100456), int64(-100789), int64(-100123)
	tests := []struct {
		name             string
		senderID, linked int64
		automaticForward bool
		wantReport       bool
	}{
		{name: "group itself", senderID: groupID, linked: linkedID},
		{name: "linked channel", senderID: linkedID, linked: linkedID},
		{name: "other channel", senderID: otherID, linked: linkedID, wantReport: true},
		{name: "automatic forward with unknown linked channel", senderID: otherID, automaticForward: true},
		{name: "automatic forward after relink", senderID: otherID, linked: linkedID, automaticForward: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reports := &mocks.ReportsMock{
				AddFunc: func(ctx context.Context, report storage.Report) error { return nil },
				GetByMessageFunc: func(ctx context.Context, msgID int, chatID int64) ([]storage.Report, error) {
					return nil, nil
				},
			}
			updates := make(chan tbapi.Update, 1)
			updates <- tbapi.Update{Message: &tbapi.Message{
				MessageID: 50, Chat: tbapi.Chat{ID: groupID}, Text: "/report", From: &tbapi.User{ID: 111, UserName: "reporter"},
				ReplyToMessage: &tbapi.Message{MessageID: 40, Chat: tbapi.Chat{ID: groupID}, Text: "spam text",
					From: &tbapi.User{ID: 136817688, UserName: "Channel_Bot"}, SenderChat: &tbapi.Chat{ID: tt.senderID},
					IsAutomaticForward: tt.automaticForward},
			}}
			close(updates)
			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: groupID, LinkedChatID: tt.linked}, nil
				},
				GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
				GetUpdatesChanFunc: func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updates },
				RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
					return &tbapi.APIResponse{Ok: true}, nil
				},
			}
			l := &TelegramListener{
				TbAPI: mockAPI, Group: fmt.Sprint(groupID),
				Bot:          &mocks.BotMock{IsApprovedUserFunc: func(id int64) bool { return id == 111 }},
				ReportConfig: ReportConfig{Enabled: true, Storage: reports, Threshold: 2},
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			require.EqualError(t, l.Do(ctx), "telegram update chan closed")
			if tt.wantReport {
				require.Len(t, reports.AddCalls(), 1)
				assert.Equal(t, otherID, reports.AddCalls()[0].Report.ReportedUserID)
				return
			}
			assert.Empty(t, reports.AddCalls())
			require.Len(t, mockAPI.RequestCalls(), 1, "only the report command is deleted")
			delReq, ok := mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig)
			require.True(t, ok, "request should be a delete message config")
			assert.Equal(t, 50, delReq.MessageID)
			assert.Equal(t, groupID, delReq.ChatID)
		})
	}
}

func TestTelegramListener_DoLogsPrimaryGroupMigration(t *testing.T) {
	const groupID, newID = int64(-403767890), int64(-1001432162429)
	tests := []struct {
		name    string
		chatID  int64
		wantLog bool
	}{
		{name: "primary group migrated", chatID: groupID, wantLog: true},
		{name: "other group migrated", chatID: -400000001, wantLog: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			origOut := log.Writer()
			log.SetOutput(&buf)
			defer log.SetOutput(origOut)

			updates := make(chan tbapi.Update, 1)
			updates <- tbapi.Update{Message: &tbapi.Message{MessageID: 7, Chat: tbapi.Chat{ID: tt.chatID},
				From: &tbapi.User{ID: 111, UserName: "admin"}, MigrateToChatID: newID}}
			close(updates)
			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: groupID}, nil
				},
				GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
				GetUpdatesChanFunc: func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updates },
			}
			l := &TelegramListener{TbAPI: mockAPI, Group: fmt.Sprint(groupID), Bot: &mocks.BotMock{}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			require.EqualError(t, l.Do(ctx), "telegram update chan closed")

			want := fmt.Sprintf("[ERROR] group %d was upgraded to a supergroup, new chat id is %d", groupID, newID)
			if tt.wantLog {
				assert.Contains(t, buf.String(), want)
				return
			}
			assert.NotContains(t, buf.String(), "was upgraded to a supergroup")
		})
	}
}

func TestTelegramListener_DoWithBotBan(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}
	botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		t.Logf("on-message: %+v", msg)
		if msg.Text == "text 123" && msg.From.Username == "user" {
			return bot.Response{Send: true, Text: "bot's answer", BanInterval: 2 * time.Minute,
				User: bot.User{Username: "user", ID: 1}, CheckResults: []spamcheck.Response{
					{Name: "Check1", Spam: true, Details: "Details 1"}}}
		}
		if msg.From.Username == "ChannelBot" {
			return bot.Response{Send: true, Text: "bot's answer for channel", BanInterval: 2 * time.Minute, User: bot.User{Username: "user", ID: 1}, ChannelID: msg.SenderChat.ID}
		}
		if msg.From.Username == "admin" {
			return bot.Response{Send: true, Text: "bot's answer for admin", BanInterval: 2 * time.Minute, User: bot.User{Username: "user", ID: 1}, ChannelID: msg.ReplyTo.SenderChat.ID}
		}
		return bot.Response{}
	}}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        botMock,
		SuperUsers: SuperUsers{"admin"},
		Group:      "gr",
		Locator:    locator,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	t.Run("test ban of the user", func(t *testing.T) {
		mockLogger.ResetCalls()
		botMock.ResetCalls()
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123},
				Text: "text 123",
				From: &tbapi.User{UserName: "user", ID: 123},
				Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")
		assert.Len(t, mockLogger.SaveCalls(), 1)
		assert.Equal(t, "text 123", mockLogger.SaveCalls()[0].Msg.Text)
		assert.Equal(t, "user", mockLogger.SaveCalls()[0].Msg.From.Username)
		assert.Len(t, mockAPI.SendCalls(), 1)
		assert.Equal(t, "bot's answer", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
		assert.Len(t, mockAPI.RequestCalls(), 1)
		assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.BanChatMemberConfig).ChatID)

		require.Len(t, botMock.OnMessageCalls(), 1)
		assert.Equal(t, "text 123", botMock.OnMessageCalls()[0].Msg.Text)
		assert.Equal(t, "user", botMock.OnMessageCalls()[0].Msg.From.Username)
		assert.False(t, botMock.OnMessageCalls()[0].CheckOnly)
	})

	t.Run("test ban of the channel", func(t *testing.T) {
		mockLogger.ResetCalls()
		botMock.ResetCalls()
		mockAPI.ResetCalls()
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: 123},
				Text: "text 321",
				From: &tbapi.User{UserName: "ChannelBot", ID: 136817688},
				SenderChat: &tbapi.Chat{
					ID:       12345,
					UserName: "test_bot",
				},
				Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")
		assert.Len(t, mockLogger.SaveCalls(), 1)
		assert.Equal(t, "text 321", mockLogger.SaveCalls()[0].Msg.Text)
		assert.Equal(t, "ChannelBot", mockLogger.SaveCalls()[0].Msg.From.Username)
		assert.Equal(t, "user", mockLogger.SaveCalls()[0].Response.User.Username)
		assert.Equal(t, "bot's answer for channel", mockLogger.SaveCalls()[0].Response.Text)
		assert.Len(t, mockAPI.SendCalls(), 1)
		assert.Equal(t, "bot's answer for channel", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
		assert.Len(t, mockAPI.RequestCalls(), 1)
		assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.BanChatSenderChatConfig).ChatID)
		assert.Equal(t, int64(12345), mockAPI.RequestCalls()[0].C.(tbapi.BanChatSenderChatConfig).SenderChatID)

		require.Len(t, botMock.OnMessageCalls(), 1)
		assert.Equal(t, "text 321", botMock.OnMessageCalls()[0].Msg.Text)
		assert.Equal(t, "ChannelBot", botMock.OnMessageCalls()[0].Msg.From.Username)
		assert.False(t, botMock.OnMessageCalls()[0].CheckOnly)
	})

	//nolint
	t.Run("test ban of the channel on behalf of the superuser", func(t *testing.T) {
		mockLogger.ResetCalls()
		mockAPI.ResetCalls()
		botMock.ResetCalls()
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				ReplyToMessage: &tbapi.Message{
					SenderChat: &tbapi.Chat{
						ID:       54321,
						UserName: "original_bot",
					},
				},
				Chat: tbapi.Chat{ID: 123},
				Text: "text 543",
				From: &tbapi.User{UserName: "admin", ID: 555},
				Date: time.Date(2020, 2, 11, 19, 37, 55, 9, time.UTC).Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		assert.EqualError(t, err, "telegram update chan closed")
		require.Equal(t, 1, len(mockLogger.SaveCalls()))
		assert.Equal(t, "text 543", mockLogger.SaveCalls()[0].Msg.Text)
		assert.Equal(t, "admin", mockLogger.SaveCalls()[0].Msg.From.Username)
		assert.Equal(t, "bot's answer for admin", mockLogger.SaveCalls()[0].Response.Text)
		assert.Len(t, mockAPI.SendCalls(), 1)
		assert.Equal(t, "bot's answer for admin", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
		require.Equal(t, 0, len(mockAPI.RequestCalls()))

		require.Len(t, botMock.OnMessageCalls(), 1)
		assert.Equal(t, "text 543", botMock.OnMessageCalls()[0].Msg.Text)
		assert.Equal(t, "admin", botMock.OnMessageCalls()[0].Msg.From.Username)
		assert.False(t, botMock.OnMessageCalls()[0].CheckOnly)
	})

	t.Run("test spam check for forwarded message", func(t *testing.T) {
		mockLogger.ResetCalls()
		botMock.ResetCalls()
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat:          tbapi.Chat{ID: 123},
				Text:          "text 123",
				From:          &tbapi.User{UserName: "user", ID: 123},
				Date:          time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix(),
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Now().Unix()},
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")
		assert.Len(t, mockLogger.SaveCalls(), 1)
		assert.Equal(t, "text 123", mockLogger.SaveCalls()[0].Msg.Text)
		assert.True(t, mockLogger.SaveCalls()[0].Msg.WithForward)
		require.Len(t, botMock.OnMessageCalls(), 1)
		assert.Equal(t, "text 123", botMock.OnMessageCalls()[0].Msg.Text)
		assert.True(t, botMock.OnMessageCalls()[0].Msg.WithForward)
	})

	t.Run("test spam check for edited message", func(t *testing.T) {
		mockLogger.ResetCalls()
		botMock.ResetCalls()
		updMsg := tbapi.Update{
			EditedMessage: &tbapi.Message{
				Chat:     tbapi.Chat{ID: 123},
				Text:     "edited spam message",
				From:     &tbapi.User{UserName: "edited_user", ID: 456},
				Date:     time.Now().Unix(), // use current time for edited message
				EditDate: time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		// configure botMock to return a spam response for the edited message
		botMock.OnMessageFunc = func(msg bot.Message, checkOnly bool) bot.Response {
			if msg.Text == "edited spam message" && msg.From.Username == "edited_user" {
				return bot.Response{Send: true, Text: "edited message is spam", BanInterval: 1 * time.Minute,
					User: bot.User{Username: "edited_user", ID: 456}, CheckResults: []spamcheck.Response{
						{Name: "EditedCheck", Spam: true, Details: "Edited message detected as spam"}}}
			}
			return bot.Response{}
		}

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")
		assert.Len(t, mockLogger.SaveCalls(), 1)
		assert.Equal(t, "edited spam message", mockLogger.SaveCalls()[0].Msg.Text)
		assert.Equal(t, "edited_user", mockLogger.SaveCalls()[0].Msg.From.Username)
		assert.Equal(t, "edited message is spam", mockLogger.SaveCalls()[0].Response.Text)

		require.Len(t, botMock.OnMessageCalls(), 1)
		assert.Equal(t, "edited spam message", botMock.OnMessageCalls()[0].Msg.Text)
		assert.Equal(t, "edited_user", botMock.OnMessageCalls()[0].Msg.From.Username)
		assert.False(t, botMock.OnMessageCalls()[0].CheckOnly)
	})

	t.Run("text-less message dropped at intake is forgotten only when it is an edit", func(t *testing.T) {
		// a caption edited away from audio never reached the detector, so its old text kept counting as a duplicate
		botMock.ForgetMessageFunc = func(msg bot.Message) {}
		tests := []struct {
			name       string
			upd        tbapi.Update
			wantForget bool
		}{
			{name: "caption edited away from audio", wantForget: true, upd: tbapi.Update{EditedMessage: &tbapi.Message{
				MessageID: 77, Chat: tbapi.Chat{ID: 123}, From: &tbapi.User{UserName: "user", ID: 456},
				Audio: &tbapi.Audio{}, Date: time.Now().Unix(), EditDate: time.Now().Unix()}}},
			{name: "new audio without caption", upd: tbapi.Update{Message: &tbapi.Message{
				MessageID: 78, Chat: tbapi.Chat{ID: 123}, From: &tbapi.User{UserName: "user", ID: 456},
				Audio: &tbapi.Audio{}, Date: time.Now().Unix()}}},
			{name: "edit in a chat that is not monitored", upd: tbapi.Update{EditedMessage: &tbapi.Message{
				MessageID: 79, Chat: tbapi.Chat{ID: 999}, From: &tbapi.User{UserName: "user", ID: 456},
				Audio: &tbapi.Audio{}, Date: time.Now().Unix(), EditDate: time.Now().Unix()}}},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				botMock.ResetCalls()
				updChan := make(chan tbapi.Update, 1)
				updChan <- tt.upd
				close(updChan)
				mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

				require.EqualError(t, l.Do(ctx), "telegram update chan closed")
				assert.Empty(t, botMock.OnMessageCalls())
				if !tt.wantForget {
					assert.Empty(t, botMock.ForgetMessageCalls())
					return
				}
				require.Len(t, botMock.ForgetMessageCalls(), 1)
				assert.Equal(t, 77, botMock.ForgetMessageCalls()[0].Msg.ID)
				assert.Equal(t, int64(456), botMock.ForgetMessageCalls()[0].Msg.From.ID)
			})
		}
	})
}

func TestTelegramListener_DoWithBotSoftBan(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}
	botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		t.Logf("on-message: %+v", msg)
		if msg.Text == "text 123" && msg.From.Username == "user" {
			return bot.Response{Send: true, Text: "bot's answer", BanInterval: 2 * time.Minute,
				User: bot.User{Username: "user", ID: 1}, CheckResults: []spamcheck.Response{
					{Name: "Check1", Spam: true, Details: "Details 1"}}}
		}
		if msg.From.Username == "ChannelBot" {
			return bot.Response{Send: true, Text: "bot's answer for channel", BanInterval: 2 * time.Minute, User: bot.User{Username: "user", ID: 1}, ChannelID: msg.SenderChat.ID}
		}
		if msg.From.Username == "admin" {
			return bot.Response{Send: true, Text: "bot's answer for admin", BanInterval: 2 * time.Minute, User: bot.User{Username: "user", ID: 1}, ChannelID: msg.ReplyTo.SenderChat.ID}
		}
		return bot.Response{}
	}}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger:  mockLogger,
		TbAPI:       mockAPI,
		Bot:         botMock,
		SuperUsers:  SuperUsers{"admin"},
		Group:       "gr",
		Locator:     locator,
		SoftBanMode: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat: tbapi.Chat{ID: 123},
			Text: "text 123",
			From: &tbapi.User{UserName: "user", ID: 123},
			Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix(),
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	assert.Len(t, mockLogger.SaveCalls(), 1)
	assert.Equal(t, "text 123", mockLogger.SaveCalls()[0].Msg.Text)
	assert.Equal(t, "user", mockLogger.SaveCalls()[0].Msg.From.Username)
	assert.Len(t, mockAPI.SendCalls(), 1)
	assert.Equal(t, "bot's answer", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
	assert.Len(t, mockAPI.RequestCalls(), 1)
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.RestrictChatMemberConfig).ChatID)
	assert.Equal(t, int64(1), mockAPI.RequestCalls()[0].C.(tbapi.RestrictChatMemberConfig).UserID)
	assert.Equal(t, &tbapi.ChatPermissions{}, mockAPI.RequestCalls()[0].C.(tbapi.RestrictChatMemberConfig).Permissions)

	require.Len(t, botMock.OnMessageCalls(), 1)
	assert.Equal(t, "text 123", botMock.OnMessageCalls()[0].Msg.Text)
	assert.Equal(t, "user", botMock.OnMessageCalls()[0].Msg.From.Username)
	assert.False(t, botMock.OnMessageCalls()[0].CheckOnly)
}

func TestTelegramListener_DoWithTraining(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "ChannelBot"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}
	botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		t.Logf("on-message: %+v", msg)
		return bot.Response{DeleteReplyTo: true, ReplyTo: msg.ID, ChannelID: msg.ChatID, BanInterval: time.Hour,
			Send: true, Text: "bot's answer", User: bot.User{Username: "user", ID: 1, DisplayName: "First Last"}}
	}}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger:   mockLogger,
		TbAPI:        mockAPI,
		Bot:          botMock,
		Group:        "gr",
		Locator:      locator,
		TrainingMode: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat: tbapi.Chat{ID: 123},
			Text: "text 321",
			From: &tbapi.User{UserName: "user", ID: 136817688},
			SenderChat: &tbapi.Chat{
				ID:       12345,
				UserName: "test_bot",
			},
			Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix(),
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	assert.Len(t, mockLogger.SaveCalls(), 1)
	assert.Equal(t, "text 321", mockLogger.SaveCalls()[0].Msg.Text)
	assert.Equal(t, "user", mockLogger.SaveCalls()[0].Msg.From.Username)
	assert.Empty(t, mockAPI.SendCalls(), "no messages should be sent in training mode")
	assert.Empty(t, mockAPI.RequestCalls())

	require.Len(t, botMock.OnMessageCalls(), 1)
	assert.Equal(t, "text 321", botMock.OnMessageCalls()[0].Msg.Text)
	assert.Equal(t, "user", botMock.OnMessageCalls()[0].Msg.From.Username)
	assert.False(t, botMock.OnMessageCalls()[0].CheckOnly)
}

func TestTelegramListener_DoDeleteMessages(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "ChannelBot"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}
	b := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		t.Logf("on-message: %+v", msg)
		if msg.Text == "text 123" && msg.From.Username == "user" {
			return bot.Response{DeleteReplyTo: true, ReplyTo: msg.ID, ChannelID: msg.ChatID, BanInterval: time.Hour,
				Send: true, Text: "bot's answer", User: bot.User{Username: "user", ID: 1, DisplayName: "First Last"}}
		}
		return bot.Response{}
	}}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        b,
		Group:      "gr",
		Locator:    locator,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			MessageID: 321,
			Chat:      tbapi.Chat{ID: 123},
			Text:      "text 123",
			From:      &tbapi.User{UserName: "user"},
			Date:      time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix(),
			ReplyToMessage: &tbapi.Message{
				SenderChat: &tbapi.Chat{
					ID: 54321,
				},
			},
			SenderChat: &tbapi.Chat{ID: 54321},
		},
	}

	updChan := make(chan tbapi.Update, 2)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, mockLogger.SaveCalls(), 1)
	assert.Equal(t, "text 123", mockLogger.SaveCalls()[0].Msg.Text)
	assert.Equal(t, "user", mockLogger.SaveCalls()[0].Msg.From.Username)
	// asking to delete the message produces DeleteMessageConfig call with the same message and channel IDs
	require.Len(t, mockAPI.RequestCalls(), 2)
	assert.Equal(t, 321, mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).MessageID)
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).ChatID)
}

func TestTelegramListener_DoDeleteMessagesInTestingChat(t *testing.T) {
	// regression: spam in a testing chat was deleted by its id in the monitored group, hitting an unrelated message
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "bot"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}
	b := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		return bot.Response{DeleteReplyTo: true, ReplyTo: msg.ID, BanInterval: time.Hour, Send: true, Text: "spam",
			User: bot.User{Username: "user", ID: 1}}
	}}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}},
		TbAPI:      mockAPI,
		Bot:        b,
		Group:      "gr",
		Locator:    locator,
		TestingIDs: []int64{789},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- tbapi.Update{Message: &tbapi.Message{MessageID: 321, Chat: tbapi.Chat{ID: 789}, Text: "text 123",
		From: &tbapi.User{UserName: "user", ID: 1}, Date: time.Now().Unix()}}
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")

	var deletes []tbapi.DeleteMessageConfig
	for _, call := range mockAPI.RequestCalls() {
		if d, ok := call.C.(tbapi.DeleteMessageConfig); ok {
			deletes = append(deletes, d)
		}
	}
	require.Len(t, deletes, 1)
	assert.Equal(t, int64(789), deletes[0].ChatID)
	assert.Equal(t, 321, deletes[0].MessageID)
}

func TestTelegramListener_DoWithExtraDeleteIDs(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}

	deletedMessages := []int{}
	var deletedMu sync.Mutex
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			// track deleted messages
			if delConfig, ok := c.(tbapi.DeleteMessageConfig); ok {
				deletedMu.Lock()
				deletedMessages = append(deletedMessages, delConfig.MessageID)
				deletedMu.Unlock()
			}
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}

	b := &mocks.BotMock{
		OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			t.Logf("on-message: %+v", msg)
			if msg.Text == "spam spam spam" {
				// simulate duplicate detector response with extra IDs
				return bot.Response{
					Send:        true,
					Text:        "duplicate spam detected",
					BanInterval: time.Hour,
					User:        bot.User{Username: "user", ID: 1},
					CheckResults: []spamcheck.Response{
						{
							Name:           "duplicate",
							Spam:           true,
							Details:        "message repeated 3 times",
							ExtraDeleteIDs: []int{100, 101}, // previous duplicate messages to delete
						},
					},
				}
			}
			return bot.Response{}
		},
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        b,
		Group:      "gr",
		Locator:    locator,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			MessageID: 102, // current message
			Chat:      tbapi.Chat{ID: 123},
			Text:      "spam spam spam",
			From:      &tbapi.User{UserName: "user", ID: 1},
			Date:      time.Now().Unix(),
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")

	// extra deletions run in a goroutine, wait for them to land
	require.Eventually(t, func() bool {
		deletedMu.Lock()
		defer deletedMu.Unlock()
		return len(deletedMessages) == 2
	}, time.Second, 10*time.Millisecond, "extra messages should be deleted")
	deletedMu.Lock()
	assert.Contains(t, deletedMessages, 100, "should delete first duplicate")
	assert.Contains(t, deletedMessages, 101, "should delete second duplicate")
	deletedMu.Unlock()

	// verify ban was called + 2 delete requests for extra messages
	assert.Len(t, mockAPI.RequestCalls(), 3, "should have 1 ban + 2 delete requests")
}

func TestTelegramListener_DoWithExtraDeleteIDs_SuperUser(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}

	deletedMessages := []int{}
	var deletedMu sync.Mutex
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			// track deleted messages (should be none for superuser)
			if delConfig, ok := c.(tbapi.DeleteMessageConfig); ok {
				deletedMu.Lock()
				deletedMessages = append(deletedMessages, delConfig.MessageID)
				deletedMu.Unlock()
			}
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}

	b := &mocks.BotMock{
		OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			if msg.Text == "spam spam spam" {
				// simulate duplicate detector response with extra IDs
				return bot.Response{
					Send:        true,
					Text:        "duplicate spam detected",
					BanInterval: time.Hour,
					User:        bot.User{Username: "user", ID: 1},
					CheckResults: []spamcheck.Response{
						{
							Name:           "duplicate",
							Spam:           true,
							Details:        "message repeated 3 times",
							ExtraDeleteIDs: []int{100, 101},
						},
					},
				}
			}
			return bot.Response{}
		},
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        b,
		Group:      "gr",
		Locator:    locator,
		SuperUsers: SuperUsers{"1"}, // user ID 1 is superuser
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			MessageID: 102,
			Chat:      tbapi.Chat{ID: 123},
			Text:      "spam spam spam",
			From:      &tbapi.User{UserName: "user", ID: 1},
			Date:      time.Now().Unix(),
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")

	// extra deletions run in a goroutine, give it a moment before asserting absence
	time.Sleep(200 * time.Millisecond)
	deletedMu.Lock()
	assert.Empty(t, deletedMessages, "superuser extra deletions should be skipped")
	deletedMu.Unlock()

	// verify no ban/delete requests were issued for superuser
	assert.Empty(t, mockAPI.RequestCalls(), "should not call Request for superuser")
}

func TestTelegramListener_DoWithShortMsgFlood(t *testing.T) {
	// integration test: real *tgspam.Detector + *bot.SpamFilter wired into the listener
	// with a mocked MessageCounter. Three short messages from a fresh unapproved user;
	// only the third message must trip short-msg-flood and propagate ExtraDeleteIDs to
	// the listener for cleanup of the prior two.
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}

	deletedMessages := []int{}
	var deletedMu sync.Mutex
	bannedUsers := []int64{}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			switch v := c.(type) {
			case tbapi.DeleteMessageConfig:
				deletedMu.Lock()
				deletedMessages = append(deletedMessages, v.MessageID)
				deletedMu.Unlock()
			case tbapi.BanChatMemberConfig:
				bannedUsers = append(bannedUsers, v.UserID)
			}
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}

	// successive message IDs queued to the listener
	msgIDs := []int{10, 20, 30}

	// MessageCounter mock: counter advances on each Detector.Check; UserMessageIDs
	// mirrors the real locator and returns ALL stored IDs including the current one
	// (locator.AddMessage runs BEFORE detector.Check in the listener pipeline). The
	// detector is responsible for filtering out the triggering message ID before
	// populating ExtraDeleteIDs so the listener doesn't issue duplicate deletes.
	var counter int
	mc := &tgspamMocks.MessageCounterMock{
		CountUserMessagesFunc: func(ctx context.Context, userID string) (int, error) {
			counter++
			return counter, nil
		},
		UserMessageIDsFunc: func(ctx context.Context, userID string, limit int) ([]int, error) {
			return append([]int(nil), msgIDs[:counter]...), nil
		},
	}

	detector := tgspam.NewDetector(tgspam.Config{
		MaxShortMsgCount:   3,
		FirstMessagesCount: 2,
		FirstMessageOnly:   true,
		MinMsgLen:          50,
		MaxAllowedEmoji:    -1, // disable emoji check
	})
	detector.WithMessageCounter(mc)
	spamFilter := bot.NewSpamFilter(detector, bot.SpamConfig{SpamMsg: "detected", SpamDryMsg: "detected dry"})

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        spamFilter,
		Group:      "gr",
		Locator:    locator,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	updChan := make(chan tbapi.Update, len(msgIDs))
	for i, text := range []string{"hi", "yo", "ok"} {
		updChan <- tbapi.Update{
			Message: &tbapi.Message{
				MessageID: msgIDs[i],
				Chat:      tbapi.Chat{ID: 123},
				Text:      text,
				From:      &tbapi.User{UserName: "user", ID: 1},
				Date:      time.Now().Unix(),
			},
		}
	}
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")

	// detector queried the locator on every message; only the last one fetched IDs
	assert.Len(t, mc.CountUserMessagesCalls(), 3, "CountUserMessages must be called once per message")
	assert.Len(t, mc.UserMessageIDsCalls(), 1, "UserMessageIDs only fetched on the triggering message")
	assert.Equal(t, 6, mc.UserMessageIDsCalls()[0].Limit, "limit passed to UserMessageIDs is 2*MaxShortMsgCount")

	// only message 3 produced a SpamLogger save
	require.Len(t, mockLogger.SaveCalls(), 1)
	assert.Equal(t, "ok", mockLogger.SaveCalls()[0].Msg.Text, "only the triggering message is logged")
	require.Len(t, mockLogger.SaveCalls()[0].Response.CheckResults, 1)
	assert.Equal(t, "short-msg-flood", mockLogger.SaveCalls()[0].Response.CheckResults[0].Name)
	assert.True(t, mockLogger.SaveCalls()[0].Response.CheckResults[0].Spam)
	assert.Equal(t, []int{10, 20}, mockLogger.SaveCalls()[0].Response.CheckResults[0].ExtraDeleteIDs,
		"ExtraDeleteIDs must contain prior message IDs")

	// listener deleted both prior messages (async goroutine) and the triggering message itself
	require.Eventually(t, func() bool {
		deletedMu.Lock()
		defer deletedMu.Unlock()
		return len(deletedMessages) == 3
	}, time.Second, 10*time.Millisecond, "all three deletions should land")
	deletedMu.Lock()
	assert.Contains(t, deletedMessages, 10, "should delete prior message 1 from ExtraDeleteIDs")
	assert.Contains(t, deletedMessages, 20, "should delete prior message 2 from ExtraDeleteIDs")
	assert.Contains(t, deletedMessages, 30, "should delete the triggering spam message")
	deletedMu.Unlock()

	// user banned exactly once
	assert.Equal(t, []int64{1}, bannedUsers, "user 1 must be banned once on the third message")
}

func TestTelegramListener_DoWithForwarded(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{
		OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			t.Logf("on-message: %+v", msg)
			if msg.Text == "text 123" && msg.From.Username == "user" {
				return bot.Response{Send: true, Text: "bot's answer"}
			}

			// check for a forwarded message with no text
			if msg.WithForward && msg.Text == "" {
				return bot.Response{Send: true, Text: "detected forwarded spam"}
			}

			return bot.Response{}
		},
		UpdateSpamFunc: func(msg string) error {
			t.Logf("update-spam: %s", msg)
			return nil
		},
		RemoveApprovedUserFunc: func(id int64) error { return nil },
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        b,
		Group:      "gr",
		AdminGroup: "123",
		StartupMsg: "startup",
		SuperUsers: SuperUsers{"umputun"},
		Locator:    locator,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	err := l.Locator.AddMessage(ctx, "text 123", 123, 88, "user", 999999) // add message to locator
	require.NoError(t, err)

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat:          tbapi.Chat{ID: 123},
			Text:          "text 123",
			From:          &tbapi.User{UserName: "umputun", ID: 77},
			Date:          time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix(),
			ForwardOrigin: &tbapi.MessageOrigin{SenderUserName: "forwarded_name"},
			MessageID:     999999,
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err = l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	assert.Empty(t, mockLogger.SaveCalls())

	require.Len(t, mockAPI.SendCalls(), 2)
	assert.Equal(t, "startup", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
	assert.Contains(t, mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).Text, "detection results")
	assert.Equal(t, int64(123), mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).ChatID)

	require.Len(t, b.UpdateSpamCalls(), 1)
	assert.Equal(t, "text 123", b.UpdateSpamCalls()[0].Msg)

	assert.Len(t, mockAPI.RequestCalls(), 2)
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).ChatID)
	assert.Equal(t, 999999, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).MessageID)
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[1].C.(tbapi.BanChatMemberConfig).ChatID)
	assert.Equal(t, int64(88), mockAPI.RequestCalls()[1].C.(tbapi.BanChatMemberConfig).UserID)

	assert.Len(t, b.RemoveApprovedUserCalls(), 1)
	assert.Equal(t, int64(88), b.RemoveApprovedUserCalls()[0].ID)
}

func TestTelegramListener_DoIgnoresSuperuserCommandsFromOtherChats(t *testing.T) {
	tests := []struct {
		name, text      string
		chatID          int64
		wantFallthrough bool
	}{
		{name: "spam in testing chat", text: "/spam", chatID: 777},
		{name: "ban in testing chat", text: "ban", chatID: 777},
		{name: "warn in testing chat", text: "/warn", chatID: 777},
		{name: "spam in unlisted chat", text: "spam", chatID: 555},
		{name: "ordinary reply in testing chat", text: "thanks", chatID: 777, wantFallthrough: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: 123}, nil
				},
				SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil },
				RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
					return &tbapi.APIResponse{Ok: true}, nil
				},
				GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
			}
			botMock := &mocks.BotMock{
				OnMessageFunc:          func(msg bot.Message, checkOnly bool) bot.Response { return bot.Response{} },
				UpdateSpamFunc:         func(msg string) error { return nil },
				RemoveApprovedUserFunc: func(id int64) error { return nil },
				IsApprovedUserFunc:     func(userID int64) bool { return false },
			}
			locator, teardown := prepTestLocator(t)
			defer teardown()

			updChan := make(chan tbapi.Update, 1)
			updChan <- tbapi.Update{Message: &tbapi.Message{
				MessageID: 50, Chat: tbapi.Chat{ID: tt.chatID}, Text: tt.text,
				From: &tbapi.User{UserName: "superuser1", ID: 77},
				ReplyToMessage: &tbapi.Message{MessageID: 40, Chat: tbapi.Chat{ID: tt.chatID},
					From: &tbapi.User{ID: 666, UserName: "user"}, Text: "text 123"},
			}}
			close(updChan)
			mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

			l := TelegramListener{SpamLogger: mockLogger, TbAPI: mockAPI, Bot: botMock, Group: "gr",
				SuperUsers: SuperUsers{"superuser1"}, Locator: locator, TestingIDs: []int64{777},
				WarnMsg: "warning"}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			require.EqualError(t, l.Do(ctx), "telegram update chan closed")

			assert.Empty(t, mockAPI.RequestCalls(), "no delete, ban or restrict in the monitored group")
			assert.Empty(t, mockAPI.SendCalls(), "no warning or admin notice")
			if tt.wantFallthrough {
				require.Len(t, botMock.OnMessageCalls(), 1, "a non-command reply goes on to regular processing")
				assert.Equal(t, "thanks", botMock.OnMessageCalls()[0].Msg.Text)
			} else {
				assert.Empty(t, botMock.OnMessageCalls(), "no handler diagnostics and no spam check of the command")
			}
			assert.Empty(t, botMock.UpdateSpamCalls())
			assert.Empty(t, botMock.RemoveApprovedUserCalls())
			assert.Empty(t, mockLogger.SaveCalls())
		})
	}
}

func TestTelegramListener_DoWithDirectSpamReport(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	botMock := &mocks.BotMock{
		RemoveApprovedUserFunc: func(id int64) error {
			return nil
		},
		OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			t.Logf("on-message: %+v", msg)
			if msg.Text == "text 123" && msg.From.Username == "user" {
				return bot.Response{Send: true, Text: "bot's answer"}
			}
			return bot.Response{}
		},
		UpdateSpamFunc: func(msg string) error {
			t.Logf("update-spam: %s", msg)
			return nil
		},
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        botMock,
		Group:      "gr",
		StartupMsg: "startup",
		SuperUsers: SuperUsers{"superuser1"}, // include a test superuser
		Locator:    locator,
		// user reporting on, so the spam alias is live: this pins that procSuperReply still wins
		// for a superuser and the alias never steals an admin command
		ReportConfig: ReportConfig{Enabled: true, Storage: &mocks.ReportsMock{}, Threshold: 2},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat: tbapi.Chat{ID: 123},
			Text: "/SpAm",
			From: &tbapi.User{UserName: "superuser1", ID: 77},
			ReplyToMessage: &tbapi.Message{
				MessageID: 999999,
				From:      &tbapi.User{ID: 666, UserName: "user"},
				Text:      "text 123",
			},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)

	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	assert.Empty(t, mockLogger.SaveCalls())

	require.Len(t, mockAPI.SendCalls(), 2)
	assert.Equal(t, "startup", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
	assert.Contains(t, mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).Text, "detection results")
	assert.Contains(t, mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).Text, `the user banned by "superuser1"`)

	require.Len(t, botMock.OnMessageCalls(), 1)
	assert.Equal(t, "text 123", botMock.OnMessageCalls()[0].Msg.Text)
	assert.True(t, botMock.OnMessageCalls()[0].CheckOnly)

	require.Len(t, botMock.UpdateSpamCalls(), 1)
	assert.Equal(t, "text 123", botMock.UpdateSpamCalls()[0].Msg)

	require.Len(t, botMock.RemoveApprovedUserCalls(), 1)
	assert.Equal(t, int64(666), botMock.RemoveApprovedUserCalls()[0].ID)

	require.Len(t, mockAPI.RequestCalls(), 3)
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).ChatID)
	assert.Equal(t, 999999, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).MessageID)
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).ChatID)
	assert.Equal(t, 0, mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).MessageID)
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[2].C.(tbapi.BanChatMemberConfig).ChatID)
	assert.Equal(t, int64(666), mockAPI.RequestCalls()[2].C.(tbapi.BanChatMemberConfig).UserID)
}

func TestTelegramListener_DoWithDirectWarnReport(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{
		RemoveApprovedUserFunc: func(id int64) error {
			return nil
		},
		OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			t.Logf("on-message: %+v", msg)
			if msg.Text == "text 123" && msg.From.Username == "user" {
				return bot.Response{Send: true, Text: "bot's answer"}
			}
			return bot.Response{}
		},
		UpdateSpamFunc: func(msg string) error {
			t.Logf("update-spam: %s", msg)
			return nil
		},
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        b,
		Group:      "gr",
		StartupMsg: "startup",
		SuperUsers: SuperUsers{"superuser1"}, // include a test superuser
		Locator:    locator,
		WarnMsg:    "You've violated our rules",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat: tbapi.Chat{ID: 123},
			Text: "/wArn",
			From: &tbapi.User{UserName: "superuser1", ID: 77},
			ReplyToMessage: &tbapi.Message{
				MessageID: 999999,
				From:      &tbapi.User{ID: 666, UserName: "user"},
				Text:      "text 123",
			},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)

	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	assert.Empty(t, mockLogger.SaveCalls())

	require.Len(t, mockAPI.SendCalls(), 2)
	assert.Equal(t, "startup", mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).Text)
	assert.True(t, mockAPI.SendCalls()[0].C.(tbapi.MessageConfig).DisableNotification)
	assert.Contains(t, mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).Text, "warning from superuser1")
	assert.Contains(t, mockAPI.SendCalls()[1].C.(tbapi.MessageConfig).Text, `@user You've violated our rules`)

	require.Empty(t, b.OnMessageCalls())
	require.Empty(t, b.UpdateSpamCalls())
	require.Empty(t, b.RemoveApprovedUserCalls())

	require.Len(t, mockAPI.RequestCalls(), 2)
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).ChatID)
	assert.Equal(t, 999999, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).MessageID)
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).ChatID)
	assert.Equal(t, 0, mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).MessageID)
}

func TestTelegramListener_DoWithAdminUnBan(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			if mc, ok := c.(tbapi.MessageConfig); ok {
				return tbapi.Message{Text: mc.Text, From: &tbapi.User{UserName: "user"}}, nil
			}
			return tbapi.Message{}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{
		UpdateHamFunc: func(msg string) error {
			return nil
		},
		AddApprovedUserFunc: func(id int64, name string) error { return nil },
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        b,
		SuperUsers: SuperUsers{"admin"},
		Group:      "gr",
		Locator:    locator,
		AdminGroup: "123",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		CallbackQuery: &tbapi.CallbackQuery{
			Data: "777:999",
			Message: &tbapi.Message{
				MessageID:     987654,
				Chat:          tbapi.Chat{ID: 123},
				Text:          "unban user blah\n\nthis was the ham, not spam",
				From:          &tbapi.User{UserName: "user", ID: 999},
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix()},
			},
			From: &tbapi.User{UserName: "admin", ID: 1000},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, mockAPI.SendCalls(), 1)
	assert.Equal(t, 987654, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).MessageID)
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "by admin in ")
	require.Len(t, mockAPI.RequestCalls(), 2)
	assert.Equal(t, "accepted", mockAPI.RequestCalls()[0].C.(tbapi.CallbackConfig).Text)

	assert.Equal(t, int64(777), mockAPI.RequestCalls()[1].C.(tbapi.UnbanChatMemberConfig).UserID)
	require.Len(t, b.UpdateHamCalls(), 1)
	assert.Equal(t, "this was the ham, not spam", b.UpdateHamCalls()[0].Msg)
	require.Len(t, b.AddApprovedUserCalls(), 1)
	assert.Equal(t, int64(777), b.AddApprovedUserCalls()[0].ID)
}

func TestTelegramListener_DoWithAdminSoftUnBan(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			if mc, ok := c.(tbapi.MessageConfig); ok {
				return tbapi.Message{Text: mc.Text, From: &tbapi.User{UserName: "user"}}, nil
			}
			return tbapi.Message{}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{
		UpdateHamFunc: func(msg string) error {
			return nil
		},
		AddApprovedUserFunc: func(id int64, name string) error { return nil },
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger:  mockLogger,
		TbAPI:       mockAPI,
		Bot:         b,
		SuperUsers:  SuperUsers{"admin"},
		Group:       "gr",
		Locator:     locator,
		AdminGroup:  "123",
		SoftBanMode: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		CallbackQuery: &tbapi.CallbackQuery{
			Data: "777:999",
			Message: &tbapi.Message{
				MessageID:     987654,
				Chat:          tbapi.Chat{ID: 123},
				Text:          "unban user blah\n\nthis was the ham, not spam",
				From:          &tbapi.User{UserName: "user", ID: 999},
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix()},
			},
			From: &tbapi.User{UserName: "admin", ID: 1000},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, mockAPI.SendCalls(), 1)
	assert.Equal(t, 987654, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).MessageID)
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "by admin in ")
	require.Len(t, mockAPI.RequestCalls(), 2)
	assert.Equal(t, "accepted", mockAPI.RequestCalls()[0].C.(tbapi.CallbackConfig).Text)

	assert.Equal(t, int64(777), mockAPI.RequestCalls()[1].C.(tbapi.RestrictChatMemberConfig).UserID)
	assert.Equal(t, &tbapi.ChatPermissions{CanSendMessages: true, CanSendAudios: true, CanSendDocuments: true, CanSendPhotos: true,
		CanSendVideos: true, CanSendVideoNotes: true, CanSendVoiceNotes: true, CanSendPolls: true, CanReactToMessages: true,
		CanSendOtherMessages: true, CanAddWebPagePreviews: true, CanEditTag: true, CanChangeInfo: true, CanInviteUsers: true,
		CanPinMessages: true, CanManageTopics: true},
		mockAPI.RequestCalls()[1].C.(tbapi.RestrictChatMemberConfig).Permissions)
	require.Len(t, b.UpdateHamCalls(), 1)
	assert.Equal(t, "this was the ham, not spam", b.UpdateHamCalls()[0].Msg)
	require.Len(t, b.AddApprovedUserCalls(), 1)
	assert.Equal(t, int64(777), b.AddApprovedUserCalls()[0].ID)
}

func TestTelegramListener_DoWithAdminSoftUnBanEmptyText(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			if mc, ok := c.(tbapi.MessageConfig); ok {
				return tbapi.Message{Text: mc.Text, From: &tbapi.User{UserName: "user"}}, nil
			}
			return tbapi.Message{}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{
		UpdateHamFunc: func(msg string) error {
			return nil
		},
		AddApprovedUserFunc: func(id int64, name string) error { return nil },
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger:  mockLogger,
		TbAPI:       mockAPI,
		Bot:         b,
		SuperUsers:  SuperUsers{"admin"},
		Group:       "gr",
		Locator:     locator,
		AdminGroup:  "123",
		SoftBanMode: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		CallbackQuery: &tbapi.CallbackQuery{
			Data: "777:999",
			Message: &tbapi.Message{
				MessageID:     987654,
				Chat:          tbapi.Chat{ID: 123},
				Text:          "unban user blah\n\n",
				From:          &tbapi.User{UserName: "user", ID: 999},
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix()},
			},
			From: &tbapi.User{UserName: "admin", ID: 1000},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, mockAPI.SendCalls(), 1)
	assert.Equal(t, 987654, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).MessageID)
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "by admin in ")
	require.Len(t, mockAPI.RequestCalls(), 2)
	assert.Equal(t, "accepted", mockAPI.RequestCalls()[0].C.(tbapi.CallbackConfig).Text)

	assert.Equal(t, int64(777), mockAPI.RequestCalls()[1].C.(tbapi.RestrictChatMemberConfig).UserID)
	assert.Equal(t, &tbapi.ChatPermissions{CanSendMessages: true, CanSendAudios: true, CanSendDocuments: true, CanSendPhotos: true,
		CanSendVideos: true, CanSendVideoNotes: true, CanSendVoiceNotes: true, CanSendPolls: true, CanReactToMessages: true,
		CanSendOtherMessages: true, CanAddWebPagePreviews: true, CanEditTag: true, CanChangeInfo: true, CanInviteUsers: true,
		CanPinMessages: true, CanManageTopics: true},
		mockAPI.RequestCalls()[1].C.(tbapi.RestrictChatMemberConfig).Permissions)
	require.Empty(t, b.UpdateHamCalls())
	require.Len(t, b.AddApprovedUserCalls(), 1)
	assert.Equal(t, int64(777), b.AddApprovedUserCalls()[0].ID)
}

func TestTelegramListener_DoWithAdminUnBan_Training(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			if mc, ok := c.(tbapi.MessageConfig); ok {
				return tbapi.Message{Text: mc.Text, From: &tbapi.User{UserName: "user"}}, nil
			}
			return tbapi.Message{}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{
		UpdateHamFunc: func(msg string) error {
			return nil
		},
		AddApprovedUserFunc: func(id int64, name string) error { return nil },
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger:   mockLogger,
		TbAPI:        mockAPI,
		Bot:          b,
		SuperUsers:   SuperUsers{"admin"},
		Group:        "gr",
		Locator:      locator,
		AdminGroup:   "123",
		TrainingMode: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		CallbackQuery: &tbapi.CallbackQuery{
			Data: "777:999",
			Message: &tbapi.Message{
				MessageID:     987654,
				Chat:          tbapi.Chat{ID: 123},
				Text:          "unban user blah\n\nthis was the ham, not spam",
				From:          &tbapi.User{UserName: "user", ID: 999},
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix()},
			},
			From: &tbapi.User{UserName: "admin", ID: 1000},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, mockAPI.SendCalls(), 1)
	assert.Equal(t, 987654, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).MessageID)
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "by admin in ")
	require.Len(t, mockAPI.RequestCalls(), 1)
	assert.Equal(t, "accepted", mockAPI.RequestCalls()[0].C.(tbapi.CallbackConfig).Text)
	require.Len(t, b.UpdateHamCalls(), 1)
	assert.Equal(t, "this was the ham, not spam", b.UpdateHamCalls()[0].Msg)
	require.Len(t, b.AddApprovedUserCalls(), 1)
	assert.Equal(t, int64(777), b.AddApprovedUserCalls()[0].ID)
}

func TestTelegramListener_DoWithAdminUnBanConfirmation(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			if mc, ok := c.(tbapi.MessageConfig); ok {
				return tbapi.Message{Text: mc.Text, From: &tbapi.User{UserName: "user"}}, nil
			}
			return tbapi.Message{}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{
		UpdateHamFunc: func(msg string) error {
			return nil
		},
		AddApprovedUserFunc: func(id int64, name string) error { return nil },
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        b,
		SuperUsers: SuperUsers{"admin"},
		Group:      "gr",
		Locator:    locator,
		AdminGroup: "123",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		CallbackQuery: &tbapi.CallbackQuery{
			Data: "?777", // ? means confirmation
			Message: &tbapi.Message{
				MessageID:     987654,
				Chat:          tbapi.Chat{ID: 123},
				Text:          "unban user blah\n\nthis was the ham, not spam",
				From:          &tbapi.User{UserName: "user", ID: 999},
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix()},
			},
			From: &tbapi.User{UserName: "admin", ID: 1000},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, mockAPI.SendCalls(), 1)
	assert.Equal(t, 987654, mockAPI.SendCalls()[0].C.(tbapi.EditMessageReplyMarkupConfig).MessageID)
	kb := mockAPI.SendCalls()[0].C.(tbapi.EditMessageReplyMarkupConfig).ReplyMarkup.InlineKeyboard
	assert.Len(t, kb[0], 2, " tow yes/no buttons")
	assert.Empty(t, mockAPI.RequestCalls())
	assert.Empty(t, b.UpdateHamCalls())
	require.Empty(t, b.AddApprovedUserCalls())
}

func TestTelegramListener_DoWithAdminUnbanDecline(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			if mc, ok := c.(tbapi.MessageConfig); ok {
				return tbapi.Message{Text: mc.Text, From: &tbapi.User{UserName: "user"}}, nil
			}
			return tbapi.Message{}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{
		UpdateSpamFunc: func(msg string) error {
			return nil
		},
		AddApprovedUserFunc: func(id int64, name string) error { return nil },
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        b,
		SuperUsers: SuperUsers{"admin"},
		Group:      "gr",
		Locator:    locator,
		AdminGroup: "123",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		CallbackQuery: &tbapi.CallbackQuery{
			Data: "+999:987654", // + means unban declined
			Message: &tbapi.Message{
				MessageID:     987654,
				Chat:          tbapi.Chat{ID: 123},
				Text:          "unban user blah\n\nthis was the ham, not spam",
				From:          &tbapi.User{UserName: "user", ID: 999},
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix()},
			},
			From: &tbapi.User{UserName: "admin", ID: 1000},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, mockAPI.SendCalls(), 1)
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "unban user blah")
	kb := mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).ReplyMarkup.InlineKeyboard
	assert.Empty(t, kb, "buttons cleared")
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "confirmed by admin in ")
	assert.Empty(t, mockAPI.RequestCalls())
	assert.Len(t, b.UpdateSpamCalls(), 1)
	assert.Empty(t, b.UpdateHamCalls())
	require.Empty(t, b.AddApprovedUserCalls())
}

func TestTelegramListener_DoWithAdminBanConfirmedTraining(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			if mc, ok := c.(tbapi.MessageConfig); ok {
				return tbapi.Message{Text: mc.Text, From: &tbapi.User{UserName: "user"}}, nil
			}
			return tbapi.Message{}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{
		UpdateSpamFunc: func(msg string) error {
			return nil
		},
		AddApprovedUserFunc: func(id int64, name string) error { return nil },
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger:   mockLogger,
		TbAPI:        mockAPI,
		Bot:          b,
		SuperUsers:   SuperUsers{"admin"},
		Group:        "gr",
		Locator:      locator,
		AdminGroup:   "123",
		TrainingMode: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		CallbackQuery: &tbapi.CallbackQuery{
			Data: "+999:987654", // + means unban declined
			Message: &tbapi.Message{
				MessageID:     987654,
				Chat:          tbapi.Chat{ID: 123},
				Text:          "unban user blah\n\nthis was the ham, not spam",
				From:          &tbapi.User{UserName: "user", ID: 999},
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix()},
			},
			From: &tbapi.User{UserName: "admin", ID: 1000},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, mockAPI.SendCalls(), 2)
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "unban user blah")
	kb := mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).ReplyMarkup.InlineKeyboard
	assert.Empty(t, kb, "buttons cleared")
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "confirmed by admin in ")
	require.Len(t, mockAPI.RequestCalls(), 2)
	assert.Equal(t, int64(999), mockAPI.RequestCalls()[0].C.(tbapi.BanChatMemberConfig).UserID, "user banned")
	assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.BanChatMemberConfig).ChatID, "chat id")
	assert.Equal(t, 987654, mockAPI.RequestCalls()[1].C.(tbapi.DeleteMessageConfig).MessageID, "message deleted")

	assert.Len(t, b.UpdateSpamCalls(), 1)
	assert.Empty(t, b.UpdateHamCalls())
	require.Empty(t, b.AddApprovedUserCalls())
}

func TestTelegramListener_DoWithAdminShowInfo(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			if mc, ok := c.(tbapi.MessageConfig); ok {
				return tbapi.Message{Text: mc.Text, From: &tbapi.User{UserName: "user"}}, nil
			}
			return tbapi.Message{}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}
	b := &mocks.BotMock{}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        b,
		SuperUsers: SuperUsers{"admin"},
		Group:      "gr",
		Locator:    locator,
		AdminGroup: "123",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		CallbackQuery: &tbapi.CallbackQuery{
			Data: "!999:987654", // ! means we show info
			Message: &tbapi.Message{
				MessageID:     987654,
				Chat:          tbapi.Chat{ID: 123},
				Text:          "unban user blah\n\nthis was the spam",
				From:          &tbapi.User{UserName: "user", ID: 999},
				ForwardOrigin: &tbapi.MessageOrigin{Date: time.Date(2020, 2, 11, 19, 35, 55, 9, time.UTC).Unix()},
			},
			From: &tbapi.User{UserName: "admin", ID: 1000},
		},
	}
	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Locator.AddSpam(ctx, 999, []spamcheck.Response{{Name: "rule1", Spam: true, Details: "details1"},
		{Name: "rule2", Spam: true, Details: "details2"}})
	require.NoError(t, err)

	err = l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")
	require.Len(t, mockAPI.SendCalls(), 1)
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "unban user blah")
	kb := mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).ReplyMarkup.InlineKeyboard
	assert.Empty(t, kb, "buttons cleared")
	assert.Contains(t, mockAPI.SendCalls()[0].C.(tbapi.EditMessageTextConfig).Text, "\n\nspam detection results\n- rule1: spam, details1\n- rule2: spam, details2")
	assert.Empty(t, mockAPI.RequestCalls())
	assert.Empty(t, b.UpdateSpamCalls())
	assert.Empty(t, b.UpdateHamCalls())
	require.Empty(t, b.AddApprovedUserCalls())
}

func TestTelegramListener_DoWithProcNewChatMemberMessage(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}
	b := &mocks.BotMock{OnJoinFunc: func(bot.User) bot.Response { return bot.Response{} }}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		TbAPI:      mockAPI,
		Bot:        b,
		SuperUsers: SuperUsers{"admin"},
		Group:      "gr",
		Locator:    locator,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat:           tbapi.Chat{ID: 123},
			From:           &tbapi.User{UserName: "new_user", ID: 321},
			NewChatMembers: []tbapi.User{{UserName: "new_user", ID: 321}},
			MessageID:      22,
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")

	meta, found := l.Locator.Message(ctx, "new_123_321")
	assert.True(t, found)
	assert.Equal(t, int64(321), meta.UserID)
	assert.Equal(t, 22, meta.MsgID)
	assert.Empty(t, meta.UserName)
	assert.Equal(t, int64(123), meta.ChatID)

}

func TestTelegramListener_DoWithProcLeftChatMemberMessage(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{}, nil
		},
	}
	b := &mocks.BotMock{}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		TbAPI:               mockAPI,
		Bot:                 b,
		SuperUsers:          SuperUsers{"admin"},
		Group:               "gr",
		Locator:             locator,
		SuppressJoinMessage: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Minute)
	defer cancel()

	//nolint
	t.Run("user has left the chat by himself", func(t *testing.T) {
		mockAPI.ResetCalls()
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat:           tbapi.Chat{ID: 123},
				From:           &tbapi.User{UserName: "new_user", ID: 321},
				LeftChatMember: &tbapi.User{UserName: "new_user", ID: 321},
				MessageID:      22,
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		assert.EqualError(t, err, "telegram update chan closed")
		assert.Equal(t, 0, len(mockAPI.SendCalls()))
		require.Equal(t, 0, len(mockAPI.RequestCalls()))
	})

	//nolint
	t.Run("user has left the chat by admin, we don't have a message about joining", func(t *testing.T) {
		mockAPI.ResetCalls()
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat:           tbapi.Chat{ID: 123},
				From:           &tbapi.User{UserName: "new_user", ID: 999},
				LeftChatMember: &tbapi.User{UserName: "new_user", ID: 321},
				MessageID:      22,
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		assert.EqualError(t, err, "telegram update chan closed")
		assert.Equal(t, 0, len(mockAPI.SendCalls()))
		require.Equal(t, 0, len(mockAPI.RequestCalls()))
	})

	//nolint
	t.Run("user has left the chat by admin, we have a message about joining", func(t *testing.T) {
		mockAPI.ResetCalls()
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat:           tbapi.Chat{ID: 123},
				From:           &tbapi.User{UserName: "new_user", ID: 999},
				LeftChatMember: &tbapi.User{UserName: "new_user", ID: 321},
				MessageID:      22,
			},
		}

		err := locator.AddMessage(ctx, "new_123_321", 123, 321, "", 21)
		require.NoError(t, err)

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err = l.Do(ctx)
		assert.EqualError(t, err, "telegram update chan closed")
		assert.Equal(t, 0, len(mockAPI.SendCalls()))
		require.Equal(t, 1, len(mockAPI.RequestCalls()))
		assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).ChatID)
		assert.Equal(t, 21, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).MessageID)
	})

	//nolint
	t.Run("user has left the chat by admin, we have a message about joining, SuppressJoinMessage = false", func(t *testing.T) {
		mockAPI.ResetCalls()
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat:           tbapi.Chat{ID: 123},
				From:           &tbapi.User{UserName: "new_user", ID: 999},
				LeftChatMember: &tbapi.User{UserName: "new_user", ID: 321},
				MessageID:      22,
			},
		}

		suppressJoinMessage := l.SuppressJoinMessage
		defer func() {
			l.SuppressJoinMessage = suppressJoinMessage
		}()
		l.SuppressJoinMessage = false

		err := locator.AddMessage(ctx, "new_123_321", 123, 321, "", 21)
		require.NoError(t, err)

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err = l.Do(ctx)
		assert.EqualError(t, err, "telegram update chan closed")
		assert.Equal(t, 0, len(mockAPI.SendCalls()))
		require.Equal(t, 0, len(mockAPI.RequestCalls()))
	})

	//nolint
	t.Run("error from procLeftChatMemberMessage", func(t *testing.T) {
		mockAPI.ResetCalls()

		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat:           tbapi.Chat{ID: 123},
				From:           &tbapi.User{UserName: "new_user", ID: 999},
				LeftChatMember: &tbapi.User{UserName: "new_user", ID: 321},
				MessageID:      22,
			},
		}

		err := locator.AddMessage(ctx, "new_123_321", 123, 321, "", 21)
		require.NoError(t, err)

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }
		oldRequestFunc := mockAPI.RequestFunc
		mockAPI.RequestFunc = func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return nil, errors.New("some error")
		}
		defer func() {
			mockAPI.RequestFunc = oldRequestFunc
		}()

		err = l.Do(ctx)
		assert.EqualError(t, err, "telegram update chan closed")
		assert.Equal(t, 0, len(mockAPI.SendCalls()))
		require.Equal(t, 1, len(mockAPI.RequestCalls()))
		assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).ChatID)
		assert.Equal(t, 21, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).MessageID)
	})

}

func TestTelegramListener_isChatAllowed(t *testing.T) {
	testCases := []struct {
		name       string
		fromChat   int64
		chatID     int64
		testingIDs []int64
		expect     bool
	}{
		{
			name:       "Chat is allowed - fromChat equals chatID",
			fromChat:   123,
			chatID:     123,
			testingIDs: []int64{},
			expect:     true,
		},
		{
			name:       "Chat is allowed - fromChat in testingIDs",
			fromChat:   456,
			chatID:     123,
			testingIDs: []int64{456},
			expect:     true,
		},
		{
			name:       "Chat is not allowed",
			fromChat:   789,
			chatID:     123,
			testingIDs: []int64{456},
			expect:     false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			listener := TelegramListener{
				chatID:     tc.chatID,
				TestingIDs: tc.testingIDs,
			}
			result := listener.isChatAllowed(tc.fromChat)
			assert.Equal(t, tc.expect, result)
		})
	}
}

func TestTelegramListener_isAdminChat(t *testing.T) {
	testCases := []struct {
		name     string
		fromChat int64
		fromUser string
		fromID   int64
		chatID   int64
		expect   bool
	}{
		{
			name:     "allowed, fromUser is superuser and fromChat equals chatID",
			fromChat: 123,
			chatID:   123,
			fromUser: "umputun",
			expect:   true,
		},
		{
			name:     "not allowed, fromUser is superuser and fromChat is not chatID",
			fromChat: 456,
			chatID:   123777,
			fromUser: "umputun",
			expect:   false,
		},
		{
			name:     "not allowed, fromUser is not superuser and fromChat is chatID",
			fromChat: 456,
			chatID:   123,
			fromUser: "user",
			expect:   false,
		},
		{
			name:     "not allowed, fromUser is not superuser but fromChat is chatID",
			fromChat: 123,
			chatID:   123,
			fromUser: "user",
			expect:   false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			listener := TelegramListener{
				adminChatID: tc.chatID,
				SuperUsers:  SuperUsers{"umputun"},
			}
			result := listener.isAdminChat(tc.fromChat, tc.fromUser, tc.fromID)
			assert.Equal(t, tc.expect, result)
		})
	}
}

func TestSuperUser_IsSuper(t *testing.T) {
	tests := []struct {
		name     string
		super    SuperUsers
		userName string
		userID   int64
		want     bool
	}{
		{
			name:     "User is a super user",
			super:    SuperUsers{"Alice", "Bob"},
			userName: "Alice",
			want:     true,
		},
		{
			name:     "User is a super user by ID",
			super:    SuperUsers{"Alice", "Bob", "123"},
			userName: "blah",
			userID:   123,
			want:     true,
		},
		{
			name:     "User is not a super user",
			super:    SuperUsers{"Alice", "Bob"},
			userName: "Charlie",
			want:     false,
		},
		{
			name:   "User is not a super user ny ID",
			super:  SuperUsers{"Alice", "Bob", "123"},
			userID: 789,
			want:   false,
		},
		{
			name:     "User is a super user with slash prefix",
			super:    SuperUsers{"/Alice", "Bob"},
			userName: "Alice",
			want:     true,
		},
		{
			name:     "User is not a super user with slash prefix",
			super:    SuperUsers{"/Alice", "Bob"},
			userName: "Charlie",
			want:     false,
		},
		{name: "User without username is a super user by ID", super: SuperUsers{"Alice", "123"}, userID: 123, want: true},
		// SUPER_USER="Alice," leaves an empty entry after the env split
		{name: "User without username does not match an empty entry", super: SuperUsers{"Alice", ""}, userID: 789, want: false},
		{name: "User without username does not match a bare slash entry", super: SuperUsers{"/"}, userID: 789, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.super.IsSuper(tt.userName, tt.userID))
		})
	}
}

func TestUpdateSupers(t *testing.T) {
	tests := []struct {
		name            string
		superUsers      SuperUsers
		chatAdmins      []tbapi.ChatMember
		adminFetchError error
		expectedResult  []string
		expectedErr     bool
	}{
		{
			name:           "empty admins",
			chatAdmins:     make([]tbapi.ChatMember, 0),
			expectedResult: make([]string, 0),
			expectedErr:    false,
		},
		{
			name:           "non-empty admin usernames",
			chatAdmins:     []tbapi.ChatMember{{User: &tbapi.User{UserName: "", ID: 1}}, {User: &tbapi.User{UserName: "admin2", ID: 2}}},
			expectedResult: []string{"1", "2"},
			expectedErr:    false,
		},
		{
			name: "non-empty admin user ids",
			chatAdmins: []tbapi.ChatMember{
				{User: &tbapi.User{UserName: "admin1", ID: 21}},
				{User: &tbapi.User{UserName: "admin2", ID: 22}}},
			expectedResult: []string{"21", "22"},
			expectedErr:    false,
		},
		{
			name:       "non-empty admin usernames, existing supers",
			superUsers: SuperUsers{"super1"},
			chatAdmins: []tbapi.ChatMember{
				{User: &tbapi.User{UserName: "admin1", ID: 1}},
				{User: &tbapi.User{UserName: "admin2", ID: 2}}},
			expectedResult: []string{"super1", "1", "2"},
			expectedErr:    false,
		},
		{
			name:       "non-empty admin usernames, existing supers with duplicate",
			superUsers: SuperUsers{"admin1"},
			chatAdmins: []tbapi.ChatMember{
				{User: &tbapi.User{UserName: "admin1", ID: 1}},
				{User: &tbapi.User{UserName: "admin2", ID: 2}}},
			expectedResult: []string{"admin1", "2"},
			expectedErr:    false,
		},
		{
			name: "admin usernames with empty string",
			chatAdmins: []tbapi.ChatMember{
				{User: &tbapi.User{UserName: "admin1", ID: 1}},
				{User: &tbapi.User{UserName: ""}},
				{User: &tbapi.User{UserName: "admin2", ID: 2}}},
			expectedResult: []string{"1", "2"},
			expectedErr:    false,
		},
		{
			name:            "fetching admins returns error",
			chatAdmins:      []tbapi.ChatMember{},
			adminFetchError: errors.New("fetch error"),
			expectedResult:  []string{},
			expectedErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &TelegramListener{
				TbAPI: &mocks.TbAPIMock{
					GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
						return tt.chatAdmins, tt.adminFetchError
					},
				},
				SuperUsers: tt.superUsers,
			}

			err := l.updateSupers()
			if tt.expectedErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.ElementsMatch(t, tt.expectedResult, l.SuperUsers, "Expected: %v, got: %v", tt.expectedResult, l.SuperUsers)
			}
		})
	}
}

func TestProcNewChatMemberMessage(t *testing.T) {
	type addMessageArgs struct {
		Msg      string
		ChatID   int64
		UserID   int64
		UserName string
		MsgID    int
	}

	tests := []struct {
		name                   string
		update                 tbapi.Update
		expectedError          bool
		expectedAddMessageArgs []addMessageArgs
		AddMessageMockReturn   error
	}{
		{
			name: "new chat member added by admin successfully",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat: tbapi.Chat{ID: 123},
					From: &tbapi.User{UserName: "superuser1", ID: 77},
					NewChatMembers: []tbapi.User{
						{ID: 88, UserName: "user1"},
					},
					MessageID: 22,
				},
			},
			expectedError: false,
			expectedAddMessageArgs: []addMessageArgs{
				{
					Msg:      "new_123_88",
					ChatID:   123,
					UserID:   88,
					UserName: "",
					MsgID:    22,
				},
			},
		},
		{
			name: "new chat member self joined successfully",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat: tbapi.Chat{ID: 123},
					From: &tbapi.User{UserName: "user1", ID: 88},
					NewChatMembers: []tbapi.User{
						{ID: 88, UserName: "user1"},
					},
					MessageID: 22,
				},
			},
			expectedError: false,
			expectedAddMessageArgs: []addMessageArgs{
				{
					Msg:      "new_123_88",
					ChatID:   123,
					UserID:   88,
					UserName: "",
					MsgID:    22,
				},
			},
		},
		{
			name: "2 new chat member joined successfully",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat: tbapi.Chat{ID: 123},
					From: &tbapi.User{UserName: "superuser1", ID: 77},
					NewChatMembers: []tbapi.User{
						{ID: 88, UserName: "user1"},
						{ID: 99, UserName: "user1"},
					},
					MessageID: 22,
				},
			},
			expectedError:          false,
			expectedAddMessageArgs: []addMessageArgs{},
		},
		{
			name: "empty chat members in the message",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat:           tbapi.Chat{ID: 123},
					NewChatMembers: []tbapi.User{},
				},
			},
			expectedError:          false,
			expectedAddMessageArgs: []addMessageArgs{},
		},
		{
			name: "message from unauthorized chat",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat: tbapi.Chat{ID: 999},
					NewChatMembers: []tbapi.User{
						{ID: 88, UserName: "user1"},
					},
				},
			},
			expectedError:          false,
			expectedAddMessageArgs: []addMessageArgs{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			locator, teardown := prepTestLocator(t)
			defer teardown()

			l := &TelegramListener{
				Locator: locator,
				chatID:  123,
			}

			err := l.procNewChatMemberMessage(tt.update)
			if tt.expectedError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			for _, args := range tt.expectedAddMessageArgs {
				msgMeta, found := l.Locator.Message(context.Background(), args.Msg)
				assert.True(t, found)
				assert.Equal(t, args.ChatID, msgMeta.ChatID)
				assert.Equal(t, args.UserID, msgMeta.UserID)
				assert.Equal(t, args.UserName, msgMeta.UserName)
				assert.Equal(t, args.MsgID, msgMeta.MsgID)
			}
		})
	}
}

func TestProcLeftChatMemberMessage(t *testing.T) {
	type deleteMessageArgs struct {
		ChatID int64
		MsgID  int
	}

	tests := []struct {
		name                       string
		update                     tbapi.Update
		expectedError              bool
		expectedDeleteMessageArgs  deleteMessageArgs
		expectedDeleteMessageCalls int
		returnErrorInRequest       bool
	}{
		{
			name: "new chat member kick by admin successfully",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat:           tbapi.Chat{ID: 123},
					From:           &tbapi.User{UserName: "superuser1", ID: 77},
					LeftChatMember: &tbapi.User{ID: 88, UserName: "user1"},
					MessageID:      22,
				},
			},
			expectedError: false,
			expectedDeleteMessageArgs: deleteMessageArgs{
				ChatID: 123,
				MsgID:  20,
			},
			expectedDeleteMessageCalls: 1,
		},
		{
			name: "new chat member left self successfully",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat:           tbapi.Chat{ID: 123},
					From:           &tbapi.User{UserName: "user1", ID: 88},
					LeftChatMember: &tbapi.User{ID: 88, UserName: "user1"},
					MessageID:      22,
				},
			},
			expectedError:              false,
			expectedDeleteMessageArgs:  deleteMessageArgs{},
			expectedDeleteMessageCalls: 0,
		},
		{
			name: "message from unauthorized chat",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat:           tbapi.Chat{ID: 999},
					LeftChatMember: &tbapi.User{ID: 88, UserName: "user1"},
				},
			},
			expectedError:              false,
			expectedDeleteMessageArgs:  deleteMessageArgs{},
			expectedDeleteMessageCalls: 0,
		},
		{
			name: "no new message in the chat found",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat:           tbapi.Chat{ID: 123},
					LeftChatMember: &tbapi.User{ID: 88, UserName: "user1"},
					From:           &tbapi.User{ID: 77, UserName: "superuser1"},
				},
			},
			expectedError:              false,
			expectedDeleteMessageArgs:  deleteMessageArgs{},
			expectedDeleteMessageCalls: 0,
		},
		{
			name: "failed to delete new chat member message",
			update: tbapi.Update{
				Message: &tbapi.Message{
					Chat:           tbapi.Chat{ID: 123},
					LeftChatMember: &tbapi.User{ID: 88, UserName: "user1"},
					From:           &tbapi.User{ID: 77, UserName: "superuser1"},
				},
			},
			expectedError: true,
			expectedDeleteMessageArgs: deleteMessageArgs{
				ChatID: 123,
				MsgID:  20,
			},
			expectedDeleteMessageCalls: 1,
			returnErrorInRequest:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {

			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: 123}, nil
				},
				SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
					return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
				},
				RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
					if tt.returnErrorInRequest {
						return nil, errors.New("request error")
					}
					return &tbapi.APIResponse{}, nil
				},
			}

			locator, teardown := prepTestLocator(t)
			defer teardown()

			l := &TelegramListener{
				Locator: locator,
				chatID:  123,
				TbAPI:   mockAPI,
			}

			if tt.expectedDeleteMessageArgs.ChatID != 0 && tt.expectedDeleteMessageArgs.MsgID != 0 {
				msg := fmt.Sprintf("new_%d_%d", tt.expectedDeleteMessageArgs.ChatID, tt.update.Message.LeftChatMember.ID)
				err := l.Locator.AddMessage(context.Background(), msg, tt.expectedDeleteMessageArgs.ChatID,
					tt.update.Message.LeftChatMember.ID, "", tt.expectedDeleteMessageArgs.MsgID)
				require.NoError(t, err)
			}

			err := l.procLeftChatMemberMessage(tt.update)
			if tt.expectedError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			require.Len(t, mockAPI.RequestCalls(), tt.expectedDeleteMessageCalls)
			if tt.expectedDeleteMessageCalls == 1 {
				assert.Equal(t, tt.expectedDeleteMessageArgs.ChatID, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).ChatID)
				assert.Equal(t, tt.expectedDeleteMessageArgs.MsgID, mockAPI.RequestCalls()[0].C.(tbapi.DeleteMessageConfig).MessageID)
			}
		})
	}
}

func prepTestLocator(t *testing.T) (loc *storage.Locator, teardown func()) {
	f, err := os.CreateTemp("", "locator")
	require.NoError(t, err)
	db, err := engine.NewSqlite(f.Name(), "gr1")
	require.NoError(t, err)

	loc, err = storage.NewLocator(context.Background(), 10*time.Minute, 100, db)
	require.NoError(t, err)
	return loc, func() {
		_ = os.Remove(f.Name())
	}
}

func TestTelegramListener_ForwardedGiveaway(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) { return nil, nil },
	}

	// create bot mock that will detect forwarded messages with no text
	botMock := &mocks.BotMock{
		OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			t.Logf("on-message: %+v", msg)
			if msg.WithForward && msg.Text == "" {
				// this is the important check - we expect forwarded messages with no text to be processed
				return bot.Response{
					Send:          true,
					Text:          "detected forwarded spam",
					BanInterval:   bot.PermanentBanDuration,
					User:          bot.User{ID: 456, Username: "spammer"},
					DeleteReplyTo: true,
				}
			}
			return bot.Response{}
		},
	}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        botMock,
		Group:      "gr",
		AdminGroup: "987654321",
		Locator:    locator,
		SuperUsers: SuperUsers{"super"},
		chatID:     123, // set chat ID to match the message chat ID
	}

	// create a synthetic forwarded message with no text (like a giveaway message)
	update := tbapi.Update{
		Message: &tbapi.Message{
			Chat:          tbapi.Chat{ID: 123},
			From:          &tbapi.User{ID: 456, UserName: "spammer"},
			Date:          time.Now().Unix(),
			Text:          "",                     // empty text
			ForwardOrigin: &tbapi.MessageOrigin{}, // has forward origin
			MessageID:     789,
		},
	}

	// test if the message is processed
	err := l.procEvents(update)
	require.NoError(t, err)

	// verify bot.OnMessage was called with the message
	require.Len(t, botMock.OnMessageCalls(), 1)
	assert.True(t, botMock.OnMessageCalls()[0].Msg.WithForward)
	assert.Empty(t, botMock.OnMessageCalls()[0].Msg.Text)
	assert.Equal(t, int64(456), botMock.OnMessageCalls()[0].Msg.From.ID)

	// verify ban was requested
	require.Len(t, mockAPI.RequestCalls(), 1)
	assert.Equal(t, int64(456), mockAPI.RequestCalls()[0].C.(tbapi.BanChatMemberConfig).UserID)

	// verify spam logger was called
	require.Len(t, mockLogger.SaveCalls(), 1)
}

func TestTelegramListener_TextlessAttachmentIntake(t *testing.T) {
	document := &tbapi.Document{FileID: "doc1"}
	contact := &tbapi.Contact{PhoneNumber: "+15550001111", FirstName: "Scam", UserID: 777}
	audio := &tbapi.Audio{FileID: "audio1"}
	sticker := &tbapi.Sticker{FileID: "sticker1", SetName: "xcvgf45kjhg"}
	tests := []struct {
		name           string
		document       *tbapi.Document
		contact        *tbapi.Contact
		audio          *tbapi.Audio
		sticker        *tbapi.Sticker
		admitDocuments bool
		admitContacts  bool
		admitAudio     bool
		admitStickers  bool
		wantChecked    bool
	}{
		{name: "document, documents check on", document: document, admitDocuments: true, wantChecked: true},
		{name: "document, documents check off", document: document, wantChecked: false},
		{name: "document, only contact check on", document: document, admitContacts: true, wantChecked: false},
		{name: "contact, contact check on", contact: contact, admitContacts: true, wantChecked: true},
		{name: "contact, contact check off", contact: contact, wantChecked: false},
		{name: "contact, only documents check on", contact: contact, admitDocuments: true, wantChecked: false},
		{name: "audio, audio check on", audio: audio, admitAudio: true, wantChecked: true},
		{name: "audio, audio check off", audio: audio, wantChecked: false},
		{name: "audio, only contact check on", audio: audio, admitContacts: true, wantChecked: false},
		{name: "document, only audio check on", document: document, admitAudio: true, wantChecked: false},
		{name: "sticker, sticker check on", sticker: sticker, admitStickers: true, wantChecked: true},
		{name: "sticker, sticker check off", sticker: sticker, wantChecked: false},
		{name: "sticker, only documents check on", sticker: sticker, admitDocuments: true, wantChecked: false},
		{name: "document, only sticker check on", document: document, admitStickers: true, wantChecked: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: 123}, nil
				},
				GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
			}
			botMock := &mocks.BotMock{
				OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response { return bot.Response{} },
			}

			locator, teardown := prepTestLocator(t)
			defer teardown()

			l := TelegramListener{
				SpamLogger:     mockLogger,
				TbAPI:          mockAPI,
				Bot:            botMock,
				Group:          "gr",
				Locator:        locator,
				SuperUsers:     SuperUsers{"super"},
				chatID:         123,
				AdmitDocuments: tt.admitDocuments,
				AdmitContacts:  tt.admitContacts,
				AdmitAudio:     tt.admitAudio,
				AdmitStickers:  tt.admitStickers,
			}

			update := tbapi.Update{
				Message: &tbapi.Message{
					Chat:      tbapi.Chat{ID: 123},
					From:      &tbapi.User{ID: 456, UserName: "user"},
					Date:      time.Now().Unix(),
					Document:  tt.document,
					Contact:   tt.contact,
					Audio:     tt.audio,
					Sticker:   tt.sticker,
					MessageID: 789,
				},
			}

			err := l.procEvents(update)
			require.NoError(t, err)

			if !tt.wantChecked {
				assert.Empty(t, botMock.OnMessageCalls())
				count, cErr := locator.CountUserMessages(context.Background(), "456")
				require.NoError(t, cErr)
				assert.Equal(t, 0, count, "text-less attachment must not be stored in the locator")
				return
			}

			require.Len(t, botMock.OnMessageCalls(), 1)
			got := botMock.OnMessageCalls()[0].Msg
			assert.Equal(t, tt.document != nil, got.WithDocument)
			assert.Equal(t, tt.contact != nil, got.WithContact)
			assert.Equal(t, tt.audio != nil, got.WithAudio)
			assert.Equal(t, tt.sticker != nil, got.WithSticker)
			assert.Empty(t, got.Text)
			count, cErr := locator.CountUserMessages(context.Background(), "456")
			require.NoError(t, cErr)
			assert.Equal(t, 1, count, "admitted attachment must be stored in the locator")
		})
	}
}

func TestTelegramListener_AlbumSiblingSkip(t *testing.T) {
	type item struct {
		caption       string
		photo         bool
		video         bool
		group         string
		from          int64
		senderChat    int64
		edit          bool
		forward       bool
		externalReply bool
		spam          bool
	}
	hamPhoto := item{caption: "look at this", photo: true, group: "g1", from: 456}
	bare := item{photo: true, group: "g1", from: 456}
	tests := []struct {
		name        string
		items       []item
		wantChecked bool
	}{
		{name: "captioned photo album, caption-less sibling skipped", items: []item{hamPhoto, bare}, wantChecked: false},
		{name: "captioned video album, caption-less sibling skipped",
			items:       []item{{caption: "look at this", video: true, group: "g1", from: 456}, {video: true, group: "g1", from: 456}},
			wantChecked: false},
		{name: "spam first item, sibling checked", items: []item{{caption: "buy now", photo: true, group: "g1", from: 456, spam: true}, bare},
			wantChecked: true},
		{name: "spam item after ham item, sibling checked",
			items: []item{hamPhoto, {caption: "buy now", photo: true, group: "g1", from: 456, spam: true}, bare}, wantChecked: true},
		{name: "spam video after ham photo, photo sibling checked",
			items: []item{hamPhoto, {caption: "buy now", video: true, group: "g1", from: 456, spam: true}, bare}, wantChecked: true},
		{name: "ham item after spam item, sibling checked",
			items: []item{hamPhoto, {caption: "buy now", photo: true, group: "g1", from: 456, spam: true},
				{caption: "and this", photo: true, group: "g1", from: 456}, bare}, wantChecked: true},
		{name: "caption-less first item, sibling checked", items: []item{bare, bare}, wantChecked: true},
		{name: "later ham video replaces photo exemption",
			items: []item{hamPhoto, {caption: "and this", video: true, group: "g1", from: 456}, bare}, wantChecked: true},
		{name: "other media group, checked", items: []item{hamPhoto, {photo: true, group: "g2", from: 456}}, wantChecked: true},
		{name: "other sender, checked", items: []item{hamPhoto, {photo: true, group: "g1", from: 457}}, wantChecked: true},
		{name: "other sender chat, checked",
			items: []item{{caption: "look at this", photo: true, group: "g1", from: 456, senderChat: -100777},
				{photo: true, group: "g1", from: 456, senderChat: -100778}}, wantChecked: true},
		{name: "photo caption does not exempt video", items: []item{hamPhoto, {video: true, group: "g1", from: 456}}, wantChecked: true},
		{name: "edited sibling checked", items: []item{hamPhoto, {photo: true, group: "g1", from: 456, edit: true}}, wantChecked: true},
		{name: "forwarded sibling checked", items: []item{hamPhoto, {photo: true, group: "g1", from: 456, forward: true}}, wantChecked: true},
		{name: "external-reply sibling checked", items: []item{hamPhoto, {photo: true, group: "g1", from: 456, externalReply: true}},
			wantChecked: true},
		{name: "sibling with own caption checked", items: []item{hamPhoto, {caption: "and this", photo: true, group: "g1", from: 456}},
			wantChecked: true},
		{name: "no media group, checked", items: []item{{caption: "look at this", photo: true, from: 456}, {photo: true, from: 456}},
			wantChecked: true},
	}

	toUpdate := func(it item, msgID int) tbapi.Update {
		msg := &tbapi.Message{
			Chat:         tbapi.Chat{ID: 123},
			From:         &tbapi.User{ID: it.from, UserName: "user"},
			Date:         time.Now().Unix(),
			Caption:      it.caption,
			MediaGroupID: it.group,
			MessageID:    msgID,
		}
		if it.photo {
			msg.Photo = []tbapi.PhotoSize{{FileID: "photo1", Width: 100, Height: 100}}
		}
		if it.video {
			msg.Video = &tbapi.Video{FileID: "video1"}
		}
		if it.senderChat != 0 {
			msg.SenderChat = &tbapi.Chat{ID: it.senderChat, UserName: "channel"}
		}
		if it.edit {
			msg.EditDate = time.Now().Unix()
		}
		if it.forward {
			msg.ForwardOrigin = &tbapi.MessageOrigin{Date: time.Now().Unix()}
		}
		if it.externalReply {
			msg.ExternalReply = &tbapi.ExternalReplyInfo{Chat: &tbapi.Chat{ID: -100999}}
		}
		return tbapi.Update{Message: msg}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
			mockAPI := &mocks.TbAPIMock{}
			botMock := &mocks.BotMock{
				OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
					if tt.items[msg.ID-1].spam {
						return bot.Response{Send: true, Text: "spam"}
					}
					return bot.Response{}
				},
			}

			locator, teardown := prepTestLocator(t)
			defer teardown()

			l := TelegramListener{
				SpamLogger:  mockLogger,
				TbAPI:       mockAPI,
				Bot:         botMock,
				Group:       "gr",
				Locator:     locator,
				SuperUsers:  SuperUsers{"super"},
				NoSpamReply: true,
				chatID:      123,
			}

			for i, it := range tt.items {
				require.NoError(t, l.procEvents(toUpdate(it, i+1)))
			}

			calls := botMock.OnMessageCalls()
			last := len(tt.items)
			if !tt.wantChecked {
				require.Len(t, calls, last-1)
				count, err := locator.CountUserMessages(context.Background(), "456")
				require.NoError(t, err)
				assert.Equal(t, last-1, count, "skipped sibling must not be stored in the locator")
				return
			}
			require.Len(t, calls, last)
			assert.Equal(t, last, calls[last-1].Msg.ID)
		})
	}
}

func TestTelegramListener_DeleteJoinMessages(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
	}
	b := &mocks.BotMock{OnJoinFunc: func(bot.User) bot.Response { return bot.Response{} }}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		TbAPI:              mockAPI,
		Bot:                b,
		SuperUsers:         SuperUsers{"admin"},
		Group:              "gr",
		Locator:            locator,
		DeleteJoinMessages: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat:           tbapi.Chat{ID: 123},
			From:           &tbapi.User{UserName: "admin", ID: 100},
			NewChatMembers: []tbapi.User{{UserName: "new_user", ID: 321}},
			MessageID:      42,
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")

	// verify deleteSystemMessage was called
	require.GreaterOrEqual(t, len(mockAPI.RequestCalls()), 1)
	var found bool
	for _, call := range mockAPI.RequestCalls() {
		if deleteConfig, ok := call.C.(tbapi.DeleteMessageConfig); ok {
			if deleteConfig.MessageID == 42 && deleteConfig.ChatID == 123 {
				found = true
				break
			}
		}
	}
	assert.True(t, found, "delete message request should be called for join message")
}

func TestTelegramListener_DeleteLeaveMessages(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
	}
	b := &mocks.BotMock{}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		TbAPI:               mockAPI,
		Bot:                 b,
		SuperUsers:          SuperUsers{"admin"},
		Group:               "gr",
		Locator:             locator,
		SuppressJoinMessage: true,
		DeleteLeaveMessages: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat:           tbapi.Chat{ID: 123},
			From:           &tbapi.User{UserName: "admin", ID: 100},
			LeftChatMember: &tbapi.User{UserName: "leaving_user", ID: 321},
			MessageID:      43,
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")

	// verify deleteSystemMessage was called
	require.GreaterOrEqual(t, len(mockAPI.RequestCalls()), 1)
	var found bool
	for _, call := range mockAPI.RequestCalls() {
		if deleteConfig, ok := call.C.(tbapi.DeleteMessageConfig); ok {
			if deleteConfig.MessageID == 43 && deleteConfig.ChatID == 123 {
				found = true
				break
			}
		}
	}
	assert.True(t, found, "delete message request should be called for leave message")
}

func TestTelegramListener_DeleteSystemMessage(t *testing.T) {
	t.Run("successful deletion", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				deleteConfig, ok := c.(tbapi.DeleteMessageConfig)
				require.True(t, ok)
				assert.Equal(t, 123, deleteConfig.MessageID)
				assert.Equal(t, int64(456), deleteConfig.ChatID)
				return &tbapi.APIResponse{Ok: true}, nil
			},
		}

		l := TelegramListener{TbAPI: mockAPI}
		l.deleteSystemMessage(123, 456, "join")

		require.Len(t, mockAPI.RequestCalls(), 1)
	})

	t.Run("deletion failure", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return nil, assert.AnError
			},
		}

		l := TelegramListener{TbAPI: mockAPI}
		// should not panic on error, just log
		l.deleteSystemMessage(123, 456, "leave")

		require.Len(t, mockAPI.RequestCalls(), 1)
	})
}

func TestTelegramListener_NoDeleteWhenFlagsDisabled(t *testing.T) {
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
	}
	b := &mocks.BotMock{OnJoinFunc: func(bot.User) bot.Response { return bot.Response{} }}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		TbAPI:               mockAPI,
		Bot:                 b,
		SuperUsers:          SuperUsers{"admin"},
		Group:               "gr",
		Locator:             locator,
		DeleteJoinMessages:  false,
		DeleteLeaveMessages: false,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat:           tbapi.Chat{ID: 123},
			From:           &tbapi.User{UserName: "admin", ID: 100},
			NewChatMembers: []tbapi.User{{UserName: "new_user", ID: 321}},
			MessageID:      44,
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")

	// verify no delete message calls were made
	for _, call := range mockAPI.RequestCalls() {
		if deleteConfig, ok := call.C.(tbapi.DeleteMessageConfig); ok {
			assert.NotEqual(t, 44, deleteConfig.MessageID, "should not delete join message when flag is false")
		}
	}
}

func TestTelegramListener_CallbackRouting(t *testing.T) {
	t.Run("R+ callback routes to reportsHandler", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return []tbapi.ChatMember{{User: &tbapi.User{UserName: "admin", ID: 1}}}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{MessageID: 100}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
		}

		reportsMock := &mocks.ReportsMock{
			GetByMessageFunc: func(ctx context.Context, msgID int, chatID int64) ([]storage.Report, error) {
				return []storage.Report{{MsgID: 42, ChatID: 123, ReportedUserID: 999, ReportedUserName: "spammer"}}, nil
			},
			DeleteByMessageFunc: func(ctx context.Context, msgID int, chatID int64) error {
				return nil
			},
		}

		botMock := &mocks.BotMock{
			RemoveApprovedUserFunc: func(id int64) error { return nil },
			UpdateSpamFunc:         func(msg string) error { return nil },
		}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			TbAPI:      mockAPI,
			Bot:        botMock,
			SuperUsers: SuperUsers{"admin"},
			Group:      "123",
			AdminGroup: "456",
			Locator:    locator,
			ReportConfig: ReportConfig{
				Storage: reportsMock,
				Enabled: true,
			},
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// callback from admin chat with R+ prefix (approve ban report)
		callbackQuery := tbapi.CallbackQuery{
			ID:   "callback123",
			Data: "R+999:42",
			Message: &tbapi.Message{
				Chat:      tbapi.Chat{ID: 456},
				MessageID: 100,
				Text:      "User spam reported",
				Date:      time.Now().Unix(),
			},
			From: &tbapi.User{UserName: "admin", ID: 1},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- tbapi.Update{CallbackQuery: &callbackQuery}
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify reportsHandler was called (reports.GetByMessage should be called)
		assert.Len(t, reportsMock.GetByMessageCalls(), 1)
		assert.Equal(t, 42, reportsMock.GetByMessageCalls()[0].MsgID)
	})

	t.Run("? callback routes to adminHandler", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return []tbapi.ChatMember{{User: &tbapi.User{UserName: "admin", ID: 1}}}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{MessageID: 100}, nil
			},
		}

		botMock := &mocks.BotMock{}
		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			TbAPI:      mockAPI,
			Bot:        botMock,
			SuperUsers: SuperUsers{"admin"},
			Group:      "123",
			AdminGroup: "456",
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// callback from admin chat with ? prefix (ask for unban confirmation)
		callbackQuery := tbapi.CallbackQuery{
			ID:   "callback123",
			Data: "?999:42",
			Message: &tbapi.Message{
				Chat:      tbapi.Chat{ID: 456},
				MessageID: 100,
				Text:      "permanently banned user",
				Date:      time.Now().Unix(),
			},
			From: &tbapi.User{UserName: "admin", ID: 1},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- tbapi.Update{CallbackQuery: &callbackQuery}
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify adminHandler was called (it should edit the message to show confirmation buttons)
		sendCalls := mockAPI.SendCalls()
		found := false
		for _, call := range sendCalls {
			if _, ok := call.C.(tbapi.EditMessageReplyMarkupConfig); ok {
				found = true
				break
			}
		}
		assert.True(t, found, "adminHandler should edit message with confirmation buttons")
	})

	t.Run("R- callback routes to reportsHandler", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return []tbapi.ChatMember{{User: &tbapi.User{UserName: "admin", ID: 1}}}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{MessageID: 100}, nil
			},
		}

		reportsMock := &mocks.ReportsMock{
			GetByMessageFunc: func(ctx context.Context, msgID int, chatID int64) ([]storage.Report, error) {
				return []storage.Report{{MsgID: 42, ChatID: 123}}, nil
			},
			DeleteByMessageFunc: func(ctx context.Context, msgID int, chatID int64) error {
				return nil
			},
		}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			TbAPI:      mockAPI,
			Bot:        &mocks.BotMock{},
			SuperUsers: SuperUsers{"admin"},
			Group:      "123",
			AdminGroup: "456",
			Locator:    locator,
			ReportConfig: ReportConfig{
				Storage: reportsMock,
				Enabled: true,
			},
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// callback from admin chat with R- prefix (reject report)
		callbackQuery := tbapi.CallbackQuery{
			ID:   "callback123",
			Data: "R-999:42",
			Message: &tbapi.Message{
				Chat:      tbapi.Chat{ID: 456},
				MessageID: 100,
				Text:      "User spam reported",
				Date:      time.Now().Unix(),
			},
			From: &tbapi.User{UserName: "admin", ID: 1},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- tbapi.Update{CallbackQuery: &callbackQuery}
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify reportsHandler was called
		assert.Len(t, reportsMock.GetByMessageCalls(), 1)
		assert.Len(t, reportsMock.DeleteByMessageCalls(), 1)
	})

	t.Run("+ callback routes to adminHandler", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return []tbapi.ChatMember{{User: &tbapi.User{UserName: "admin", ID: 1}}}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{MessageID: 100}, nil
			},
		}

		botMock := &mocks.BotMock{
			UpdateSpamFunc: func(msg string) error { return nil },
		}
		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			TbAPI:      mockAPI,
			Bot:        botMock,
			SuperUsers: SuperUsers{"admin"},
			Group:      "123",
			AdminGroup: "456",
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// callback from admin chat with + prefix (confirm ban)
		callbackQuery := tbapi.CallbackQuery{
			ID:   "callback123",
			Data: "+999:42",
			Message: &tbapi.Message{
				Chat:      tbapi.Chat{ID: 456},
				MessageID: 100,
				Text:      "permanently banned user",
				Date:      time.Now().Unix(),
			},
			From: &tbapi.User{UserName: "admin", ID: 1},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- tbapi.Update{CallbackQuery: &callbackQuery}
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify adminHandler was called (should edit message with confirmation text)
		sendCalls := mockAPI.SendCalls()
		found := false
		for _, call := range sendCalls {
			if editConfig, ok := call.C.(tbapi.EditMessageTextConfig); ok {
				if editConfig.ChatID == 456 && editConfig.MessageID == 100 {
					found = true
					break
				}
			}
		}
		assert.True(t, found, "adminHandler should edit message with confirmation")
	})

	t.Run("no prefix callback routes to adminHandler", func(t *testing.T) {
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return []tbapi.ChatMember{{User: &tbapi.User{UserName: "admin", ID: 1}}}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{MessageID: 100}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
		}

		botMock := &mocks.BotMock{
			UpdateHamFunc:       func(msg string) error { return nil },
			AddApprovedUserFunc: func(id int64, name string) error { return nil },
		}
		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			TbAPI:      mockAPI,
			Bot:        botMock,
			SuperUsers: SuperUsers{"admin"},
			Group:      "123",
			AdminGroup: "456",
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// callback from admin chat with no prefix (unban user)
		callbackQuery := tbapi.CallbackQuery{
			ID:   "callback123",
			Data: "999:42",
			Message: &tbapi.Message{
				Chat:      tbapi.Chat{ID: 456},
				MessageID: 100,
				Text:      "permanently banned [user](tg://user?id=999)\n\nspam message",
				Date:      time.Now().Unix(),
			},
			From: &tbapi.User{UserName: "admin", ID: 1},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- tbapi.Update{CallbackQuery: &callbackQuery}
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify adminHandler was called (should call UpdateHam and AddApprovedUser)
		assert.Len(t, botMock.UpdateHamCalls(), 1)
		assert.Len(t, botMock.AddApprovedUserCalls(), 1)
	})
}

func TestTelegramListener_AnonymousAdminPostSkipsSpamCheck(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: -1001688024850}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "user"}}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return []tbapi.ChatMember{}, nil
		},
	}

	t.Run("anonymous admin post from group itself should skip spam check", func(t *testing.T) {
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			t.Fatalf("bot.OnMessage should not be called for anonymous admin post from group itself")
			return bot.Response{}
		}}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      "-1001688024850",
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// anonymous admin post where sender_chat.id equals group chat id
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: -1001688024850},
				Text: "test for spam please ignore this message",
				From: &tbapi.User{ID: 1087968824, UserName: "GroupAnonymousBot", FirstName: "Group"},
				SenderChat: &tbapi.Chat{
					ID:   -1001688024850, // same as group chat ID
					Type: "supergroup",
				},
				Date: time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify bot.OnMessage was NOT called
		assert.Empty(t, botMock.OnMessageCalls())
		// verify no spam was logged
		assert.Empty(t, mockLogger.SaveCalls())
	})

	t.Run("channel post without the automatic-forward flag should run spam check", func(t *testing.T) {
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{
				Send:          true,
				Text:          "this is spam",
				BanInterval:   2 * time.Minute,
				User:          bot.User{ID: 777000, Username: "Telegram"},
				ChannelID:     0,
				ReplyTo:       msg.ID,
				DeleteReplyTo: true,
			}
		}}

		mockAPI.RequestFunc = func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      "-1001688024850",
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// channel post without the automatic-forward flag, sender_chat.id is different from group chat id
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: -1001688024850},
				Text: "event announcement with lots of emojis",
				From: &tbapi.User{ID: 777000, FirstName: "Telegram"},
				SenderChat: &tbapi.Chat{
					ID:       -1001261918100, // different channel ID
					Type:     "channel",
					UserName: "esnlausanne",
				},
				Date: time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify bot.OnMessage WAS called
		assert.Len(t, botMock.OnMessageCalls(), 1)
		assert.Equal(t, "event announcement with lots of emojis", botMock.OnMessageCalls()[0].Msg.Text)
	})

	t.Run("channel spam uses channel ID for locator", func(t *testing.T) {
		locatorMock := &mocks.LocatorMock{
			AddMessageFunc: func(ctx context.Context, msg string, chatID, userID int64, userName string, msgID int) error {
				return nil
			},
			AddSpamFunc: func(ctx context.Context, userID int64, checks []spamcheck.Response) error {
				return nil
			},
		}

		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{
				Send: true, Text: "this is spam", BanInterval: 2 * time.Minute,
				User:          bot.User{ID: 777000, Username: "Telegram"},
				ChannelID:     -1001261918100,
				ReplyTo:       msg.ID,
				DeleteReplyTo: true,
				CheckResults:  []spamcheck.Response{{Name: "test", Spam: true, Details: "spam"}},
			}
		}}

		mockAPI.RequestFunc = func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		}

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      "-1001688024850",
			Locator:    locatorMock,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: -1001688024850},
				Text: "channel spam message",
				From: &tbapi.User{ID: 777000, FirstName: "Telegram"},
				SenderChat: &tbapi.Chat{
					ID:       -1001261918100,
					Type:     "channel",
					UserName: "esnlausanne",
				},
				Date: time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify AddMessage was called with channel ID and username, not Channel_Bot
		require.Len(t, locatorMock.AddMessageCalls(), 1)
		assert.Equal(t, int64(-1001261918100), locatorMock.AddMessageCalls()[0].UserID)
		assert.Equal(t, "esnlausanne", locatorMock.AddMessageCalls()[0].UserName)

		// verify AddSpam was called with channel ID, not Channel_Bot user ID
		require.Len(t, locatorMock.AddSpamCalls(), 1)
		assert.Equal(t, int64(-1001261918100), locatorMock.AddSpamCalls()[0].UserID)
	})

	t.Run("regular user message should run spam check", func(t *testing.T) {
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{
				Send:          true,
				Text:          "this is spam",
				BanInterval:   2 * time.Minute,
				User:          bot.User{ID: 12345, Username: "spammer"},
				ReplyTo:       msg.ID,
				DeleteReplyTo: true,
			}
		}}

		mockAPI.RequestFunc = func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      "-1001688024850",
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// regular user message with no sender_chat
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: -1001688024850},
				Text: "buy cheap products here",
				From: &tbapi.User{ID: 12345, UserName: "spammer"},
				Date: time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify bot.OnMessage WAS called
		assert.Len(t, botMock.OnMessageCalls(), 1)
		assert.Equal(t, "buy cheap products here", botMock.OnMessageCalls()[0].Msg.Text)
	})

	t.Run("anonymous admin post in testing chat should skip spam check", func(t *testing.T) {
		mockLogger.ResetCalls()

		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			t.Fatalf("bot.OnMessage should not be called for anonymous admin post from testing chat")
			return bot.Response{}
		}}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		testingChatID := int64(-1002345678901)

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      "-1001688024850",
			TestingIDs: []int64{testingChatID},
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// anonymous admin post in testing chat where sender_chat.id equals testing chat id
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: testingChatID},
				Text: "test message in testing chat",
				From: &tbapi.User{ID: 1087968824, UserName: "GroupAnonymousBot", FirstName: "Group"},
				SenderChat: &tbapi.Chat{
					ID:   testingChatID, // same as testing chat ID
					Type: "supergroup",
				},
				Date: time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify bot.OnMessage was NOT called
		assert.Empty(t, botMock.OnMessageCalls())
		// verify no spam was logged
		assert.Empty(t, mockLogger.SaveCalls())
	})
}

func TestTelegramListener_OrphanedReportDeletion(t *testing.T) {
	t.Run("deletes orphaned /report from regular user", func(t *testing.T) {
		mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		deleteCalled := false
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				if deleteMsg, ok := c.(tbapi.DeleteMessageConfig); ok {
					assert.Equal(t, int64(123), deleteMsg.ChatID)
					assert.Equal(t, 100, deleteMsg.MessageID)
					deleteCalled = true
				}
				return &tbapi.APIResponse{Ok: true}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return []tbapi.ChatMember{}, nil
			},
		}
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{}
		}}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			SuperUsers: SuperUsers{"super"},
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 100,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "/report",
				From:      &tbapi.User{UserName: "regular_user", ID: 999},
				Date:      time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")
		assert.True(t, deleteCalled, "orphaned /report should be deleted")
		assert.Empty(t, botMock.OnMessageCalls(), "bot.OnMessage should not be called for orphaned /report")
	})

	t.Run("deletes orphaned report (without slash)", func(t *testing.T) {
		mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		deleteCalled := false
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				if _, ok := c.(tbapi.DeleteMessageConfig); ok {
					deleteCalled = true
				}
				return &tbapi.APIResponse{Ok: true}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return []tbapi.ChatMember{}, nil
			},
		}
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{}
		}}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			SuperUsers: SuperUsers{"super"},
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 100,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "report",
				From:      &tbapi.User{UserName: "regular_user", ID: 999},
				Date:      time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")
		assert.True(t, deleteCalled, "orphaned report should be deleted")
	})

	t.Run("deletes /report@botname syntax", func(t *testing.T) {
		mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		deleteCalled := false
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				if _, ok := c.(tbapi.DeleteMessageConfig); ok {
					deleteCalled = true
				}
				return &tbapi.APIResponse{Ok: true}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return []tbapi.ChatMember{}, nil
			},
		}
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{}
		}}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger:  mockLogger,
			TbAPI:       mockAPI,
			Bot:         botMock,
			BotUsername: "some_bot",
			SuperUsers:  SuperUsers{"super"},
			Locator:     locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 100,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "/report@some_bot",
				From:      &tbapi.User{UserName: "regular_user", ID: 999},
				Date:      time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")
		assert.True(t, deleteCalled, "/report@botname should be deleted")
	})

	t.Run("does NOT delete messages that start with 'report' but are not commands", func(t *testing.T) {
		testCases := []string{
			"reporter arrived",
			"report on the meeting",
			"reporting the issue",
			"reports are ready",
			"/report_spam",
		}

		for _, text := range testCases {
			t.Run(text, func(t *testing.T) {
				mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
				deleteCalled := false
				mockAPI := &mocks.TbAPIMock{
					GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
						return tbapi.ChatFullInfo{ID: 123}, nil
					},
					RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
						if _, ok := c.(tbapi.DeleteMessageConfig); ok {
							deleteCalled = true
						}
						return &tbapi.APIResponse{Ok: true}, nil
					},
					GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
						return []tbapi.ChatMember{}, nil
					},
				}
				botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
					return bot.Response{}
				}}

				locator, teardown := prepTestLocator(t)
				defer teardown()

				l := TelegramListener{
					SpamLogger: mockLogger,
					TbAPI:      mockAPI,
					Bot:        botMock,
					SuperUsers: SuperUsers{"super"},
					Locator:    locator,
				}

				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()

				updMsg := tbapi.Update{
					Message: &tbapi.Message{
						MessageID: 100,
						Chat:      tbapi.Chat{ID: 123},
						Text:      text,
						From:      &tbapi.User{UserName: "regular_user", ID: 999},
						Date:      time.Now().Unix(),
					},
				}

				updChan := make(chan tbapi.Update, 1)
				updChan <- updMsg
				close(updChan)
				mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

				err := l.Do(ctx)
				require.EqualError(t, err, "telegram update chan closed")
				assert.False(t, deleteCalled, "message starting with 'report' but not a command should NOT be deleted")
				assert.Len(t, botMock.OnMessageCalls(), 1, "bot.OnMessage should be called for non-command messages")
			})
		}
	})

	t.Run("deletes orphaned spam alias, same as the report forms", func(t *testing.T) {
		// spam and /spam are plain aliases of report and /report, so a standalone one is an orphaned
		// command and is deleted like a standalone "report". not gated on ReportConfig.Enabled,
		// matching the report forms
		for _, text := range []string{"spam", "/spam", "Spam", " spam "} {
			t.Run(text, func(t *testing.T) {
				mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
				deleteCalled := false
				mockAPI := &mocks.TbAPIMock{
					GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
						return tbapi.ChatFullInfo{ID: 123}, nil
					},
					RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
						if _, ok := c.(tbapi.DeleteMessageConfig); ok {
							deleteCalled = true
						}
						return &tbapi.APIResponse{Ok: true}, nil
					},
					GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
						return []tbapi.ChatMember{}, nil
					},
				}
				botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
					return bot.Response{}
				}}

				locator, teardown := prepTestLocator(t)
				defer teardown()

				l := TelegramListener{
					SpamLogger: mockLogger,
					TbAPI:      mockAPI,
					Bot:        botMock,
					SuperUsers: SuperUsers{"super"},
					Locator:    locator,
				}

				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()

				updChan := make(chan tbapi.Update, 1)
				updChan <- tbapi.Update{
					Message: &tbapi.Message{
						MessageID: 100,
						Chat:      tbapi.Chat{ID: 123},
						Text:      text,
						From:      &tbapi.User{UserName: "regular_user", ID: 999},
						Date:      time.Now().Unix(),
					},
				}
				close(updChan)
				mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

				err := l.Do(ctx)
				require.EqualError(t, err, "telegram update chan closed")
				assert.True(t, deleteCalled, "orphaned spam alias should be deleted")
				assert.Empty(t, botMock.OnMessageCalls(), "bot.OnMessage should not be called for an orphaned command")
			})
		}
	})

	t.Run("does NOT delete orphaned /report from superuser", func(t *testing.T) {
		mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		deleteCalled := false
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				if _, ok := c.(tbapi.DeleteMessageConfig); ok {
					deleteCalled = true
				}
				return &tbapi.APIResponse{Ok: true}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return []tbapi.ChatMember{}, nil
			},
		}
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{}
		}}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			SuperUsers: SuperUsers{"superuser"},
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				MessageID: 100,
				Chat:      tbapi.Chat{ID: 123},
				Text:      "/report",
				From:      &tbapi.User{UserName: "superuser", ID: 888},
				Date:      time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")
		assert.False(t, deleteCalled, "superuser orphaned /report should NOT be auto-deleted")
	})
}

func TestTelegramListener_isReportCommand(t *testing.T) {
	tests := []struct {
		name        string
		botUsername string
		text        string
		want        bool
	}{
		// plain commands (always accepted)
		{name: "plain report", botUsername: "mybot", text: "report", want: true},
		{name: "plain /report", botUsername: "mybot", text: "/report", want: true},
		{name: "plain REPORT uppercase", botUsername: "mybot", text: "REPORT", want: true},
		{name: "plain /REPORT uppercase", botUsername: "mybot", text: "/REPORT", want: true},
		{name: "plain report with trailing space", botUsername: "mybot", text: "report ", want: true},
		{name: "plain /report with leading space", botUsername: "mybot", text: " /report", want: true},
		{name: "plain /report with both spaces", botUsername: "mybot", text: " /report ", want: true},
		{name: "plain spam alias", botUsername: "mybot", text: "spam", want: true},
		{name: "plain /spam alias", botUsername: "mybot", text: "/spam", want: true},
		{name: "SPAM uppercase alias", botUsername: "mybot", text: "SPAM", want: true},
		{name: "spam alias with both spaces", botUsername: "mybot", text: " spam ", want: true},

		// backward compatibility - plain commands work even with empty botUsername
		{name: "plain /report with empty botUsername", botUsername: "", text: "/report", want: true},
		{name: "plain report with empty botUsername", botUsername: "", text: "report", want: true},

		// @mention with matching bot username
		{name: "exact match /report@mybot", botUsername: "mybot", text: "/report@mybot", want: true},
		{name: "case insensitive /report@MyBot", botUsername: "mybot", text: "/report@MyBot", want: true},
		{name: "case insensitive /report@MYBOT", botUsername: "mybot", text: "/report@MYBOT", want: true},
		{name: "mixed case bot /report@mybot", botUsername: "MyBot", text: "/report@mybot", want: true},

		// @mention with extra text after command
		{name: "with extra text /report@mybot spam", botUsername: "mybot", text: "/report@mybot this is spam", want: true},
		{name: "with extra text case insensitive", botUsername: "mybot", text: "/report@MyBot extra text here", want: true},

		// @mention with NON-matching bot username
		{name: "wrong bot /report@wrongbot", botUsername: "mybot", text: "/report@wrongbot", want: false},
		{name: "wrong bot /report@anotherbot", botUsername: "mybot", text: "/report@anotherbot", want: false},
		{name: "wrong bot with extra text", botUsername: "mybot", text: "/report@wrongbot spam", want: false},

		// malformed @mention commands
		{name: "empty username /report@", botUsername: "mybot", text: "/report@", want: false},
		{name: "space after @ /report@ ", botUsername: "mybot", text: "/report@ ", want: false},
		{name: "tab after @ /report@\\t", botUsername: "mybot", text: "/report@\t", want: false},
		{name: "newline after @ /report@\\n", botUsername: "mybot", text: "/report@\n", want: false},
		{name: "space after @ with text /report@ text", botUsername: "mybot", text: "/report@ text", want: false},
		{name: "double @@ /report@@mybot", botUsername: "mybot", text: "/report@@mybot", want: false},

		// security: @mention with empty botUsername (should reject for security)
		{name: "@ command with empty botUsername", botUsername: "", text: "/report@somebot", want: false},
		{name: "@ command exact match but empty botUsername", botUsername: "", text: "/report@", want: false},

		// non-report commands
		{name: "report substring reportthis", botUsername: "mybot", text: "reportthis", want: false},
		{name: "spam substring spammer", botUsername: "mybot", text: "spammer", want: false},
		{name: "spam with extra text", botUsername: "mybot", text: "spam here", want: false},
		{name: "/spam@botname not accepted", botUsername: "mybot", text: "/spam@mybot", want: false},
		{name: "empty string", botUsername: "mybot", text: "", want: false},
		{name: "just spaces", botUsername: "mybot", text: "   ", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &TelegramListener{
				BotUsername: tt.botUsername,
			}
			got := l.isReportCommand(tt.text)
			assert.Equal(t, tt.want, got, "isReportCommand(%q) with botUsername=%q", tt.text, tt.botUsername)
		})
	}
}

func TestTelegramListener_IsLinkedChannel(t *testing.T) {
	tests := []struct {
		name            string
		linkedChannelID int64
		msg             *tbapi.Message
		expected        bool
	}{
		{
			name:            "matching sender chat",
			linkedChannelID: -1001234567890,
			msg: &tbapi.Message{
				SenderChat: &tbapi.Chat{ID: -1001234567890},
			},
			expected: true,
		},
		{
			name:            "non-matching sender chat",
			linkedChannelID: -1001234567890,
			msg: &tbapi.Message{
				SenderChat: &tbapi.Chat{ID: -1009999999999},
			},
			expected: false,
		},
		{
			name:            "nil sender chat",
			linkedChannelID: -1001234567890,
			msg:             &tbapi.Message{},
			expected:        false,
		},
		{
			name:            "zero linked channel ID",
			linkedChannelID: 0,
			msg: &tbapi.Message{
				SenderChat: &tbapi.Chat{ID: -1001234567890},
			},
			expected: false,
		},
		{
			name:            "zero linked channel ID and nil sender chat",
			linkedChannelID: 0,
			msg:             &tbapi.Message{},
			expected:        false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &TelegramListener{linkedChannelID: tt.linkedChannelID}
			assert.Equal(t, tt.expected, l.isLinkedChannel(tt.msg))
		})
	}
}

// TestTelegramListener_ChatSenderAdminCommands covers /ban, /spam and /warn replies posted on
// behalf of a chat: by the linked channel (From is Channel_Bot, SenderChat is the channel) and by
// an anonymous group admin (From is GroupAnonymousBot, SenderChat is the group itself). neither
// pseudo-user is a superuser, so the commands work only through isLinkedChannel and
// isAnonymousGroupAdmin.
func TestTelegramListener_ChatSenderAdminCommands(t *testing.T) {
	const (
		groupChatID     = int64(-1001688024850)
		linkedChannelID = int64(-1001234567890)
		targetUserID    = int64(666)
	)

	senders := []struct {
		name         string
		from         *tbapi.User
		senderChat   *tbapi.Chat
		wantWarnFrom string // the chat named in "warning from", never the pseudo-user
	}{
		{
			name:         "linked channel",
			from:         &tbapi.User{ID: 136817688, UserName: "Channel_Bot", IsBot: true},
			senderChat:   &tbapi.Chat{ID: linkedChannelID, Type: "channel", UserName: "linked_channel"},
			wantWarnFrom: "linked_channel",
		},
		{
			name:         "anonymous group admin",
			from:         &tbapi.User{ID: 1087968824, UserName: "GroupAnonymousBot", IsBot: true, FirstName: "Group"},
			senderChat:   &tbapi.Chat{ID: groupChatID, Type: "supergroup", Title: "Test Supergroup"},
			wantWarnFrom: "Test Supergroup",
		},
	}

	commands := []struct {
		name           string
		command        string
		wantBan        bool
		wantSpamTrain  bool
		wantWarnMsg    bool
		wantOnMessage  bool // whether bot.OnMessage should be called (for diagnostics)
		wantDeleteOrig bool // whether original replied-to message should be deleted
	}{
		{
			name:           "/ban bans target user",
			command:        "/ban",
			wantBan:        true,
			wantOnMessage:  true, // directReport calls OnMessage for diagnostics
			wantDeleteOrig: true,
		},
		{
			name:           "/spam bans and trains",
			command:        "/spam",
			wantBan:        true,
			wantSpamTrain:  true,
			wantOnMessage:  true,
			wantDeleteOrig: true,
		},
		{
			name:           "/warn sends warning",
			command:        "/warn",
			wantWarnMsg:    true,
			wantDeleteOrig: true,
		},
	}

	for _, snd := range senders {
		for _, tt := range commands {
			t.Run(snd.name+" "+tt.name, func(t *testing.T) {
				mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
				mockAPI := &mocks.TbAPIMock{
					GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
						return tbapi.ChatFullInfo{
							ID:           groupChatID,
							LinkedChatID: linkedChannelID,
						}, nil
					},
					SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
						return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "bot"}}, nil
					},
					RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
						return &tbapi.APIResponse{Ok: true}, nil
					},
					GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
						return nil, nil
					},
				}
				botMock := &mocks.BotMock{
					OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
						return bot.Response{Send: true, Text: "detected spam"}
					},
					UpdateSpamFunc:         func(msg string) error { return nil },
					RemoveApprovedUserFunc: func(id int64) error { return nil },
				}

				locator, teardown := prepTestLocator(t)
				defer teardown()

				l := TelegramListener{
					SpamLogger: mockLogger,
					TbAPI:      mockAPI,
					Bot:        botMock,
					Group:      fmt.Sprintf("%d", groupChatID),
					Locator:    locator,
					SuperUsers: SuperUsers{}, // no superusers configured, the chat sender alone must be enough
					WarnMsg:    "You have been warned",
				}

				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()

				updMsg := tbapi.Update{
					Message: &tbapi.Message{
						Chat:       tbapi.Chat{ID: groupChatID},
						Text:       tt.command,
						From:       snd.from,
						SenderChat: snd.senderChat,
						ReplyToMessage: &tbapi.Message{
							MessageID: 999999,
							From:      &tbapi.User{ID: targetUserID, UserName: "spammer"},
							Text:      "this is spam text",
						},
					},
				}

				updChan := make(chan tbapi.Update, 1)
				updChan <- updMsg
				close(updChan)
				mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

				err := l.Do(ctx)
				require.EqualError(t, err, "telegram update chan closed")

				// verify the linked channel ID was resolved from GetChat
				assert.Equal(t, linkedChannelID, l.linkedChannelID)

				var foundBan bool
				for _, call := range mockAPI.RequestCalls() {
					if ban, ok := call.C.(tbapi.BanChatMemberConfig); ok {
						assert.Equal(t, groupChatID, ban.ChatID)
						assert.Equal(t, targetUserID, ban.UserID)
						foundBan = true
					}
				}
				assert.Equal(t, tt.wantBan, foundBan, "ban request for target user")

				if tt.wantSpamTrain {
					require.Len(t, botMock.UpdateSpamCalls(), 1)
					assert.Equal(t, "this is spam text", botMock.UpdateSpamCalls()[0].Msg)
				} else {
					assert.Empty(t, botMock.UpdateSpamCalls())
				}

				if tt.wantOnMessage {
					require.Len(t, botMock.OnMessageCalls(), 1)
					assert.True(t, botMock.OnMessageCalls()[0].CheckOnly, "spam command should call OnMessage with checkOnly=true")
				} else {
					assert.Empty(t, botMock.OnMessageCalls())
				}

				if tt.wantWarnMsg {
					var warnText string
					for _, call := range mockAPI.SendCalls() {
						mc := call.C.(tbapi.MessageConfig)
						if strings.Contains(mc.Text, "warning from") && strings.Contains(mc.Text, "You have been warned") {
							warnText = mc.Text
						}
					}
					require.NotEmpty(t, warnText, "expected warning message to be sent")
					assert.Contains(t, warnText, escapeMarkDownV1Text("warning from "+snd.wantWarnFrom))
					assert.NotContains(t, warnText, escapeMarkDownV1Text(snd.from.UserName))
				}

				if tt.wantDeleteOrig {
					var foundDelete bool
					for _, call := range mockAPI.RequestCalls() {
						if del, ok := call.C.(tbapi.DeleteMessageConfig); ok && del.MessageID == 999999 {
							foundDelete = true
						}
					}
					assert.True(t, foundDelete, "expected original message to be deleted")
				}
			})
		}
	}
}

// TestTelegramListener_OtherGroupAnonymousAdminIgnored checks that an anonymous admin of another group
// the bot is in can't use /ban, /spam or /warn: the commands act on the monitored group
func TestTelegramListener_OtherGroupAnonymousAdminIgnored(t *testing.T) {
	const (
		groupChatID      = int64(-1001688024850)
		otherGroupChatID = int64(-1005555555555)
	)

	for _, command := range []string{"/ban", "/spam", "/warn"} {
		t.Run(command, func(t *testing.T) {
			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: groupChatID}, nil
				},
				SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
					return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "bot"}}, nil
				},
				RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
					return &tbapi.APIResponse{Ok: true}, nil
				},
				GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
			}
			botMock := &mocks.BotMock{
				OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
					return bot.Response{Send: true, Text: "detected spam"}
				},
				UpdateSpamFunc:         func(msg string) error { return nil },
				RemoveApprovedUserFunc: func(id int64) error { return nil },
			}

			locator, teardown := prepTestLocator(t)
			defer teardown()

			l := TelegramListener{
				SpamLogger: &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}},
				TbAPI:      mockAPI,
				Bot:        botMock,
				Group:      fmt.Sprintf("%d", groupChatID),
				Locator:    locator,
				SuperUsers: SuperUsers{},
				WarnMsg:    "You have been warned",
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			updChan := make(chan tbapi.Update, 1)
			updChan <- tbapi.Update{Message: &tbapi.Message{
				MessageID:  1000,
				Chat:       tbapi.Chat{ID: otherGroupChatID, Type: "supergroup"},
				Text:       command,
				From:       &tbapi.User{ID: 1087968824, UserName: "GroupAnonymousBot", IsBot: true},
				SenderChat: &tbapi.Chat{ID: otherGroupChatID, Type: "supergroup", Title: "Other Group"},
				ReplyToMessage: &tbapi.Message{
					MessageID: 999,
					Chat:      tbapi.Chat{ID: otherGroupChatID, Type: "supergroup"},
					From:      &tbapi.User{ID: 666, UserName: "member"},
					Text:      "a message in the other group",
				},
			}}
			close(updChan)
			mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

			err := l.Do(ctx)
			require.EqualError(t, err, "telegram update chan closed")

			assert.Empty(t, mockAPI.RequestCalls(), "no ban or delete requests expected")
			assert.Empty(t, mockAPI.SendCalls(), "no warning expected")
			assert.Empty(t, botMock.UpdateSpamCalls())
		})
	}
}

// TestTelegramListener_IsAnonymousGroupAdmin tables sender_chat / chat combinations
// that isAnonymousGroupAdmin classifies as an "as-the-group" post.
func TestTelegramListener_IsAnonymousGroupAdmin(t *testing.T) {
	const groupChatID = int64(-1001688024850)

	tests := []struct {
		name     string
		msg      *tbapi.Message
		expected bool
	}{
		{
			name: "sender_chat matches chat itself",
			msg: &tbapi.Message{
				Chat:       tbapi.Chat{ID: groupChatID},
				SenderChat: &tbapi.Chat{ID: groupChatID},
			},
			expected: true,
		},
		{
			name: "sender_chat is some other chat (e.g. linked channel)",
			msg: &tbapi.Message{
				Chat:       tbapi.Chat{ID: groupChatID},
				SenderChat: &tbapi.Chat{ID: -1001234567890},
			},
			expected: false,
		},
		{
			name: "no sender_chat",
			msg: &tbapi.Message{
				Chat: tbapi.Chat{ID: groupChatID},
			},
			expected: false,
		},
		{
			name: "anonymous admin of another group",
			msg: &tbapi.Message{
				Chat:       tbapi.Chat{ID: -1009999999999},
				SenderChat: &tbapi.Chat{ID: -1009999999999},
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &TelegramListener{chatID: groupChatID}
			assert.Equal(t, tt.expected, l.isAnonymousGroupAdmin(tt.msg))
		})
	}
}

func TestTelegramListener_SuperReplyNeverBansOwnChat(t *testing.T) {
	const (
		groupChatID     = int64(-1001688024850)
		linkedChannelID = int64(-1001234567890)
	)

	tests := []struct {
		name        string
		command     string
		target      *tbapi.Message
		wantBanned  []int64 // ids passed to BanChatMember or BanChatSenderChat
		wantDeleted bool
	}{
		{
			name:    "/spam on a linked channel post",
			command: "/spam",
			target: &tbapi.Message{MessageID: 999999, Text: "channel post",
				From:       &tbapi.User{ID: 136817688, UserName: "Channel_Bot", IsBot: true},
				SenderChat: &tbapi.Chat{ID: linkedChannelID, Type: "channel", UserName: "linked_channel"}},
			wantDeleted: true,
		},
		{
			name:    "/ban on a linked channel post",
			command: "/ban",
			target: &tbapi.Message{MessageID: 999999, Text: "channel post",
				From:       &tbapi.User{ID: 136817688, UserName: "Channel_Bot", IsBot: true},
				SenderChat: &tbapi.Chat{ID: linkedChannelID, Type: "channel", UserName: "linked_channel"}},
			wantDeleted: true,
		},
		{
			name:    "/spam on an anonymous admin post",
			command: "/spam",
			target: &tbapi.Message{MessageID: 999999, Text: "admin post",
				From:       &tbapi.User{ID: 1087968824, UserName: "GroupAnonymousBot", IsBot: true},
				SenderChat: &tbapi.Chat{ID: groupChatID, Type: "supergroup"}},
			wantDeleted: true,
		},
		{
			name:    "/spam on another channel post bans that channel",
			command: "/spam",
			target: &tbapi.Message{MessageID: 999999, Text: "spam channel post",
				From:       &tbapi.User{ID: 136817688, UserName: "Channel_Bot", IsBot: true},
				SenderChat: &tbapi.Chat{ID: -1009999999999, Type: "channel", UserName: "spam_channel"}},
			wantBanned:  []int64{-1009999999999},
			wantDeleted: true,
		},
		{
			name:    "/spam on a user message bans the user",
			command: "/spam",
			target: &tbapi.Message{MessageID: 999999, Text: "spam text",
				From: &tbapi.User{ID: 666, UserName: "spammer"}},
			wantBanned:  []int64{666},
			wantDeleted: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: groupChatID, LinkedChatID: linkedChannelID}, nil
				},
				SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
					return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "bot"}}, nil
				},
				RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
					return &tbapi.APIResponse{Ok: true}, nil
				},
				GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
			}
			botMock := &mocks.BotMock{
				OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
					return bot.Response{Send: true, Text: "detected spam"}
				},
				UpdateSpamFunc:         func(msg string) error { return nil },
				RemoveApprovedUserFunc: func(id int64) error { return nil },
			}

			locator, teardown := prepTestLocator(t)
			defer teardown()

			l := TelegramListener{
				SpamLogger: mockLogger,
				TbAPI:      mockAPI,
				Bot:        botMock,
				Group:      fmt.Sprintf("%d", groupChatID),
				Locator:    locator,
				SuperUsers: SuperUsers{"admin"},
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			tt.target.Chat = tbapi.Chat{ID: groupChatID}
			updChan := make(chan tbapi.Update, 1)
			updChan <- tbapi.Update{Message: &tbapi.Message{
				MessageID:      1000000,
				Chat:           tbapi.Chat{ID: groupChatID},
				Text:           tt.command,
				From:           &tbapi.User{ID: 111, UserName: "admin"},
				ReplyToMessage: tt.target,
			}}
			close(updChan)
			mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

			err := l.Do(ctx)
			require.EqualError(t, err, "telegram update chan closed")

			var banned []int64
			var deletedTarget bool
			for _, call := range mockAPI.RequestCalls() {
				switch c := call.C.(type) {
				case tbapi.BanChatMemberConfig:
					banned = append(banned, c.UserID)
				case tbapi.BanChatSenderChatConfig:
					banned = append(banned, c.SenderChatID)
				case tbapi.DeleteMessageConfig:
					if c.MessageID == 999999 {
						deletedTarget = true
					}
				}
			}
			assert.Equal(t, tt.wantBanned, banned)
			assert.Equal(t, tt.wantDeleted, deletedTarget)
		})
	}
}

func TestTelegramListener_LinkedChannelSkipsSpamCheck(t *testing.T) {
	const (
		groupChatID     = int64(-1001688024850)
		linkedChannelID = int64(-1001234567890)
		channelBotID    = int64(136817688)
	)

	t.Run("linked channel message skips spam check", func(t *testing.T) {
		mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{
					ID:           groupChatID,
					LinkedChatID: linkedChannelID,
				}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "bot"}}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return nil, nil
			},
		}
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			t.Fatalf("bot.OnMessage should not be called for linked channel message")
			return bot.Response{}
		}}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      fmt.Sprintf("%d", groupChatID),
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// linked channel posts a normal message (no command)
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: groupChatID},
				Text: "a normal message from the linked channel",
				From: &tbapi.User{ID: channelBotID, UserName: "Channel_Bot"},
				SenderChat: &tbapi.Chat{
					ID:       linkedChannelID,
					Type:     "channel",
					UserName: "linked_channel",
				},
				Date: time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify bot.OnMessage was NOT called (spam check skipped)
		assert.Empty(t, botMock.OnMessageCalls())
		// verify no spam was logged
		assert.Empty(t, mockLogger.SaveCalls())
	})

	t.Run("non-linked channel message runs spam check", func(t *testing.T) {
		mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{
					ID:           groupChatID,
					LinkedChatID: linkedChannelID,
				}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "bot"}}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return nil, nil
			},
		}
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			return bot.Response{} // not spam
		}}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      fmt.Sprintf("%d", groupChatID),
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// a different channel (not linked) posts a message
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: groupChatID},
				Text: "suspicious message from unknown channel",
				From: &tbapi.User{ID: channelBotID, UserName: "Channel_Bot"},
				SenderChat: &tbapi.Chat{
					ID:       -1009999999999, // not the linked channel
					Type:     "channel",
					UserName: "random_channel",
				},
				Date: time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify bot.OnMessage WAS called (spam check ran)
		assert.Len(t, botMock.OnMessageCalls(), 1)
		assert.Equal(t, "suspicious message from unknown channel", botMock.OnMessageCalls()[0].Msg.Text)
	})

	t.Run("linked channel reply with non-command text skips spam check", func(t *testing.T) {
		// when a linked channel replies to someone with non-command text, procSuperReply returns false,
		// then execution falls through to procEvents where the linked channel spam skip catches it
		mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		mockAPI := &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{
					ID:           groupChatID,
					LinkedChatID: linkedChannelID,
				}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "bot"}}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return nil, nil
			},
		}
		botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
			t.Fatalf("bot.OnMessage should not be called for linked channel reply")
			return bot.Response{}
		}}

		locator, teardown := prepTestLocator(t)
		defer teardown()

		l := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      fmt.Sprintf("%d", groupChatID),
			Locator:    locator,
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// linked channel replies to a user with non-command text
		updMsg := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: groupChatID},
				Text: "just a normal reply",
				From: &tbapi.User{ID: channelBotID, UserName: "Channel_Bot"},
				SenderChat: &tbapi.Chat{
					ID:       linkedChannelID,
					Type:     "channel",
					UserName: "linked_channel",
				},
				ReplyToMessage: &tbapi.Message{
					MessageID: 42,
					Text:      "original message from a user",
					From:      &tbapi.User{ID: 999, UserName: "some_user"},
				},
				Date: time.Now().Unix(),
			},
		}

		updChan := make(chan tbapi.Update, 1)
		updChan <- updMsg
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(ctx)
		require.EqualError(t, err, "telegram update chan closed")

		// verify bot.OnMessage was NOT called (spam check skipped via procEvents linked channel check)
		assert.Empty(t, botMock.OnMessageCalls())
		assert.Empty(t, mockLogger.SaveCalls())
	})
}

func TestTelegramListener_LinkedChannelGetChatFailure(t *testing.T) {
	// when GetChat fails during linked channel resolution at startup, the bot should
	// start normally with linkedChannelID = 0 and treat all channels as non-linked
	const (
		groupChatID  = int64(-1001688024850)
		channelBotID = int64(136817688)
	)

	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			// the only GetChat call is for linked channel resolution (getChatID parses numeric group directly)
			return tbapi.ChatFullInfo{}, fmt.Errorf("telegram api error: chat not found")
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{Text: c.(tbapi.MessageConfig).Text, From: &tbapi.User{UserName: "bot"}}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			return &tbapi.APIResponse{Ok: true}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return nil, nil
		},
	}
	botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		return bot.Response{} // not spam
	}}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        botMock,
		Group:      fmt.Sprintf("%d", groupChatID),
		Locator:    locator,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// a channel posts a message — should be spam-checked since no linked channel was resolved
	channelID := int64(-1001234567890)
	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat: tbapi.Chat{ID: groupChatID},
			Text: "message from a channel",
			From: &tbapi.User{ID: channelBotID, UserName: "Channel_Bot"},
			SenderChat: &tbapi.Chat{
				ID:       channelID,
				Type:     "channel",
				UserName: "some_channel",
			},
			Date: time.Now().Unix(),
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(ctx)
	require.EqualError(t, err, "telegram update chan closed")

	// verify GetChat was called once for linked channel resolution
	assert.Len(t, mockAPI.GetChatCalls(), 1)
	// verify bot.OnMessage WAS called — the channel is treated as non-linked and spam-checked
	assert.Len(t, botMock.OnMessageCalls(), 1)
	assert.Equal(t, "message from a channel", botMock.OnMessageCalls()[0].Msg.Text)
}

// a failed startup lookup left the linked channel's posts to the spam checks, which could ban it from its own group
func TestTelegramListener_AutomaticForwardSkipsSpamCheck(t *testing.T) {
	const (
		groupChatID   = int64(-1001688024850)
		testingChatID = int64(-1001688024851)
		channelID     = int64(-1001234567890)
	)

	tests := []struct {
		name             string
		linkedChatID     int64
		lookupErr        error
		chatID           int64
		automaticForward bool
		checked          bool
	}{
		{name: "failed lookup, automatic forward in the monitored group", lookupErr: errors.New("connection reset by peer"),
			chatID: groupChatID, automaticForward: true, checked: false},
		{name: "failed lookup, channel forward without the flag", lookupErr: errors.New("connection reset by peer"),
			chatID: groupChatID, automaticForward: false, checked: true},
		{name: "failed lookup, automatic forward in a testing chat", lookupErr: errors.New("connection reset by peer"),
			chatID: testingChatID, automaticForward: true, checked: true},
		{name: "another channel resolved, automatic forward in the monitored group", linkedChatID: -1009999999999,
			chatID: groupChatID, automaticForward: true, checked: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			updChan := make(chan tbapi.Update, 1)
			updChan <- tbapi.Update{Message: &tbapi.Message{
				MessageID:          42,
				Chat:               tbapi.Chat{ID: tt.chatID},
				Text:               "channel post",
				From:               &tbapi.User{ID: 777000, FirstName: "Telegram"},
				SenderChat:         &tbapi.Chat{ID: channelID, Type: "channel", UserName: "some_channel"},
				ForwardOrigin:      &tbapi.MessageOrigin{Type: "channel", Chat: &tbapi.Chat{ID: channelID}},
				IsAutomaticForward: tt.automaticForward,
				Date:               time.Now().Unix(),
			}}
			close(updChan)

			mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: groupChatID, LinkedChatID: tt.linkedChatID}, tt.lookupErr
				},
				RequestFunc: func(tbapi.Chattable) (*tbapi.APIResponse, error) {
					return &tbapi.APIResponse{Ok: true}, nil
				},
				GetChatAdministratorsFunc: func(tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
				GetUpdatesChanFunc: func(tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan },
			}
			botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
				return bot.Response{Send: true, BanInterval: bot.PermanentBanDuration, ChannelID: msg.SenderChat.ID}
			}}
			locator, teardown := prepTestLocator(t)
			defer teardown()

			l := TelegramListener{SpamLogger: mockLogger, TbAPI: mockAPI, Bot: botMock, Locator: locator,
				Group: fmt.Sprintf("%d", groupChatID), TestingIDs: []int64{testingChatID}, NoSpamReply: true}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			require.EqualError(t, l.Do(ctx), "telegram update chan closed")

			if !tt.checked {
				assert.Empty(t, botMock.OnMessageCalls())
				assert.Empty(t, mockLogger.SaveCalls())
				assert.Empty(t, mockAPI.RequestCalls())
				return
			}
			assert.Len(t, botMock.OnMessageCalls(), 1)
			assert.Len(t, mockLogger.SaveCalls(), 1)
			require.Len(t, mockAPI.RequestCalls(), 1)
			ban, ok := mockAPI.RequestCalls()[0].C.(tbapi.BanChatSenderChatConfig)
			require.True(t, ok)
			assert.Equal(t, tt.chatID, ban.ChatID)
			assert.Equal(t, channelID, ban.SenderChatID)
		})
	}
}

func TestTelegramListener_PrivateChatStoresUser(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return []tbapi.ChatMember{}, nil
		},
	}

	botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		t.Fatal("bot.OnMessage should not be called for private chat messages")
		return bot.Response{}
	}}

	locatorMock := &mocks.LocatorMock{
		AddMessageFunc: func(ctx context.Context, msg string, chatID, userID int64, userName string, msgID int) error {
			t.Fatal("locator.AddMessage should not be called for private chat messages")
			return nil
		},
	}

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        botMock,
		Group:      "123",
		Locator:    locatorMock,
	}

	t.Run("private chat message stores user and returns nil", func(t *testing.T) {
		update := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: 999, Type: "private"},
				Text: "hello bot",
				From: &tbapi.User{
					ID:        42,
					UserName:  "testuser",
					FirstName: "Test",
					LastName:  "User",
				},
				Date: time.Now().Unix(),
			},
		}

		err := l.procEvents(update)
		require.NoError(t, err)

		users := l.GetDMUsers()
		require.Len(t, users, 1)
		assert.Equal(t, int64(42), users[0].UserID)
		assert.Equal(t, "testuser", users[0].UserName)
		assert.Equal(t, "Test User", users[0].DisplayName)
	})

	t.Run("private chat does not reach spam checking", func(t *testing.T) {
		update := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: 888, Type: "private"},
				Text: "buy crypto now!!!",
				From: &tbapi.User{
					ID:        100,
					UserName:  "spammer",
					FirstName: "Spammer",
				},
				Date: time.Now().Unix(),
			},
		}

		err := l.procEvents(update)
		require.NoError(t, err)

		// verify bot.OnMessage was NOT called (would have t.Fatal'd above)
		assert.Empty(t, botMock.OnMessageCalls())
		// verify locator.AddMessage was NOT called (would have t.Fatal'd above)
		assert.Empty(t, locatorMock.AddMessageCalls())
	})

	t.Run("first name only display name", func(t *testing.T) {
		// reset previous state by creating a fresh listener
		l2 := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      "123",
			Locator:    locatorMock,
		}

		update := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: 777, Type: "private"},
				Text: "hi",
				From: &tbapi.User{
					ID:        200,
					UserName:  "alice",
					FirstName: "Alice",
				},
				Date: time.Now().Unix(),
			},
		}

		err := l2.procEvents(update)
		require.NoError(t, err)

		users := l2.GetDMUsers()
		require.Len(t, users, 1)
		assert.Equal(t, "Alice", users[0].DisplayName)
	})

	t.Run("nil From in private chat does not panic", func(t *testing.T) {
		l3 := TelegramListener{
			SpamLogger: mockLogger,
			TbAPI:      mockAPI,
			Bot:        botMock,
			Group:      "123",
			Locator:    locatorMock,
		}

		update := tbapi.Update{
			Message: &tbapi.Message{
				Chat: tbapi.Chat{ID: 666, Type: "private"},
				Text: "hello",
				From: nil,
				Date: time.Now().Unix(),
			},
		}

		err := l3.procEvents(update)
		require.NoError(t, err)
		assert.Empty(t, l3.GetDMUsers())
	})
}

func TestTelegramListener_PrivateChatViaDoLoop(t *testing.T) {
	mockLogger := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			return tbapi.Message{}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return []tbapi.ChatMember{}, nil
		},
	}

	botMock := &mocks.BotMock{OnMessageFunc: func(msg bot.Message, checkOnly bool) bot.Response {
		if msg.Text == "idle" {
			return bot.Response{}
		}
		t.Fatal("bot.OnMessage should not be called for private chat messages via Do loop")
		return bot.Response{}
	}}

	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		SpamLogger: mockLogger,
		TbAPI:      mockAPI,
		Bot:        botMock,
		Group:      "123",
		Locator:    locator,
	}

	// private chat message sent via the Do update channel
	updMsg := tbapi.Update{
		Message: &tbapi.Message{
			Chat: tbapi.Chat{ID: 555, Type: "private"},
			Text: "hello from DM",
			From: &tbapi.User{
				ID:        77,
				UserName:  "dmuser",
				FirstName: "DM",
				LastName:  "User",
			},
			Date: time.Now().Unix(),
		},
	}

	updChan := make(chan tbapi.Update, 1)
	updChan <- updMsg
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	err := l.Do(context.Background())
	require.EqualError(t, err, "telegram update chan closed")

	// verify user was stored
	users := l.GetDMUsers()
	require.Len(t, users, 1)
	assert.Equal(t, int64(77), users[0].UserID)
	assert.Equal(t, "dmuser", users[0].UserName)
	assert.Equal(t, "DM User", users[0].DisplayName)
}

func TestTelegramListener_DMUsersMethods(t *testing.T) {
	l := TelegramListener{}
	users := l.GetDMUsers()
	assert.Empty(t, users)
	assert.NotNil(t, users)
}

func TestProcReaction(t *testing.T) {
	makeAPI := func(t *testing.T) *mocks.TbAPIMock {
		t.Helper()
		return &mocks.TbAPIMock{
			GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
				return tbapi.ChatFullInfo{ID: 123}, nil
			},
			SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
				return tbapi.Message{}, nil
			},
			RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
				return &tbapi.APIResponse{Ok: true}, nil
			},
			GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
				return nil, nil
			},
		}
	}

	t.Run("nil user skipped", func(t *testing.T) {
		mockAPI := makeAPI(t)
		botMock := &mocks.BotMock{}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Group: "123"}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat: tbapi.Chat{ID: 123},
			User: nil,
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		assert.Empty(t, botMock.OnReactionCalls())
		assert.Empty(t, mockAPI.RequestCalls())
	})

	t.Run("wrong chatID skipped", func(t *testing.T) {
		mockAPI := makeAPI(t)
		botMock := &mocks.BotMock{}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Group: "123"}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat: tbapi.Chat{ID: 999},
			User: &tbapi.User{ID: 42, UserName: "spammer"},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		assert.Empty(t, botMock.OnReactionCalls())
		assert.Empty(t, mockAPI.RequestCalls())
	})

	t.Run("below threshold, no ban", func(t *testing.T) {
		mockAPI := makeAPI(t)
		botMock := &mocks.BotMock{
			OnReactionFunc: func(userID int64, userName string) bot.Response {
				return bot.Response{}
			},
		}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Group: "123"}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 42, UserName: "user"},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		require.Len(t, botMock.OnReactionCalls(), 1)
		assert.Equal(t, int64(42), botMock.OnReactionCalls()[0].UserID)
		assert.Empty(t, mockAPI.RequestCalls())
	})

	t.Run("threshold reached, user banned", func(t *testing.T) {
		mockAPI := makeAPI(t)
		locatorMock := &mocks.LocatorMock{
			AddSpamFunc: func(ctx context.Context, userID int64, checks []spamcheck.Response) error { return nil },
		}
		spamLoggerMock := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		botMock := &mocks.BotMock{
			OnReactionFunc: func(userID int64, userName string) bot.Response {
				return bot.Response{
					BanInterval:  bot.PermanentBanDuration,
					User:         bot.User{ID: userID, Username: userName},
					CheckResults: []spamcheck.Response{{Name: "reactions", Spam: true, Details: "5 reactions in 1s"}},
				}
			},
		}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Group: "123", Locator: locatorMock, SpamLogger: spamLoggerMock}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 42, UserName: "spammer"},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		require.Len(t, botMock.OnReactionCalls(), 1)
		assert.Equal(t, int64(42), botMock.OnReactionCalls()[0].UserID)
		require.Len(t, mockAPI.RequestCalls(), 1)
		assert.Equal(t, int64(123), mockAPI.RequestCalls()[0].C.(tbapi.BanChatMemberConfig).ChatID)
		assert.Equal(t, int64(42), mockAPI.RequestCalls()[0].C.(tbapi.BanChatMemberConfig).UserID)
		require.Len(t, locatorMock.AddSpamCalls(), 1)
		assert.Equal(t, int64(42), locatorMock.AddSpamCalls()[0].UserID)
		require.Len(t, spamLoggerMock.SaveCalls(), 1)
		assert.Equal(t, int64(42), spamLoggerMock.SaveCalls()[0].Msg.From.ID)
		assert.Equal(t, "[reaction spam]", spamLoggerMock.SaveCalls()[0].Msg.Text)
	})

	t.Run("admin notification includes change-ban and info buttons", func(t *testing.T) {
		mockAPI := makeAPI(t)
		locatorMock := &mocks.LocatorMock{
			AddSpamFunc: func(ctx context.Context, userID int64, checks []spamcheck.Response) error { return nil },
		}
		spamLoggerMock := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		botMock := &mocks.BotMock{
			OnReactionFunc: func(userID int64, userName string) bot.Response {
				return bot.Response{
					BanInterval:  bot.PermanentBanDuration,
					User:         bot.User{ID: 42, Username: "spammer"},
					CheckResults: []spamcheck.Response{{Name: "reactions", Spam: true, Details: "5 reactions in 1s"}},
				}
			},
		}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Locator: locatorMock, SpamLogger: spamLoggerMock}
		l.chatID = 123
		l.adminChatID = 999
		l.adminHandler = &admin{tbAPI: mockAPI, bot: botMock, locator: locatorMock, adminChatID: 999, primChatID: 123}

		err := l.procReaction(context.Background(), &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 42, UserName: "spammer"},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
		})
		require.NoError(t, err)

		require.Len(t, mockAPI.SendCalls(), 1, "notification should be sent to admin chat")
		sentMsg, ok := mockAPI.SendCalls()[0].C.(tbapi.MessageConfig)
		require.True(t, ok)
		assert.Equal(t, int64(999), sentMsg.ChatID)
		assert.Contains(t, sentMsg.Text, "permanently banned")
		assert.Contains(t, sentMsg.Text, "reaction spammer")
		// user link sits immediately after "permanently banned" so extractUsername parses it cleanly on unban
		assert.Equal(t, "permanently banned @spammer (42) reaction spammer", sentMsg.Text)
		assert.Contains(t, sentMsg.Entities, tbapi.MessageEntity{Type: "text_link", Offset: 19, Length: 13, URL: "tg://user?id=42"})

		markup, ok := sentMsg.ReplyMarkup.(tbapi.InlineKeyboardMarkup)
		require.True(t, ok, "notification should carry inline keyboard")
		require.Len(t, markup.InlineKeyboard, 1)
		require.Len(t, markup.InlineKeyboard[0], 2, "should have change-ban and info buttons")
		require.NotNil(t, markup.InlineKeyboard[0][0].CallbackData)
		require.NotNil(t, markup.InlineKeyboard[0][1].CallbackData)
		assert.Contains(t, markup.InlineKeyboard[0][0].Text, "change ban", "first button is change ban")
		assert.Contains(t, markup.InlineKeyboard[0][1].Text, "info", "second button is info")
		assert.Equal(t, "?42:0", *markup.InlineKeyboard[0][0].CallbackData, "change-ban callback, msgID 0 for reactions")
		assert.Equal(t, "!42:0", *markup.InlineKeyboard[0][1].CallbackData, "info callback, msgID 0 for reactions")
	})

	t.Run("superuser reaction ignored", func(t *testing.T) {
		mockAPI := makeAPI(t)
		botMock := &mocks.BotMock{}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Group: "123", SuperUsers: SuperUsers{"superadmin"}}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 99, UserName: "superadmin"},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		assert.Empty(t, botMock.OnReactionCalls())
		assert.Empty(t, mockAPI.RequestCalls())
	})

	t.Run("reaction removal not counted", func(t *testing.T) {
		mockAPI := makeAPI(t)
		botMock := &mocks.BotMock{}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Group: "123"}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 42, UserName: "user"},
			NewReaction: []tbapi.ReactionType{},
			OldReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		assert.Empty(t, botMock.OnReactionCalls())
		assert.Empty(t, mockAPI.RequestCalls())
	})

	t.Run("reaction change not counted", func(t *testing.T) {
		mockAPI := makeAPI(t)
		botMock := &mocks.BotMock{}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Group: "123"}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 42, UserName: "user"},
			OldReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👎"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		assert.Empty(t, botMock.OnReactionCalls(), "changing a reaction should not increment the counter")
		assert.Empty(t, mockAPI.RequestCalls())
	})

	t.Run("multi-reaction burst counted correctly", func(t *testing.T) {
		mockAPI := makeAPI(t)
		callCount := 0
		botMock := &mocks.BotMock{
			OnReactionFunc: func(userID int64, userName string) bot.Response {
				callCount++
				return bot.Response{}
			},
		}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Group: "123"}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 42, UserName: "user"},
			OldReaction: []tbapi.ReactionType{},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}, {Type: "emoji", Emoji: "❤️"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		assert.Equal(t, 2, callCount, "each net new reaction should increment the counter once")
		assert.Empty(t, mockAPI.RequestCalls())
	})

	t.Run("approved user not banned", func(t *testing.T) {
		mockAPI := makeAPI(t)
		botMock := &mocks.BotMock{
			OnReactionFunc: func(userID int64, userName string) bot.Response {
				// approved user: OnReaction returns empty response
				return bot.Response{}
			},
		}
		l := TelegramListener{TbAPI: mockAPI, Bot: botMock, Group: "123"}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 77, UserName: "approved"},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		require.Len(t, botMock.OnReactionCalls(), 1)
		assert.Empty(t, mockAPI.RequestCalls())
	})

	t.Run("threshold reached, admin notified", func(t *testing.T) {
		mockAPI := makeAPI(t)
		locatorMock := &mocks.LocatorMock{
			AddSpamFunc: func(ctx context.Context, userID int64, checks []spamcheck.Response) error { return nil },
		}
		spamLoggerMock := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		botMock := &mocks.BotMock{
			OnReactionFunc: func(userID int64, userName string) bot.Response {
				return bot.Response{
					BanInterval:  bot.PermanentBanDuration,
					User:         bot.User{ID: userID, Username: userName},
					CheckResults: []spamcheck.Response{{Name: "reactions", Spam: true, Details: "5 reactions in 1s"}},
				}
			},
		}
		l := TelegramListener{
			TbAPI: mockAPI, Bot: botMock, Group: "123",
			Locator: locatorMock, SpamLogger: spamLoggerMock,
			adminChatID: 456,
		}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 42, UserName: "spammer"},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		require.Len(t, mockAPI.RequestCalls(), 1)
		sendCalls := mockAPI.SendCalls()
		require.Len(t, sendCalls, 1)
		msg := sendCalls[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(456), msg.ChatID)
		assert.Contains(t, msg.Text, "spammer")
		assert.Contains(t, msg.Text, "banned")
	})

	t.Run("threshold reached, dry run admin notified", func(t *testing.T) {
		mockAPI := makeAPI(t)
		locatorMock := &mocks.LocatorMock{
			AddSpamFunc: func(ctx context.Context, userID int64, checks []spamcheck.Response) error { return nil },
		}
		spamLoggerMock := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		botMock := &mocks.BotMock{
			OnReactionFunc: func(userID int64, userName string) bot.Response {
				return bot.Response{
					BanInterval:  bot.PermanentBanDuration,
					User:         bot.User{ID: userID, Username: userName},
					CheckResults: []spamcheck.Response{{Name: "reactions", Spam: true}},
				}
			},
		}
		l := TelegramListener{
			TbAPI: mockAPI, Bot: botMock, Group: "123",
			Locator: locatorMock, SpamLogger: spamLoggerMock,
			adminChatID: 456, Dry: true,
		}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 42, UserName: "spammer"},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		sendCalls := mockAPI.SendCalls()
		require.Len(t, sendCalls, 1)
		msg := sendCalls[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(456), msg.ChatID)
		assert.Contains(t, msg.Text, "[dry run]")
		// buttons are attached regardless of mode
		markup, ok := msg.ReplyMarkup.(tbapi.InlineKeyboardMarkup)
		require.True(t, ok, "dry-run notification should carry inline keyboard")
		require.Len(t, markup.InlineKeyboard, 1)
		require.Len(t, markup.InlineKeyboard[0], 2)
	})

	t.Run("threshold reached, training mode admin notified", func(t *testing.T) {
		mockAPI := makeAPI(t)
		locatorMock := &mocks.LocatorMock{
			AddSpamFunc: func(ctx context.Context, userID int64, checks []spamcheck.Response) error { return nil },
		}
		spamLoggerMock := &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}
		botMock := &mocks.BotMock{
			OnReactionFunc: func(userID int64, userName string) bot.Response {
				return bot.Response{
					BanInterval:  bot.PermanentBanDuration,
					User:         bot.User{ID: userID, Username: userName},
					CheckResults: []spamcheck.Response{{Name: "reactions", Spam: true}},
				}
			},
		}
		l := TelegramListener{
			TbAPI: mockAPI, Bot: botMock, Group: "123",
			Locator: locatorMock, SpamLogger: spamLoggerMock,
			adminChatID: 456, TrainingMode: true,
		}

		upd := tbapi.Update{MessageReaction: &tbapi.MessageReactionUpdated{
			Chat:        tbapi.Chat{ID: 123},
			User:        &tbapi.User{ID: 42, UserName: "spammer"},
			NewReaction: []tbapi.ReactionType{{Type: "emoji", Emoji: "👍"}},
		}}
		updChan := make(chan tbapi.Update, 1)
		updChan <- upd
		close(updChan)
		mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

		err := l.Do(context.Background())
		require.EqualError(t, err, "telegram update chan closed")
		sendCalls := mockAPI.SendCalls()
		require.Len(t, sendCalls, 1)
		msg := sendCalls[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(456), msg.ChatID)
		assert.Contains(t, msg.Text, "[training]")
		// buttons are attached regardless of mode
		markup, ok := msg.ReplyMarkup.(tbapi.InlineKeyboardMarkup)
		require.True(t, ok, "training notification should carry inline keyboard")
		require.Len(t, markup.InlineKeyboard, 1)
		require.Len(t, markup.InlineKeyboard[0], 2)
	})
}

func TestTelegramListener_CallbackErrorHidesBotToken(t *testing.T) {
	const token = "1234567890:AAH_fake-token-abcdefghijklmnopqrstu"
	var posts []string
	mockAPI := &mocks.TbAPIMock{
		GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
			return tbapi.ChatFullInfo{ID: 123}, nil
		},
		GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
			return []tbapi.ChatMember{{User: &tbapi.User{UserName: "admin", ID: 1}}}, nil
		},
		SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
			switch m := c.(type) {
			case tbapi.MessageConfig:
				posts = append(posts, m.Text)
			case tbapi.EditMessageTextConfig:
				posts = append(posts, m.Text)
			}
			return tbapi.Message{MessageID: 100}, nil
		},
		RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			if _, ok := c.(tbapi.BanChatMemberConfig); ok {
				return nil, &url.Error{Op: "Post", URL: "https://api.telegram.org/bot" + token + "/banChatMember",
					Err: errors.New("dial tcp: i/o timeout")}
			}
			return &tbapi.APIResponse{Ok: true}, nil
		},
	}
	reportsMock := &mocks.ReportsMock{
		GetByMessageFunc: func(ctx context.Context, msgID int, chatID int64) ([]storage.Report, error) {
			return []storage.Report{{MsgID: 42, ChatID: 123, ReportedUserID: 999, ReportedUserName: "spammer"}}, nil
		},
	}
	locator, teardown := prepTestLocator(t)
	defer teardown()

	l := TelegramListener{
		TbAPI:        mockAPI,
		Bot:          &mocks.BotMock{RemoveApprovedUserFunc: func(id int64) error { return nil }, UpdateSpamFunc: func(msg string) error { return nil }},
		SuperUsers:   SuperUsers{"admin"},
		Group:        "123",
		AdminGroup:   "456",
		Locator:      locator,
		ReportConfig: ReportConfig{Storage: reportsMock, Enabled: true},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	updChan := make(chan tbapi.Update, 1)
	updChan <- tbapi.Update{CallbackQuery: &tbapi.CallbackQuery{
		ID: "callback123", Data: "R+999:42", From: &tbapi.User{UserName: "admin", ID: 1},
		Message: &tbapi.Message{Chat: tbapi.Chat{ID: 456}, MessageID: 100, Text: "User spam reported", Date: time.Now().Unix()},
	}}
	close(updChan)
	mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

	require.EqualError(t, l.Do(ctx), "telegram update chan closed")

	var errorPost string
	for _, p := range posts {
		assert.NotContains(t, p, token)
		if strings.HasPrefix(p, "error: ") {
			errorPost = p
		}
	}
	require.NotEmpty(t, errorPost, "the failed ban must reach the admin chat")
	assert.Contains(t, errorPost, "failed to ban user 999")
	assert.Contains(t, errorPost, "/botxxxxx/banChatMember")
}

func TestTelegramListener_PostErrorToAdmin(t *testing.T) {
	const token = "1234567890:AAH_fake-token-abcdefghijklmnopqrstu"
	var sent []tbapi.MessageConfig
	mockAPI := &mocks.TbAPIMock{SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) {
		if m, ok := c.(tbapi.MessageConfig); ok {
			sent = append(sent, m)
		}
		return tbapi.Message{}, nil
	}}
	l := TelegramListener{TbAPI: mockAPI, adminChatID: 456}

	l.postErrorToAdmin(fmt.Errorf("failed to ban user: %w", &url.Error{Op: "Post",
		URL: "https://api.telegram.org/bot" + token + "/banChatMember", Err: errors.New("dial tcp: i/o timeout")}))

	require.Len(t, sent, 1)
	assert.Equal(t, int64(456), sent[0].ChatID)
	assert.Equal(t, `error: failed to ban user: Post "https://api.telegram.org/botxxxxx/banChatMember": dial tcp: i/o timeout`,
		sent[0].Text)
}

func TestProcJoin(t *testing.T) {
	type env struct {
		api     *mocks.TbAPIMock
		bot     *mocks.BotMock
		locator *mocks.LocatorMock
		logger  *mocks.SpamLoggerMock
		l       *TelegramListener
	}
	spamFor := func(ids ...int64) func(user bot.User) bot.Response {
		return func(user bot.User) bot.Response {
			if !slices.Contains(ids, user.ID) {
				return bot.Response{}
			}
			return bot.Response{BanInterval: bot.PermanentBanDuration, User: user, CheckResults: []spamcheck.Response{
				{Name: "lua-premium", Spam: true, Details: "premium"},
				{Name: "lua-broken", Error: errors.New("lua error"), Details: "error"},
				{Name: "lua-names", Spam: true, Details: "bad name"},
				{Name: "lua-clean", Details: "ok"},
			}}
		}
	}
	setup := func(t *testing.T, onJoin func(bot.User) bot.Response, mutate func(l *TelegramListener)) *env {
		t.Helper()
		e := &env{
			api: &mocks.TbAPIMock{
				SendFunc:    func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil },
				RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) { return &tbapi.APIResponse{Ok: true}, nil },
			},
			bot: &mocks.BotMock{OnJoinFunc: onJoin},
			locator: &mocks.LocatorMock{
				AddSpamFunc: func(ctx context.Context, userID int64, checks []spamcheck.Response) error { return nil },
			},
			logger: &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}},
		}
		e.l = &TelegramListener{TbAPI: e.api, Bot: e.bot, Locator: e.locator, SpamLogger: e.logger,
			SuperUsers: SuperUsers{"admin"}, BotUsername: "TgSpamBot"}
		e.l.chatID = 123
		e.l.adminChatID = 999
		if mutate != nil {
			mutate(e.l)
		}
		e.l.adminHandler = &admin{tbAPI: e.api, bot: e.bot, locator: e.locator, adminChatID: e.l.adminChatID,
			primChatID: 123, softBan: e.l.SoftBanMode, dry: e.l.Dry, trainingMode: e.l.TrainingMode}
		return e
	}
	joinMsg := func(chatID int64, members ...tbapi.User) *tbapi.Message {
		return &tbapi.Message{Chat: tbapi.Chat{ID: chatID}, From: &tbapi.User{ID: 100, UserName: "inviter"},
			NewChatMembers: members, MessageID: 55}
	}
	sentTexts := func(api *mocks.TbAPIMock) []string {
		var res []string
		for _, c := range api.SendCalls() {
			if m, ok := c.C.(tbapi.MessageConfig); ok {
				res = append(res, m.Text)
			}
		}
		return res
	}

	t.Run("every member is checked with mapped fields", func(t *testing.T) {
		e := setup(t, spamFor(), nil)
		err := e.l.procJoin(context.Background(), joinMsg(123,
			tbapi.User{ID: 1, UserName: "first", FirstName: " Green ", LastName: " Shop ", IsPremium: true},
			tbapi.User{ID: 2, FirstName: "Anna"},
		))
		require.NoError(t, err)
		require.Len(t, e.bot.OnJoinCalls(), 2, "both members, not the inviter")
		assert.Equal(t, bot.User{ID: 1, Username: "first", DisplayName: "Green Shop", FirstName: "Green", LastName: "Shop",
			IsPremium: true}, e.bot.OnJoinCalls()[0].User)
		assert.Equal(t, bot.User{ID: 2, DisplayName: "Anna", FirstName: "Anna"}, e.bot.OnJoinCalls()[1].User)
		assert.Empty(t, e.api.RequestCalls(), "no ban for clean members")
		assert.Empty(t, e.api.SendCalls(), "no notification for clean members")
	})

	t.Run("join in another chat is not checked", func(t *testing.T) {
		e := setup(t, spamFor(1), nil)
		require.NoError(t, e.l.procJoin(context.Background(), joinMsg(777, tbapi.User{ID: 1})))
		assert.Empty(t, e.bot.OnJoinCalls())
		assert.Empty(t, e.api.RequestCalls())
	})

	t.Run("bot itself and superusers are skipped", func(t *testing.T) {
		e := setup(t, spamFor(), nil)
		require.NoError(t, e.l.procJoin(context.Background(), joinMsg(123,
			tbapi.User{ID: 5, UserName: "tgspambot", IsBot: true},
			tbapi.User{ID: 6, UserName: "admin"},
			tbapi.User{ID: 7, FirstName: "NoUsername"},
		)))
		require.Len(t, e.bot.OnJoinCalls(), 1)
		assert.Equal(t, int64(7), e.bot.OnJoinCalls()[0].User.ID)
	})

	t.Run("empty bot username does not skip members without username", func(t *testing.T) {
		e := setup(t, spamFor(), func(l *TelegramListener) { l.BotUsername = "" })
		require.NoError(t, e.l.procJoin(context.Background(), joinMsg(123, tbapi.User{ID: 7, FirstName: "NoUsername"})))
		require.Len(t, e.bot.OnJoinCalls(), 1)
	})

	t.Run("spam member is banned and reported", func(t *testing.T) {
		e := setup(t, spamFor(42), nil)
		require.NoError(t, e.l.procJoin(context.Background(), joinMsg(123, tbapi.User{ID: 42, UserName: "spammer"})))

		require.Len(t, e.api.RequestCalls(), 1)
		ban, ok := e.api.RequestCalls()[0].C.(tbapi.BanChatMemberConfig)
		require.True(t, ok)
		assert.Equal(t, int64(123), ban.ChatID)
		assert.Equal(t, int64(42), ban.UserID)

		require.Len(t, e.locator.AddSpamCalls(), 1)
		assert.Equal(t, int64(42), e.locator.AddSpamCalls()[0].UserID)
		assert.Len(t, e.locator.AddSpamCalls()[0].Checks, 4)

		require.Len(t, e.logger.SaveCalls(), 1)
		assert.Equal(t, "[join spam]", e.logger.SaveCalls()[0].Msg.Text)
		assert.Equal(t, int64(42), e.logger.SaveCalls()[0].Msg.From.ID)

		require.Len(t, e.api.SendCalls(), 1)
		sent := e.api.SendCalls()[0].C.(tbapi.MessageConfig)
		assert.Equal(t, int64(999), sent.ChatID)
		assert.Equal(t, "permanently banned @spammer (42) on join by lua-names, lua-premium", sent.Text)
		assert.Contains(t, sent.Entities, tbapi.MessageEntity{Type: "text_link", Offset: 19, Length: 13, URL: "tg://user?id=42"})
		markup, ok := sent.ReplyMarkup.(tbapi.InlineKeyboardMarkup)
		require.True(t, ok)
		assert.Equal(t, "?42:0", *markup.InlineKeyboard[0][0].CallbackData)
		assert.Equal(t, "!42:0", *markup.InlineKeyboard[0][1].CallbackData)
	})

	t.Run("soft-ban restricts and says so", func(t *testing.T) {
		e := setup(t, spamFor(42), func(l *TelegramListener) { l.SoftBanMode = true })
		require.NoError(t, e.l.procJoin(context.Background(), joinMsg(123, tbapi.User{ID: 42, UserName: "spammer"})))
		require.Len(t, e.api.RequestCalls(), 1)
		restrict, ok := e.api.RequestCalls()[0].C.(tbapi.RestrictChatMemberConfig)
		require.True(t, ok)
		assert.Equal(t, int64(42), restrict.UserID)
		texts := sentTexts(e.api)
		require.Len(t, texts, 1)
		assert.True(t, strings.HasPrefix(texts[0], "restricted @spammer (42) "), texts[0])
	})

	t.Run("dry and training do not ban", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(l *TelegramListener)
			prefix string
		}{
			{name: "dry", mutate: func(l *TelegramListener) { l.Dry = true }, prefix: "[dry run] would have permanently banned"},
			{name: "training", mutate: func(l *TelegramListener) { l.TrainingMode = true },
				prefix: "[training] would have permanently banned"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e := setup(t, spamFor(42), tc.mutate)
				require.NoError(t, e.l.procJoin(context.Background(), joinMsg(123, tbapi.User{ID: 42, UserName: "spammer"})))
				assert.Empty(t, e.api.RequestCalls())
				texts := sentTexts(e.api)
				require.Len(t, texts, 1)
				assert.True(t, strings.HasPrefix(texts[0], tc.prefix), texts[0])
			})
		}
	})

	t.Run("no admin chat, no notification", func(t *testing.T) {
		e := setup(t, spamFor(42), func(l *TelegramListener) { l.adminChatID = 0 })
		require.NoError(t, e.l.procJoin(context.Background(), joinMsg(123, tbapi.User{ID: 42, UserName: "spammer"})))
		require.Len(t, e.api.RequestCalls(), 1, "still banned")
		assert.Empty(t, e.api.SendCalls())
	})

	t.Run("ban error for one member does not stop the next", func(t *testing.T) {
		e := setup(t, spamFor(1, 2), nil)
		e.api.RequestFunc = func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
			if ban, ok := c.(tbapi.BanChatMemberConfig); ok && ban.UserID == 1 {
				return nil, errors.New("ban failed")
			}
			return &tbapi.APIResponse{Ok: true}, nil
		}
		err := e.l.procJoin(context.Background(), joinMsg(123, tbapi.User{ID: 1}, tbapi.User{ID: 2}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ban failed")
		require.Len(t, e.bot.OnJoinCalls(), 2)
		require.Len(t, e.api.RequestCalls(), 2)
		assert.Equal(t, int64(2), e.api.RequestCalls()[1].C.(tbapi.BanChatMemberConfig).UserID)
		assert.Len(t, sentTexts(e.api), 1, "only the banned member is reported")
	})
}

func TestTelegramListener_DoJoinCheckWithCleanup(t *testing.T) {
	for _, deleteJoin := range []bool{true, false} {
		t.Run(fmt.Sprintf("delete join messages %v", deleteJoin), func(t *testing.T) {
			mockAPI := &mocks.TbAPIMock{
				GetChatFunc: func(config tbapi.ChatInfoConfig) (tbapi.ChatFullInfo, error) {
					return tbapi.ChatFullInfo{ID: 123}, nil
				},
				GetChatAdministratorsFunc: func(config tbapi.ChatAdministratorsConfig) ([]tbapi.ChatMember, error) {
					return nil, nil
				},
				SendFunc: func(c tbapi.Chattable) (tbapi.Message, error) { return tbapi.Message{}, nil },
				RequestFunc: func(c tbapi.Chattable) (*tbapi.APIResponse, error) {
					if _, ok := c.(tbapi.BanChatMemberConfig); ok {
						return nil, errors.New("ban failed")
					}
					return &tbapi.APIResponse{Ok: true}, nil
				},
			}
			b := &mocks.BotMock{OnJoinFunc: func(user bot.User) bot.Response {
				return bot.Response{BanInterval: bot.PermanentBanDuration, User: user,
					CheckResults: []spamcheck.Response{{Name: "lua-names", Spam: true}}}
			}}
			locator, teardown := prepTestLocator(t)
			defer teardown()

			l := TelegramListener{TbAPI: mockAPI, Bot: b, Group: "gr", Locator: locator, DeleteJoinMessages: deleteJoin,
				SpamLogger: &mocks.SpamLoggerMock{SaveFunc: func(msg *bot.Message, response *bot.Response) {}}}

			updChan := make(chan tbapi.Update, 1)
			updChan <- tbapi.Update{Message: &tbapi.Message{Chat: tbapi.Chat{ID: 123},
				From: &tbapi.User{ID: 42, UserName: "spammer"}, NewChatMembers: []tbapi.User{{ID: 42, UserName: "spammer"}},
				MessageID: 55}}
			close(updChan)
			mockAPI.GetUpdatesChanFunc = func(config tbapi.UpdateConfig) tbapi.UpdatesChannel { return updChan }

			err := l.Do(context.Background())
			require.EqualError(t, err, "telegram update chan closed")
			require.Len(t, b.OnJoinCalls(), 1, "join check runs whatever the cleanup flags are")

			deleted := false
			for _, c := range mockAPI.RequestCalls() {
				if del, ok := c.C.(tbapi.DeleteMessageConfig); ok && del.MessageID == 55 {
					deleted = true
				}
			}
			_, stored := locator.Message(context.Background(), "new_123_42")
			if deleteJoin {
				assert.True(t, deleted, "join message deleted after a failed ban")
				assert.False(t, stored)
			} else {
				assert.False(t, deleted)
				assert.True(t, stored, "join message stored after a failed ban")
			}
		})
	}
}
