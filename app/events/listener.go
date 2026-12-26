// Package events provide event handlers for telegram bot and all the high-level event handlers.
// It parses messages, sends them to the spam detector and handles the results. It can also ban users
// and send messages to the admin.
//
// In addition to that, it provides support for admin chat handling allowing to unban users via the web service and
// update the list of spam samples.
package events

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	tbapi "github.com/OvyFlash/telegram-bot-api"
	cache "github.com/go-pkgz/expirable-cache/v3"
	"github.com/hashicorp/go-multierror"

	"github.com/umputun/tg-spam/app/bot"
	"github.com/umputun/tg-spam/app/config"
	"github.com/umputun/tg-spam/lib/spamcheck"
)

//go:generate moq --out mocks/spam_logger.go --pkg mocks --with-resets --skip-ensure . SpamLogger

// SpamLogger is an interface for spam logger
type SpamLogger interface {
	Save(msg *bot.Message, response *bot.Response)
}

// SpamLoggerFunc is a function that implements SpamLogger interface
type SpamLoggerFunc func(msg *bot.Message, response *bot.Response)

// Save is a function that implements SpamLogger interface
func (f SpamLoggerFunc) Save(msg *bot.Message, response *bot.Response) {
	f(msg, response)
}

// TelegramListener listens to tg update, forward to bots and send back responses
// Not thread safe
type TelegramListener struct {
	TbAPI                   TbAPI         // telegram bot API
	SpamLogger              SpamLogger    // logger to save spam to files and db
	Bot                     Bot           // bot to handle messages
	BotUsername             string        // telegram bot username (without "@" prefix)
	Group                   string        // can be int64 or public group username (without "@" prefix)
	AdminGroup              string        // can be int64 or public group username (without "@" prefix)
	IdleDuration            time.Duration // idle timeout to send "idle" message to bots
	HTTPTimeout             time.Duration // HTTP request timeout for the Telegram bot API
	SuperUsers              SuperUsers    // list of superusers, can ban and report spam, can't be banned
	TestingIDs              []int64       // list of chat IDs to test the bot
	StartupMsg              string        // message to send on startup to the primary chat
	WarnMsg                 string        // message to send on warning
	UnbanMsg                string        // message sent in the chat to the unbanned user
	UsernameLabel           string        // used in public messages when bot fails to extract username to mention
	NoSpamReply             bool          // do not reply on spam messages in the primary chat
	SuppressJoinMessage     bool          // delete join message when kick out user
	DeleteJoinMessages      bool          // delete join messages immediately
	DeleteLeaveMessages     bool          // delete leave messages immediately
	TrainingMode            bool          // do not ban users, just report and train spam detector
	SoftBanMode             bool          // do not ban users, but restrict their actions
	Locator                 Locator       // message locator to get info about messages
	ReportConfig            ReportConfig  // user spam reporting configuration
	DisableAdminSpamForward bool          // disable forwarding spam reports to admin chat support
	NoLinks                 bool          // show spam text in admin chat reports without clickable links
	Dry                     bool          // dry run, do not ban or send messages
	AggressiveCleanup       bool          // delete all messages from user when banned via /spam command
	AggressiveCleanupLimit  int           // max messages to delete in aggressive cleanup mode
	WarnThreshold           int           // auto-ban after N warns within window (0=disabled)
	WarnWindow              time.Duration // sliding window for counting warns
	Warnings                Warnings      // storage for admin /warn records
	AdmitDocuments          bool          // admit text-less documents for detector checks and locator-backed counters
	AdmitContacts           bool          // admit text-less shared contacts for detector checks and locator-backed counters
	AdmitAudio              bool          // admit caption-less audio files for detector checks and locator-backed counters
	AdmitStickers           bool          // admit stickers for detector checks and locator-backed counters

	adminHandler    *admin
	reportsHandler  *userReports
	dmUsers         dmUsers // recent DM senders, stored in memory for admin UI
	chatID          int64
	adminChatID     int64
	linkedChannelID int64 // channel linked to the discussion group, resolved at startup

	hamAlbums cache.Cache[string, string] // album key to media kind, "" once blocked by spam; created on first use

	msgs struct {
		once sync.Once
		ch   chan bot.Response
	}

	// serializes extra-message deletion goroutines so concurrent spam bursts still respect
	// the per-request rate limiting inside deleteExtraMessages
	extraDeletesMu sync.Mutex
}

// GetDMUsers returns the list of recent DM senders
func (l *TelegramListener) GetDMUsers() []DMUser {
	return l.dmUsers.List()
}

// Do process all events, blocked call
func (l *TelegramListener) Do(ctx context.Context) error {
	log.Printf("[INFO] start telegram listener for %q", l.Group)

	if l.TrainingMode {
		log.Printf("[WARN] training mode, no bans")
	}

	if l.SoftBanMode {
		log.Printf("[INFO] soft ban mode, no bans but restrictions")
	}

	// get chat ID for the group we are monitoring
	var getChatErr error
	if l.chatID, getChatErr = l.getChatID(ctx, l.Group); getChatErr != nil {
		return fmt.Errorf("failed to get chat ID for group %q: %w", l.Group, getChatErr)
	}
	log.Printf("[INFO] primary chat ID: %d", l.chatID)

	for _, lookup := range []struct {
		name string
		run  func() error
	}{
		{name: "resolve linked channel", run: l.resolveLinkedChannel},
		{name: "update superusers", run: l.updateSupers},
	} {
		if err := RetryTelegramLookup(ctx, lookup.name, lookup.run); err != nil {
			if ctx.Err() != nil || isTelegramTimeout(err) {
				return err
			}
			log.Printf("[WARN] failed to %s: %v", lookup.name, err)
		}
	}

	if l.AdminGroup != "" {
		// get chat ID for the admin group
		if l.adminChatID, getChatErr = l.getChatID(ctx, l.AdminGroup); getChatErr != nil {
			return fmt.Errorf("failed to get chat ID for admin group %q: %w", l.AdminGroup, getChatErr)
		}
		log.Printf("[INFO] admin chat ID: %d", l.adminChatID)
	}

	l.msgs.once.Do(func() {
		l.msgs.ch = make(chan bot.Response, 100)
		if l.IdleDuration == 0 {
			l.IdleDuration = 30 * time.Second
		}
	})

	// send startup message if any set
	if l.StartupMsg != "" && !l.TrainingMode && !l.Dry {
		if err := l.sendBotResponse(bot.Response{Send: true, Text: l.StartupMsg}, l.chatID, NotificationSilent); err != nil {
			log.Printf("[WARN] failed to send startup message, %v", err)
		} else {
			log.Printf("[DEBUG] startup message sent")
		}
	}

	l.adminHandler = &admin{
		tbAPI: l.TbAPI, bot: l.Bot, locator: l.Locator, superUsers: l.SuperUsers,
		primChatID: l.chatID, linkedChannelID: l.linkedChannelID, adminChatID: l.adminChatID,
		trainingMode: l.TrainingMode, softBan: l.SoftBanMode, dry: l.Dry,
		warnMsg: l.WarnMsg, unbanMsg: l.UnbanMsg, usernameLabel: l.UsernameLabel,
		aggressiveCleanup: l.AggressiveCleanup, aggressiveCleanupLimit: l.AggressiveCleanupLimit,
		warnings: l.Warnings, warnThreshold: l.WarnThreshold, warnWindow: l.WarnWindow, noLinks: l.NoLinks,
	}

	l.reportsHandler = &userReports{
		ReportConfig: l.ReportConfig,
		tbAPI:        l.TbAPI, bot: l.Bot, locator: l.Locator, superUsers: l.SuperUsers,
		primChatID: l.chatID, linkedChannelID: l.linkedChannelID, adminChatID: l.adminChatID,
		trainingMode: l.TrainingMode, softBanMode: l.SoftBanMode, dry: l.Dry, noLinks: l.NoLinks,
	}

	adminForwardStatus := "enabled"
	if l.DisableAdminSpamForward {
		adminForwardStatus = "disabled"
	}
	log.Printf("[DEBUG] admin handler created, spam forwarding %s, %+v", adminForwardStatus, l.adminHandler)

	if l.AggressiveCleanup {
		log.Printf("[INFO] aggressive cleanup enabled, messages from user will be deleted on ban, limit %d",
			l.AggressiveCleanupLimit)
	}

	u := tbapi.NewUpdate(0)
	httpTimeout := cmp.Or(l.HTTPTimeout, config.DefaultTelegramTimeout)
	// leave time for the request and response to travel outside the long poll
	reserve := min(5*time.Second, httpTimeout/2)
	u.Timeout = int(min((httpTimeout-reserve)/time.Second, 60))
	u.AllowedUpdates = []string{"message", "edited_message", "callback_query", "message_reaction"}

	updates := l.TbAPI.GetUpdatesChan(u)
	log.Printf("[DEBUG] start listening for updates")
	// single reusable idle timer, re-armed each iteration: time.After in a loop leaks one
	// live timer per update until it fires
	idleTimer := time.NewTimer(l.IdleDuration)
	defer idleTimer.Stop()
	for {
		idleTimer.Reset(l.IdleDuration)
		select {
		case <-ctx.Done():
			return fmt.Errorf("listener context canceled: %w", ctx.Err())

		case update, ok := <-updates:
			if !ok {
				return fmt.Errorf("telegram update chan closed")
			}

			// messages from the new supergroup fail isChatAllowed and are dropped silently, while this
			// service message still arrives in the old chat and carries the replacement id
			if update.Message != nil && update.Message.MigrateToChatID != 0 && update.Message.Chat.ID == l.chatID {
				log.Printf("[ERROR] group %d was upgraded to a supergroup, new chat id is %d; "+
					"update the configured primary group id to %d and restart, moderation is stopped until then",
					l.chatID, update.Message.MigrateToChatID, update.Message.MigrateToChatID)
			}

			// handle admin chat messages. can be just messages (MsgHandler will ignore those)
			// or forwards of undetected spam by admins to admin's chat (in this case MsgHandler will process them and ban/train)
			if update.Message != nil && update.Message.From != nil &&
				l.isAdminChat(update.Message.Chat.ID, update.Message.From.UserName, update.Message.From.ID) {
				if l.DisableAdminSpamForward {
					continue
				}
				if err := l.adminHandler.MsgHandler(update); err != nil {
					log.Printf("[WARN] failed to process admin chat message: %v", err)
					l.postErrorToAdmin(err)
				}
				continue
			}

			// handle admin chat inline buttons - route based on callback prefix
			if update.CallbackQuery != nil {
				callbackData := update.CallbackQuery.Data

				// delegate report callbacks (prefixes R+, R-, R?, R!, RX) to reportsHandler
				if len(callbackData) >= 3 && callbackData[:1] == "R" {
					if err := l.reportsHandler.HandleReportCallback(ctx, update.CallbackQuery); err != nil {
						log.Printf("[WARN] failed to process report callback: %v", err)
						l.postErrorToAdmin(err)
					}
				} else {
					// all other callbacks (?, +, !, or no prefix) go to admin handler
					if err := l.adminHandler.InlineCallbackHandler(update.CallbackQuery); err != nil {
						log.Printf("[WARN] failed to process callback: %v", err)
						l.postErrorToAdmin(err)
					}
				}
				continue
			}

			// handle edited messages
			if update.EditedMessage != nil {
				log.Printf("[INFO] processing edited message, id: %d", update.EditedMessage.MessageID)
				// we need to process an edited message as a new message, so we create a new update object
				// and copy the edited message to the message field.
				editedUpdate := tbapi.Update{
					Message: update.EditedMessage,
				}
				if err := l.procEvents(editedUpdate); err != nil {
					log.Printf("[WARN] failed to process edited message update: %v", err)
				}
				continue
			}

			if update.MessageReaction != nil {
				if err := l.procReaction(ctx, update.MessageReaction); err != nil {
					log.Printf("[WARN] failed to process reaction: %v", err)
				}
				continue
			}

			if update.Message == nil {
				continue
			}

			if update.Message.NewChatMembers != nil {
				// the join check runs first, so it works whatever the join message cleanup does
				if err := l.procJoin(ctx, update.Message); err != nil {
					log.Printf("[WARN] %v", err)
				}
				// handle join messages with mutually exclusive logic to prevent double-deletion:
				// - if DeleteJoinMessages=true: delete immediately, don't store in locator
				// - if DeleteJoinMessages=false: store in locator for potential later deletion via SuppressJoinMessage
				// this prevents "message not found" errors when both flags are enabled
				if l.DeleteJoinMessages {
					l.deleteSystemMessage(update.Message.MessageID, update.Message.Chat.ID, "join")
				} else {
					err := l.procNewChatMemberMessage(update)
					if err != nil {
						log.Printf("[WARN] failed to process new chat member: %v", err)
					}
				}
				continue
			}

			// handle left member messages, i.e. "blah blah removed from the chat"
			if update.Message.LeftChatMember != nil {
				if l.SuppressJoinMessage {
					// delete the stored join message when user leaves
					err := l.procLeftChatMemberMessage(update)
					if err != nil {
						log.Printf("[WARN] failed to process left chat member: %v", err)
					}
				}
				// immediately delete leave message if requested
				if l.DeleteLeaveMessages {
					l.deleteSystemMessage(update.Message.MessageID, update.Message.Chat.ID, "leave")
				}
				continue
			}

			// messages without a sender can't be matched against superusers or report commands,
			// send them straight to the regular processing which handles nil From safely
			if update.Message.From == nil {
				if err := l.procEvents(update); err != nil {
					log.Printf("[WARN] failed to process update: %v", err)
				}
				continue
			}

			// handle spam reports from superusers, the linked channel, and anonymous
			// group admins. a message posted "as the chat" always comes from an admin:
			// the Bot API describes sender_chat as "the supergroup itself for messages
			// sent by its anonymous administrators"
			fromSuper := l.SuperUsers.IsSuper(update.Message.From.UserName, update.Message.From.ID) ||
				l.isLinkedChannel(update.Message) ||
				l.isAnonymousGroupAdmin(update.Message)
			if update.Message.ReplyToMessage != nil && fromSuper {
				if l.procSuperReply(update) {
					// superuser command processed, skip the rest
					continue
				}
			}

			// delete orphaned report commands (sent without replying to a message)
			if !fromSuper && l.isReportCommand(update.Message.Text) && update.Message.ReplyToMessage == nil {
				log.Printf("[DEBUG] deleting orphaned report command %q from %s (%d)",
					update.Message.Text, update.Message.From.UserName, update.Message.From.ID)
				_, err := l.TbAPI.Request(tbapi.DeleteMessageConfig{
					MessageID: update.Message.MessageID,
					ChatID:    update.Message.Chat.ID})
				if err != nil {
					log.Printf("[WARN] failed to delete orphaned report message %d: %v", update.Message.MessageID, err)
				}
				continue
			}

			// drop report commands sent in any other chat, testing chats included. the reports handler
			// deletes and bans by message and user IDs in the monitored group, and those IDs belong to the
			// chat the report came from; the spam check would judge a quote of the reported text as the reporter's
			if update.Message.ReplyToMessage != nil && !fromSuper && update.Message.Chat.ID != l.chatID &&
				l.isReportCommand(update.Message.Text) {
				log.Printf("[DEBUG] ignoring report command %q from chat %d, not the monitored group",
					update.Message.Text, update.Message.Chat.ID)
				continue
			}

			// handle spam reports from regular users. senders posting on behalf of a chat
			// (anonymous admin, "post as channel") are excluded: their From is a telegram pseudo-user
			// which can never be an approved reporter, so the report would be dropped after the
			// command message is already deleted
			if update.Message.ReplyToMessage != nil && !fromSuper && update.Message.SenderChat == nil {
				if l.procUserReply(ctx, update) {
					// user command processed, skip the rest
					continue
				}
			}

			// process regular messages, the main part of the bot
			if err := l.procEvents(update); err != nil {
				log.Printf("[WARN] failed to process update: %v", err)
				continue
			}

		case <-idleTimer.C: // hit bots on idle timeout
			resp := l.Bot.OnMessage(bot.Message{Text: "idle"}, false)
			if err := l.sendBotResponse(resp, l.chatID, NotificationSilent); err != nil {
				log.Printf("[WARN] failed to respond on idle, %v", err)
			}
		}
	}
}

func (l *TelegramListener) procEvents(update tbapi.Update) error {
	msgJSON, errJSON := json.Marshal(update.Message)
	if errJSON != nil {
		return fmt.Errorf("failed to marshal update.Message to json: %w", errJSON)
	}

	// intercept private (DM) messages before any other processing.
	// stores the sender info for the admin UI and silently drops the message.
	if update.Message.Chat.Type == "private" {
		if update.Message.From == nil {
			return nil
		}
		from := update.Message.From
		displayName := strings.TrimSpace(from.FirstName + " " + from.LastName)
		l.dmUsers.Add(DMUser{
			UserID:      from.ID,
			UserName:    from.UserName,
			DisplayName: displayName,
			Timestamp:   time.Now(),
		})
		return nil
	}

	fromChat := update.Message.Chat.ID
	// ignore messages from other chats except the one we are monitor and ones from the test list
	if !l.isChatAllowed(fromChat) {
		return nil
	}

	log.Printf("[DEBUG] %s", string(msgJSON))
	msg := transform(update.Message)

	// a text-less document, shared contact, audio file or sticker is admitted only when its own check is on. once
	// admitted it is stored by the locator, inflating the per-user count --max-short-msg-count bans on, and it reaches
	// the checks that need no message text: stop-words (matched against username and user ID too),
	// username-symbols, lua plugins and CAS, which runs when --cas.token is set and bans permanently
	documentAdmitted := msg.WithDocument && l.AdmitDocuments
	contactAdmitted := msg.WithContact && l.AdmitContacts
	audioAdmitted := msg.WithAudio && l.AdmitAudio
	stickerAdmitted := msg.WithSticker && l.AdmitStickers

	if strings.TrimSpace(msg.Text) == "" && msg.Image == nil && !msg.WithVideoNote && !msg.WithVideo &&
		!msg.WithForward && !msg.WithExternalReply && !documentAdmitted && !contactAdmitted && !audioAdmitted &&
		!stickerAdmitted {
		// an edit that removed the text is not checked, so its earlier text would keep counting as a duplicate
		if update.Message.EditDate != 0 {
			l.Bot.ForgetMessage(*msg)
		}
		return nil
	}
	ctx := context.TODO()
	log.Printf("[DEBUG] incoming msg: %+v", strings.ReplaceAll(msg.Text, "\n", " "))
	log.Printf("[DEBUG] incoming msg details: %+v", msg)

	// use channel identity for locator when message is sent on behalf of a channel
	locatorUserID := msg.From.ID
	locatorUserName := msg.From.Username
	if msg.SenderChat.ID != 0 {
		locatorUserID = msg.SenderChat.ID
		locatorUserName = msg.SenderChat.UserName
	}

	albumKey, albumKind := l.albumItem(update.Message, msg, fromChat, locatorUserID)
	if l.isHamAlbumSibling(albumKey, albumKind, update.Message, msg) {
		log.Printf("[DEBUG] skip caption-less item %d of album %s, its captioned item passed as ham", msg.ID,
			update.Message.MediaGroupID)
		return nil
	}

	if err := l.Locator.AddMessage(ctx, msg.Text, fromChat, locatorUserID, locatorUserName, msg.ID); err != nil {
		log.Printf("[WARN] failed to add message to locator: %v", err)
	}

	// skip spam check for anonymous admin posts from this group or from the linked channel.
	// when admins post "as the group", SenderChat.ID equals the group's chat ID;
	// when the linked channel posts, SenderChat.ID equals the linked channel ID. that ID stays 0 after a failed
	// startup lookup, so its automatic forwards are also recognized by the flag Telegram sets on them.
	ownAutoForward := update.Message.IsAutomaticForward && fromChat == l.chatID
	if msg.SenderChat.ID != 0 &&
		(msg.SenderChat.ID == fromChat || msg.SenderChat.ID == l.linkedChannelID || ownAutoForward) {
		log.Printf("[DEBUG] skipping spam check for anonymous admin post from group itself or linked channel")
		return nil
	}

	resp := l.Bot.OnMessage(*msg, false)

	if !resp.Send { // not spam
		if albumKey != "" && update.Message.EditDate == 0 && strings.TrimSpace(msg.Text) != "" {
			l.markAlbum(albumKey, albumKind)
		}
		return nil
	}

	if albumKey != "" {
		l.markAlbum(albumKey, "")
	}

	// send response to the channel if allowed
	if resp.Send && !l.NoSpamReply && !l.TrainingMode {
		if err := l.sendBotResponse(resp, fromChat, NotificationSilent); err != nil {
			log.Printf("[WARN] failed to respond on update, %v", err)
		}
	}

	errs := new(multierror.Error)

	// ban user if requested by bot
	if resp.Send && resp.BanInterval > 0 {
		log.Printf("[DEBUG] ban initiated for %+v", resp)
		l.SpamLogger.Save(msg, &resp)
		spamUserID := msg.From.ID
		if msg.SenderChat.ID != 0 {
			spamUserID = msg.SenderChat.ID
		}
		if err := l.Locator.AddSpam(ctx, spamUserID, resp.CheckResults); err != nil {
			log.Printf("[WARN] failed to add spam to locator: %v", err)
		}
		banUserStr := l.getBanUsername(resp, update)

		if l.SuperUsers.IsSuper(msg.From.Username, msg.From.ID) {
			if l.TrainingMode {
				l.adminHandler.ReportBan(banUserStr, msg)
			}
			log.Printf("[DEBUG] superuser %s requested ban, ignored", banUserStr)
			return nil
		}

		banReq := banRequest{duration: resp.BanInterval, userID: resp.User.ID, channelID: resp.ChannelID, userName: banUserStr,
			chatID: fromChat, dry: l.Dry, training: l.TrainingMode, tbAPI: l.TbAPI, restrict: l.SoftBanMode}
		if err := banUserOrChannel(banReq); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to ban %s: %w", banUserStr, err))
		} else if l.adminChatID != 0 && msg.From.ID != 0 {
			l.adminHandler.ReportBan(banUserStr, msg)
		}
	}

	// delete extra messages if spam detected (e.g., duplicates); runs in a goroutine because the
	// rate-limit sleeps between deletions would otherwise stall the single-threaded update loop,
	// same pattern as admin's aggressiveCleanup
	go l.deleteExtraMessages(resp.CheckResults, msg.From.ID, msg.From.Username, fromChat)

	// delete message if requested by bot
	canDelete := resp.DeleteReplyTo && resp.ReplyTo != 0 && !l.Dry &&
		!l.SuperUsers.IsSuper(msg.From.Username, msg.From.ID) && !l.TrainingMode
	if canDelete {
		if _, err := l.TbAPI.Request(tbapi.DeleteMessageConfig{
			MessageID: resp.ReplyTo,
			ChatID:    fromChat}); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to delete message %d: %w", resp.ReplyTo, err))
		}
	}

	if err := errs.ErrorOrNil(); err != nil {
		return fmt.Errorf("processing events failed: %w", err)
	}
	return nil
}

func (l *TelegramListener) albumItem(m *tbapi.Message, msg *bot.Message, chatID, senderID int64) (key, kind string) {
	switch {
	case msg.Image != nil:
		kind = "photo"
	case msg.WithVideo:
		kind = "video"
	}
	if m.MediaGroupID == "" || kind == "" {
		return "", ""
	}
	return fmt.Sprintf("%d:%d:%s", chatID, senderID, m.MediaGroupID), kind
}

// isHamAlbumSibling exists because the album caption arrives on a separate update, so a standalone check
// can flag a caption-less item of an album that already passed as ham. the kind must match on purpose:
// a captioned photo must not exempt a caption-less video
func (l *TelegramListener) isHamAlbumSibling(key, kind string, m *tbapi.Message, msg *bot.Message) bool {
	if key == "" || l.hamAlbums == nil || m.EditDate != 0 || strings.TrimSpace(msg.Text) != "" {
		return false
	}
	if msg.WithForward || msg.WithExternalReply || msg.WithKeyboard || msg.WithGiveaway || msg.WithContact ||
		msg.WithSticker || msg.WithDocument || msg.WithAudio || msg.WithVideoNote {
		return false
	}
	v, ok := l.hamAlbums.Get(key)
	return ok && v == kind
}

// markAlbum never replaces a spam mark, so a later ham caption cannot exempt items of an album that already
// carried spam
func (l *TelegramListener) markAlbum(key, kind string) {
	if l.hamAlbums == nil {
		l.hamAlbums = cache.NewCache[string, string]().WithMaxKeys(1000).WithTTL(time.Minute)
	}
	if v, ok := l.hamAlbums.Get(key); ok && v == "" {
		return
	}
	l.hamAlbums.Set(key, kind, time.Minute)
}

// procSuperReply processes superuser commands (reply) /spam, /ban, /warn
func (l *TelegramListener) procSuperReply(update tbapi.Update) (handled bool) {
	var handle func(tbapi.Update) error
	var action, failure string
	switch {
	case strings.EqualFold(update.Message.Text, "/spam") || strings.EqualFold(update.Message.Text, "spam"):
		handle, action, failure = l.adminHandler.DirectSpamReport, "reported spam", "direct spam report"
	case strings.EqualFold(update.Message.Text, "/ban") || strings.EqualFold(update.Message.Text, "ban"):
		handle, action, failure = l.adminHandler.DirectBanReport, "requested ban", "direct ban request"
	case strings.EqualFold(update.Message.Text, "/warn") || strings.EqualFold(update.Message.Text, "warn"):
		handle, action, failure = l.adminHandler.DirectWarnReport, "requested warning", "direct warning request"
	default:
		return false
	}

	// moderation handlers target the primary chat, so the message ids must come from that chat
	if update.Message.Chat.ID != l.chatID {
		log.Printf("[DEBUG] ignoring superuser %s command %q from chat %d, not the monitored group",
			update.Message.From.UserName, update.Message.Text, update.Message.Chat.ID)
		return true
	}

	log.Printf("[DEBUG] superuser %s %s", update.Message.From.UserName, action)
	if err := handle(update); err != nil {
		log.Printf("[WARN] failed to process %s: %v", failure, err)
	}
	return true
}

// isReportCommand checks if message text is a report command variant: report, /report,
// /report@botname, and the spam, /spam aliases. superuser spam, /spam never reaches here, it is
// handled earlier by procSuperReply
func (l *TelegramListener) isReportCommand(text string) bool {
	text = strings.TrimSpace(strings.ToLower(text))

	// exact match for regular report commands, spam and /spam are aliases for non-superusers
	if text == "report" || text == "/report" || text == "spam" || text == "/spam" {
		return true
	}

	// handle "/report@botname" syntax
	if strings.HasPrefix(text, "/report@") {
		// extract everything after "@"
		afterAt := text[8:] // skip "/report@"

		// reject empty username or whitespace-only
		fields := strings.Fields(afterAt)
		if len(fields) == 0 {
			return false
		}

		// extract just the username (up to space or end of string)
		// handles cases like "/report@bot" and "/report@bot some text"
		username := fields[0]

		// if bot username not configured, reject @ commands for security
		if l.BotUsername == "" {
			return false
		}

		// case-insensitive comparison (telegram usernames are case-insensitive)
		return strings.EqualFold(username, l.BotUsername)
	}

	return false
}

// procUserReply processes regular user report commands sent as a reply: report, /report,
// /report@botname and the spam, /spam aliases, all equivalent.
// feature check is intentionally inside this function to keep command detection logic centralized.
func (l *TelegramListener) procUserReply(ctx context.Context, update tbapi.Update) (handled bool) {
	switch {
	case l.isReportCommand(update.Message.Text):
		if !l.ReportConfig.Enabled {
			log.Printf("[DEBUG] user spam reporting disabled, ignoring report command from %s (%d)",
				update.Message.From.UserName, update.Message.From.ID)
			return true // command is suppressed when feature is disabled
		}
		log.Printf("[DEBUG] user %s (%d) reported spam", update.Message.From.UserName, update.Message.From.ID)
		if err := l.reportsHandler.DirectUserReport(ctx, update); err != nil {
			log.Printf("[WARN] failed to process user spam report: %v", err)
		}
		return true
	}
	return false
}

// procJoin runs the Lua join checks for every new member of the monitored group and bans the flagged ones.
// it checks the members, not the sender of the service message, so a member added by someone else is
// checked too. the bot itself and superusers are skipped; approved users are skipped by Bot.OnJoin.
func (l *TelegramListener) procJoin(ctx context.Context, msg *tbapi.Message) error {
	if msg.Chat.ID != l.chatID {
		return nil
	}

	errs := new(multierror.Error)
	for _, member := range msg.NewChatMembers {
		if l.BotUsername != "" && strings.EqualFold(member.UserName, l.BotUsername) {
			continue
		}
		if l.SuperUsers.IsSuper(member.UserName, member.ID) {
			continue
		}

		user := bot.User{ID: member.ID, Username: member.UserName, FirstName: strings.TrimSpace(member.FirstName),
			LastName: strings.TrimSpace(member.LastName), IsPremium: member.IsPremium}
		user.DisplayName = strings.TrimSpace(user.FirstName + " " + user.LastName)

		resp := l.Bot.OnJoin(user)
		if resp.BanInterval <= 0 {
			continue
		}

		if err := l.Locator.AddSpam(ctx, resp.User.ID, resp.CheckResults); err != nil {
			log.Printf("[WARN] failed to add join spam to locator: %v", err)
		}
		l.SpamLogger.Save(&bot.Message{From: resp.User, Text: "[join spam]"}, &resp)

		banUserStr := resp.User.String()
		banReq := banRequest{
			duration: resp.BanInterval, userID: resp.User.ID, userName: banUserStr,
			chatID: l.chatID, dry: l.Dry, training: l.TrainingMode, tbAPI: l.TbAPI, restrict: l.SoftBanMode,
		}
		if err := banUserOrChannel(banReq); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to ban join spammer %s: %w", banUserStr, err))
			continue
		}
		if l.adminChatID != 0 && resp.User.ID != 0 {
			l.adminHandler.ReportUserBan(banUserStr, resp.User, l.joinBanCause(resp.CheckResults))
		}
	}
	if err := errs.ErrorOrNil(); err != nil {
		return fmt.Errorf("failed to process join check: %w", err)
	}
	return nil
}

// joinBanCause names the plugins that flagged a member on join, sorted for a stable notification text
func (l *TelegramListener) joinBanCause(results []spamcheck.Response) string {
	names := make([]string, 0, len(results))
	for _, r := range results {
		if r.Spam && r.Error == nil {
			names = append(names, r.Name)
		}
	}
	slices.Sort(names)
	return "on join by " + strings.Join(names, ", ")
}

// procNewChatMemberMessage saves new chat member message to locator. It is used to delete the message if the user kicked out
func (l *TelegramListener) procNewChatMemberMessage(update tbapi.Update) error {
	fromChat := update.Message.Chat.ID
	// ignore messages from other chats except the one we are monitor and ones from the test list
	if !l.isChatAllowed(fromChat) {
		return nil
	}

	if len(update.Message.NewChatMembers) != 1 {
		log.Printf("[DEBUG] we are expecting only one new chat member, got %d", len(update.Message.NewChatMembers))
		return nil
	}

	errs := new(multierror.Error)

	member := update.Message.NewChatMembers[0]
	msg := fmt.Sprintf("new_%d_%d", fromChat, member.ID)
	if err := l.Locator.AddMessage(context.TODO(), msg, fromChat, member.ID, "", update.Message.MessageID); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to add new chat member message to locator: %w", err))
	}

	if err := errs.ErrorOrNil(); err != nil {
		return fmt.Errorf("failed to process new chat member: %w", err)
	}
	return nil
}

// procLeftChatMemberMessage deletes the message about new chat member if the user kicked out
func (l *TelegramListener) procLeftChatMemberMessage(update tbapi.Update) error {
	fromChat := update.Message.Chat.ID
	// ignore messages from other chats except the one we are monitor and ones from the test list
	if !l.isChatAllowed(fromChat) {
		return nil
	}

	if update.Message.From.ID == update.Message.LeftChatMember.ID {
		log.Printf("[DEBUG] left chat member is the same as the message sender, ignored")
		return nil
	}
	msg, found := l.Locator.Message(context.TODO(), fmt.Sprintf("new_%d_%d", fromChat, update.Message.LeftChatMember.ID))
	if !found {
		log.Printf("[DEBUG] no new chat member message found for %d in chat %d", update.Message.LeftChatMember.ID, fromChat)
		return nil
	}
	if _, err := l.TbAPI.Request(tbapi.DeleteMessageConfig{
		ChatID: fromChat, MessageID: msg.MsgID,
	}); err != nil {
		return fmt.Errorf("failed to delete new chat member message %d: %w", msg.MsgID, err)
	}

	return nil
}

// deleteSystemMessage deletes a system message immediately
func (l *TelegramListener) deleteSystemMessage(msgID int, chatID int64, msgType string) {
	deleteMsg := tbapi.DeleteMessageConfig{
		MessageID: msgID,
		ChatID:    chatID,
	}
	if _, err := l.TbAPI.Request(deleteMsg); err != nil {
		log.Printf("[WARN] failed to delete %s message %d: %v", msgType, msgID, err)
	} else {
		log.Printf("[DEBUG] %s message %d deleted", msgType, msgID)
	}
}

// isLinkedChannel checks if the message was sent on behalf of the linked channel
func (l *TelegramListener) isLinkedChannel(msg *tbapi.Message) bool {
	return l.linkedChannelID != 0 && msg.SenderChat != nil && msg.SenderChat.ID == l.linkedChannelID
}

// isAnonymousGroupAdmin reports whether an anonymous admin of the monitored group posted the message.
// sender_chat is the group itself only for its anonymous admins' posts; other groups' admins get no rights
func (l *TelegramListener) isAnonymousGroupAdmin(msg *tbapi.Message) bool {
	return msg.SenderChat != nil && msg.Chat.ID == l.chatID && msg.SenderChat.ID == l.chatID
}

func (l *TelegramListener) isChatAllowed(fromChat int64) bool {
	if fromChat == l.chatID {
		return true
	}
	return slices.Contains(l.TestingIDs, fromChat)
}

func (l *TelegramListener) isAdminChat(fromChat int64, from string, fromID int64) bool {
	if fromChat == l.adminChatID {
		log.Printf("[DEBUG] message in admin chat %d, from %s (%d)", fromChat, from, fromID)
		if !l.SuperUsers.IsSuper(from, fromID) {
			log.Printf("[DEBUG] %s (%d) is not superuser in admin chat, ignored", from, fromID)
			return false
		}
		return true
	}
	return false
}

func (l *TelegramListener) getBanUsername(resp bot.Response, update tbapi.Update) string {
	if resp.ChannelID == 0 {
		return resp.User.String()
	}
	botChat := bot.SenderChat{
		ID: resp.ChannelID,
	}
	if update.Message.SenderChat != nil {
		botChat.UserName = update.Message.SenderChat.UserName
	}
	// if botChat.UserName not set, that means the ban comes from superuser and username should be taken from ReplyToMessage
	if botChat.UserName == "" && update.Message.ReplyToMessage != nil && update.Message.ReplyToMessage.SenderChat != nil {
		if update.Message.ReplyToMessage.ForwardOrigin != nil {
			if update.Message.ReplyToMessage.ForwardOrigin.IsUser() {
				botChat.UserName = update.Message.ReplyToMessage.ForwardOrigin.SenderUser.UserName
			}
			if update.Message.ReplyToMessage.ForwardOrigin.IsHiddenUser() {
				botChat.UserName = update.Message.ReplyToMessage.ForwardOrigin.SenderUserName
			}
		}
	}
	return fmt.Sprintf("%v", botChat)
}

// NotificationType defines how a message is delivered to users
type NotificationType int

const (
	// NotificationDefault sends message with standard notification
	NotificationDefault NotificationType = iota
	// NotificationSilent sends message without sound
	NotificationSilent
)

// postErrorToAdmin reports a failed admin action in the admin chat. the log setup masks secrets in log
// output but not in chat messages, and a network error from the Bot API client carries the bot token in
// its request URL, so the token is masked here
func (l *TelegramListener) postErrorToAdmin(err error) {
	if errResp := l.sendBotResponse(bot.Response{Send: true, Text: "error: " + redactBotToken(err.Error())},
		l.adminChatID, NotificationDefault); errResp != nil {
		log.Printf("[WARN] failed to respond on error, %v", errResp)
	}
}

// sendBotResponse sends bot's answer to tg channel
// actionText is a text for the button to unban user, optional
func (l *TelegramListener) sendBotResponse(resp bot.Response, chatID int64, notifyType NotificationType) error {
	if !resp.Send {
		return nil
	}

	log.Printf("[DEBUG] bot response - %+v, reply-to:%d", strings.ReplaceAll(resp.Text, "\n", "\\n"), resp.ReplyTo)
	tbMsg := tbapi.NewMessage(chatID, resp.Text)
	tbMsg.ParseMode = tbapi.ModeMarkdown
	tbMsg.LinkPreviewOptions = tbapi.LinkPreviewOptions{IsDisabled: true}
	tbMsg.ReplyParameters = tbapi.ReplyParameters{MessageID: resp.ReplyTo}
	tbMsg.DisableNotification = notifyType == NotificationSilent

	if err := send(tbMsg, l.TbAPI); err != nil {
		return fmt.Errorf("can't send message to telegram %q: %w", resp.Text, err)
	}

	return nil
}

func (l *TelegramListener) getChatID(ctx context.Context, group string) (int64, error) {
	if chatID, err := strconv.ParseInt(group, 10, 64); err == nil {
		return chatID, nil
	}

	var chat tbapi.ChatFullInfo
	err := RetryTelegramLookup(ctx, fmt.Sprintf("get chat ID for %q", group), func() error {
		var err error
		chat, err = l.TbAPI.GetChat(tbapi.ChatInfoConfig{SuperGroupUsername: "@" + group})
		if err != nil {
			return fmt.Errorf("getChat: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	return chat.ID, nil
}

func (l *TelegramListener) resolveLinkedChannel() error {
	chatInfo, err := l.TbAPI.GetChat(tbapi.ChatInfoConfig{ChatID: l.chatID})
	if err != nil {
		return fmt.Errorf("failed to get chat info: %w", err)
	}
	l.linkedChannelID = chatInfo.LinkedChatID
	if l.linkedChannelID != 0 {
		log.Printf("[INFO] linked channel ID: %d", l.linkedChannelID)
	}
	return nil
}

// RetryTelegramLookup tries a Telegram read up to three times, retrying only on timeouts.
func RetryTelegramLookup(ctx context.Context, operation string, lookup func() error) error {
	const (
		attempts   = 3
		retryDelay = 3 * time.Second
	)
	for attempt := 1; ctx.Err() == nil; attempt++ {
		err := lookup()
		if ctx.Err() != nil {
			break
		}
		if !isTelegramTimeout(err) {
			return err
		}
		if attempt == attempts {
			return fmt.Errorf("%s timed out after %d attempts: %w", operation, attempts, err)
		}
		log.Printf("[WARN] failed to %s: %v, retrying in %v", operation, err, retryDelay)
		select {
		case <-ctx.Done():
		case <-time.After(retryDelay):
		}
	}
	return fmt.Errorf("%s canceled: %w", operation, ctx.Err())
}

func isTelegramTimeout(err error) bool {
	timeout, ok := errors.AsType[net.Error](err)
	return ok && timeout.Timeout()
}

// updateSupers updates the list of super-users based on the chat administrators fetched from the Telegram API.
// it uses the user ID first, but can match by username if set in the list of super-users.
func (l *TelegramListener) updateSupers() error {
	isSuper := func(username string, id int64) bool {
		for _, super := range l.SuperUsers {
			if super == fmt.Sprintf("%d", id) {
				return true
			}
			if username != "" && super == username {
				return true
			}
		}
		return false
	}

	admins, err := l.TbAPI.GetChatAdministrators(tbapi.ChatAdministratorsConfig{ChatID: l.chatID})
	if err != nil {
		return fmt.Errorf("failed to get chat administrators: %w", err)
	}

	for _, admin := range admins {
		if admin.User.UserName == "" && admin.User.ID == 0 {
			continue
		}
		if isSuper(admin.User.UserName, admin.User.ID) {
			continue // already in the list
		}
		l.SuperUsers = append(l.SuperUsers, fmt.Sprintf("%d", admin.User.ID))
	}

	log.Printf("[INFO] added admins, full list of supers: {%s}", strings.Join(l.SuperUsers, ", "))
	return nil
}

// deleteExtraMessages deletes additional messages specified in check results (e.g., duplicate messages)
func (l *TelegramListener) deleteExtraMessages(checkResults []spamcheck.Response, userID int64, username string, chatID int64) {
	if len(checkResults) == 0 || l.Dry || l.TrainingMode {
		return
	}

	// don't delete messages from superusers
	if l.SuperUsers.IsSuper(username, userID) {
		log.Printf("[DEBUG] skip extra deletions for superuser %s (%d)", username, userID)
		return
	}

	// one deletion worker at a time keeps the overall delete rate at the intended limit
	l.extraDeletesMu.Lock()
	defer l.extraDeletesMu.Unlock()

	for _, checkResult := range checkResults {
		if !checkResult.Spam || len(checkResult.ExtraDeleteIDs) == 0 {
			continue
		}

		log.Printf("[INFO] deleting %d extra messages from user %d", len(checkResult.ExtraDeleteIDs), userID)
		for _, msgID := range checkResult.ExtraDeleteIDs {
			// add small delay to avoid rate limiting
			time.Sleep(35 * time.Millisecond)
			if _, err := l.TbAPI.Request(tbapi.DeleteMessageConfig{
				MessageID: msgID,
				ChatID:    chatID}); err != nil {
				// don't fail the whole operation if some messages can't be deleted
				log.Printf("[WARN] failed to delete extra message %d: %v", msgID, err)
			}
		}
	}
}

// procReaction handles a message_reaction update: checks if the reacting user is a spam bot and bans if needed.
func (l *TelegramListener) procReaction(ctx context.Context, r *tbapi.MessageReactionUpdated) error {
	if r.User == nil {
		log.Printf("[DEBUG] reaction from anonymous user, skipped")
		return nil
	}
	if r.Chat.ID != l.chatID {
		log.Printf("[DEBUG] reaction from chat %d, not primary chat %d, skipped", r.Chat.ID, l.chatID)
		return nil
	}
	// count only net new reactions; changes (👍→👎) and removals have newReactionsAdded <= 0
	newReactionsAdded := len(r.NewReaction) - len(r.OldReaction)
	if newReactionsAdded <= 0 {
		return nil
	}

	if l.SuperUsers.IsSuper(r.User.UserName, r.User.ID) {
		log.Printf("[DEBUG] superuser %s reaction ignored", r.User.UserName)
		return nil
	}

	var resp bot.Response
	for range newReactionsAdded {
		resp = l.Bot.OnReaction(r.User.ID, r.User.UserName)
		if resp.BanInterval > 0 {
			break
		}
	}
	if resp.BanInterval <= 0 {
		return nil
	}

	if err := l.Locator.AddSpam(ctx, r.User.ID, resp.CheckResults); err != nil {
		log.Printf("[WARN] failed to add reaction spam to locator: %v", err)
	}
	l.SpamLogger.Save(&bot.Message{From: resp.User, Text: "[reaction spam]"}, &resp)

	banUserStr := resp.User.String()
	banReq := banRequest{
		duration: resp.BanInterval, userID: resp.User.ID, userName: banUserStr,
		chatID: l.chatID, dry: l.Dry, training: l.TrainingMode, tbAPI: l.TbAPI, restrict: l.SoftBanMode,
	}
	if err := banUserOrChannel(banReq); err != nil {
		return fmt.Errorf("failed to ban reaction spammer %s: %w", banUserStr, err)
	}
	if l.adminChatID != 0 && resp.User.ID != 0 {
		l.adminHandler.ReportUserBan(banUserStr, resp.User, "reaction spammer")
	}
	return nil
}

// SuperUsers for moderators. Can be either username or user ID.
type SuperUsers []string

// IsSuper checks if userID or username in the list of superusers
// First it treats super as user ID, then as username
func (s SuperUsers) IsSuper(userName string, userID int64) bool {
	for _, super := range s {
		if id, err := strconv.ParseInt(super, 10, 64); err == nil {
			// super is user ID
			if userID == id {
				return true
			}
			continue
		}
		// an empty username would match an empty entry left by a trailing comma in SUPER_USER
		if userName == "" {
			continue
		}
		// super is username
		if strings.EqualFold(userName, super) || strings.EqualFold("/"+userName, super) {
			return true
		}
	}
	return false
}
