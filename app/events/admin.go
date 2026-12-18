package events

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	tbapi "github.com/OvyFlash/telegram-bot-api"
	"github.com/hashicorp/go-multierror"

	"github.com/umputun/tg-spam/app/bot"
)

//go:generate moq --out mocks/warnings.go --pkg mocks --with-resets --skip-ensure . Warnings

// Warnings is an interface for admin /warn records storage used by the warn auto-ban feature
type Warnings interface {
	Add(ctx context.Context, userID int64, userName string) error
	CountWithin(ctx context.Context, userID int64, window time.Duration) (int, error)
}

// admin is a helper to handle all admin-group related stuff, created by listener
// public methods kept public (on a private struct) to be able to recognize the api
type admin struct {
	tbAPI                  TbAPI
	bot                    Bot
	locator                Locator
	superUsers             SuperUsers
	primChatID             int64
	linkedChannelID        int64 // channel linked to the primary chat, 0 if none
	adminChatID            int64
	trainingMode           bool
	softBan                bool // if true, the user not banned automatically, but only restricted
	dry                    bool
	warnMsg                string
	unbanMsg               string
	usernameLabel          string
	aggressiveCleanup      bool
	aggressiveCleanupLimit int
	warnings               Warnings      // storage for /warn records, used by DirectWarnReport auto-ban path
	warnThreshold          int           // auto-ban after N /warn within warnWindow (0 disables auto-ban)
	warnWindow             time.Duration // sliding window for counting warns
	noLinks                bool          // put spam text and check details in pre, so links are not clickable
}

const (
	confirmationPrefix = "?"
	banPrefix          = "+"
	infoPrefix         = "!"
)

// ReportBan a ban message to admin chat with a button to unban the user.
// A ban from a testing chat is reported without buttons, since button actions target the primary chat.
func (a *admin) ReportBan(banUserStr string, msg *bot.Message) {
	log.Printf("[DEBUG] report to admin chat, ban msgsData for %s, group: %d", banUserStr, a.adminChatID)
	msgText := msg.Text
	if msg.Quote != "" {
		msgText = msg.Text + "\n" + msg.Quote
	}
	would := ""
	if a.dry {
		would = "would have "
	}

	// use channel identity for callback data when message is from a channel,
	// so that unban/info buttons operate on the actual channel, not the shared Channel_Bot user
	callbackUser := msg.From
	if msg.SenderChat.ID != 0 {
		callbackUser = bot.User{ID: msg.SenderChat.ID, Username: msg.SenderChat.UserName}
	}

	e := &entityText{}
	from := e.mark()
	e.plain(would + "permanently banned ")
	// for channels, use t.me link (tg://user doesn't resolve negative IDs)
	switch {
	case msg.SenderChat.ID != 0 && msg.SenderChat.UserName != "":
		e.link(banUserStr, "https://t.me/"+msg.SenderChat.UserName)
	case msg.SenderChat.ID != 0:
		e.plain(fmt.Sprintf("%s (%d)", banUserStr, msg.SenderChat.ID))
	default:
		e.link(banUserStr, fmt.Sprintf("tg://user?id=%d", msg.From.ID))
	}
	e.span(from, tbapi.MessageEntity{Type: "bold"})
	e.plain("\n\n")
	e.untrusted(strings.ReplaceAll(msgText, "\n", " "), a.noLinks)
	if msg.ChatID != 0 && msg.ChatID != a.primChatID {
		e.plain("\n\n")
		e.italic(fmt.Sprintf("in testing chat %d, handle it there", msg.ChatID))
		tbMsg := tbapi.NewMessage(a.adminChatID, e.text())
		tbMsg.Entities = e.entities()
		if _, err := sendEntities(tbMsg, a.tbAPI); err != nil {
			log.Printf("[WARN] failed to send admin message, %v", err)
		}
		return
	}
	if err := a.sendWithUnbanMarkup(e, callbackUser, msg.ID); err != nil {
		log.Printf("[WARN] failed to send admin message, %v", err)
	}
}

// ReportUserBan sends a ban notification for a user banned without a message (reaction spam, join check),
// with the same unban/info buttons as ReportBan. cause follows the user link on the first line.
// there is no underlying message, so msgID is 0; the unban path ignores it and deleteAndBan skips deletion for 0.
// the body stays empty, so getCleanMessage finds no text and unban adds nothing to ham samples.
func (a *admin) ReportUserBan(banUserStr string, user bot.User, cause string) {
	// keep the user link immediately after "permanently banned" or "restricted" so extractUsername parses it
	// cleanly on unban; callback text carries no formatting, so any words placed between the two get
	// captured as the name
	action := "permanently banned "
	switch {
	case a.trainingMode:
		action = "[training] would have permanently banned "
	case a.dry:
		action = "[dry run] would have permanently banned "
	case a.softBan:
		action = "restricted "
	}
	e := &entityText{}
	from := e.mark()
	e.plain(action)
	e.link(banUserStr, fmt.Sprintf("tg://user?id=%d", user.ID))
	e.plain(" " + cause)
	e.span(from, tbapi.MessageEntity{Type: "bold"})
	if err := a.sendWithUnbanMarkup(e, user, 0); err != nil {
		log.Printf("[WARN] failed to send user ban notification: %v", err)
	}
}

// MsgHandler handles messages received on admin chat. this is usually forwarded spam failed
// to be detected by the bot. we need to update spam filter with this message and ban the user.
// training mode skips the ban but still deletes the message when the locator finds it in the primary chat; dry mode does neither.
// if the locator lookup fails but ForwardOrigin provides the original sender's user ID,
// a degraded fallback path is used (see msgHandlerFallback), which cannot delete the original message.
func (a *admin) MsgHandler(update tbapi.Update) error {
	// get forwarded user ID and username; used for logging and fallback path when locator lookup fails
	fwdID, username := a.getForwardUsernameAndID(update)

	log.Printf("[DEBUG] message from admin chat: msg id: %d, update id: %d, from: %s, sender: %q (%d)",
		update.Message.MessageID, update.UpdateID, update.Message.From.UserName,
		username, fwdID)

	if username == "" && update.Message.ForwardOrigin == nil {
		// this is a regular message from admin chat, not the forwarded one, ignore it
		return nil
	}

	// this is a forwarded message from super to admin chat, it is an example of missed spam
	// we need to update spam filter with this message
	msgTxt := update.Message.Text
	if msgTxt == "" { // if no text, try to get it from the transformed message
		m := transform(update.Message)
		msgTxt = m.Text
	}

	if msgTxt == "" {
		return errors.New("empty message text")
	}

	log.Printf("[DEBUG] forwarded message from superuser %q (%d) to admin chat %d: %q",
		update.Message.From.UserName, update.Message.From.ID, a.adminChatID, msgTxt)

	// it would be nice to ban this user right away, but we don't have forwarded user ID here due to tg privacy limitation.
	// it is empty in update.Message. to ban this user, we need to get the match on the message from the locator and ban from there.
	info, ok := a.locator.Message(context.TODO(), msgTxt)
	if !ok {
		// locator lookup failed; if ForwardOrigin provides a user ID, use degraded fallback path
		if fwdID != 0 {
			return a.msgHandlerFallback(fwdID, username, msgTxt)
		}
		// no spam text here: the listener posts this error to the admin chat through Markdown
		return errors.New("forwarded message not found in locator")
	}

	log.Printf("[DEBUG] locator found message %s", info)

	// a match stored from a testing chat holds that chat's message id, so nothing can be deleted by it here.
	// the fallback isn't safe either: the forward origin can be the original author of a forwarded post.
	if info.ChatID != a.primChatID {
		return fmt.Errorf("forwarded message matched a message from another chat %d, ignored; "+
			"reply to the message with /spam in the main group", info.ChatID)
	}
	errs := new(multierror.Error)

	// check if the forwarded message will ban a super-user and ignore it
	if a.superUsers.IsSuper(info.UserName, info.UserID) {
		return fmt.Errorf("forwarded message is about super-user %s (%d), ignored", info.UserName, info.UserID)
	}

	// remove user from the approved list and from storage
	if err := a.bot.RemoveApprovedUser(info.UserID); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to remove user %d from approved list: %w", info.UserID, err))
	}

	// make a message with spam info and send to admin chat
	spamInfo := []string{}
	// check only, don't update the storage, as all we care here is to get checks results.
	// without checkOnly flag, it may add approved user to the storage after we removed it above.
	resp := a.bot.OnMessage(bot.Message{Text: msgTxt, From: bot.User{ID: info.UserID}}, true)
	spamInfoText := "**can't get spam info**"
	for _, check := range resp.CheckResults {
		spamInfo = append(spamInfo, "- "+escapeMarkDownV1Text(check.String()))
	}
	if len(spamInfo) > 0 {
		spamInfoText = strings.Join(spamInfo, "\n")
	}
	// posts by anonymous admins and by the linked channel are deleted but never banned
	ownChatSender := a.isOwnChatSender(info.UserID)
	outcome := "the user banned and message deleted"
	if ownChatSender {
		outcome = "message deleted, ban skipped for the group or its linked channel"
	}
	notify := func(outcome string) {
		newMsgText := fmt.Sprintf("**original detection results for %q (%d)**\n\n%s\n\n\n*%s*",
			escapeMarkDownV1Text(info.UserName), info.UserID, spamInfoText, outcome)
		if err := send(tbapi.NewMessage(a.adminChatID, newMsgText), a.tbAPI); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to send spap detection results to admin chat: %w", err))
		}
	}

	if a.dry {
		notify(a.modeTag() + a.actionOutcome(nil, nil, ownChatSender))
		if err := errs.ErrorOrNil(); err != nil {
			return fmt.Errorf("dry run errors: %w", err)
		}
		return nil
	}

	// a failed sample update must not stop the delete and ban; the error carries no spam text because
	// the listener posts it to the admin chat through Markdown, where links in it would be clickable
	if err := a.bot.UpdateSpam(msgTxt); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to update spam samples: %w", err))
	}

	// delete message
	_, delErr := a.tbAPI.Request(tbapi.DeleteMessageConfig{
		MessageID: info.MsgID,
		ChatID:    a.primChatID,
	})
	if delErr != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to delete message %d: %w", info.MsgID, delErr))
	} else {
		log.Printf("[INFO] message %d deleted", info.MsgID)
	}

	// skip ban for posts by anonymous admins and by the linked channel - the locator stores them under
	// the sender chat ID, and banning that would ban the group or its linked channel from the group
	var banErr error
	if ownChatSender {
		log.Printf("[WARN] skipping ban in MsgHandler, user ID %d is the group or its linked channel", info.UserID)
	} else {
		banReq := banRequest{duration: bot.PermanentBanDuration, userID: info.UserID,
			channelID: channelIDFromCallback(info.UserID),
			chatID:    a.primChatID, tbAPI: a.tbAPI, dry: a.dry, training: a.trainingMode, userName: username}
		if banErr = banUserOrChannel(banReq); banErr != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to ban user %d: %w", info.UserID, banErr))
		}
	}

	if delErr != nil || banErr != nil || a.trainingMode {
		outcome = a.modeTag() + a.actionOutcome(delErr, banErr, ownChatSender)
	}
	notify(outcome)

	if err := errs.ErrorOrNil(); err != nil {
		return fmt.Errorf("spam notification failed: %w", err)
	}
	return nil
}

// msgHandlerFallback handles the degraded fallback path when the locator lookup fails
// but ForwardOrigin provides the original sender's user ID. performs all possible actions
// (ban, spam update, remove from approved; dry mode skips the ban and the spam update, training
// the ban) and warns the admin that the original message must be deleted manually since we
// don't have the message ID from the primary chat.
func (a *admin) msgHandlerFallback(fwdID int64, username, msgTxt string) error {
	log.Printf("[INFO] locator fallback: forwarded user %q (%d), processing without locator data", username, fwdID)
	errs := new(multierror.Error)

	// check if the forwarded user is a super-user and ignore if so
	if a.superUsers.IsSuper(username, fwdID) {
		return fmt.Errorf("forwarded message is about super-user %s (%d), ignored", username, fwdID)
	}

	// remove user from the approved list
	if err := a.bot.RemoveApprovedUser(fwdID); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to remove user %d from approved list: %w", fwdID, err))
	}

	// get detection results (check only, don't update storage)
	spamInfo := []string{}
	resp := a.bot.OnMessage(bot.Message{Text: msgTxt, From: bot.User{ID: fwdID}}, true)
	spamInfoText := "**can't get spam info**"
	for _, check := range resp.CheckResults {
		spamInfo = append(spamInfo, "- "+escapeMarkDownV1Text(check.String()))
	}
	if len(spamInfo) > 0 {
		spamInfoText = strings.Join(spamInfo, "\n")
	}

	// send detection results to admin chat (no unban button - msgID is unavailable without locator)
	notify := func(outcome string) {
		detectionMsg := fmt.Sprintf("**original detection results for %q (%d)**\n\n%s\n\n\n*%s*",
			escapeMarkDownV1Text(username), fwdID, spamInfoText, outcome)
		if err := send(tbapi.NewMessage(a.adminChatID, detectionMsg), a.tbAPI); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to send spam detection results to admin chat: %w", err))
		}
	}

	if a.dry {
		notify(a.modeTag() + "user would have been banned")
		// warn admin about manual deletion even in dry mode
		warnMsg := fmt.Sprintf("⚠ *locator fallback* (dry mode): user %q (%d), original message needs manual deletion",
			escapeMarkDownV1Text(username), fwdID)
		if err := send(tbapi.NewMessage(a.adminChatID, warnMsg), a.tbAPI); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to send fallback warning: %w", err))
		}
		if err := errs.ErrorOrNil(); err != nil {
			return fmt.Errorf("dry run errors: %w", err)
		}
		return nil
	}

	if err := a.bot.UpdateSpam(msgTxt); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to update spam samples: %w", err))
	}

	// ban user (no message deletion - we don't have the message ID from primary chat)
	banReq := banRequest{duration: bot.PermanentBanDuration, userID: fwdID, chatID: a.primChatID,
		tbAPI: a.tbAPI, dry: a.dry, training: a.trainingMode, userName: username}
	outcome := "the user banned"
	if a.trainingMode {
		outcome = a.modeTag() + "user would have been banned"
	}
	if err := banUserOrChannel(banReq); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to ban user %d: %w", fwdID, err))
		outcome = "the user not banned"
	}
	notify(outcome)

	// warn admin that the original message must be deleted manually
	snippet := msgTxt
	if len([]rune(snippet)) > 100 {
		snippet = string([]rune(snippet)[:100]) + "..."
	}
	warnMsg := fmt.Sprintf("⚠ *locator fallback*: original message from %q (%d) needs manual deletion\n\n_%s_",
		escapeMarkDownV1Text(username), fwdID, escapeMarkDownV1Text(snippet))
	if err := send(tbapi.NewMessage(a.adminChatID, warnMsg), a.tbAPI); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to send fallback warning: %w", err))
	}

	if err := errs.ErrorOrNil(); err != nil {
		return fmt.Errorf("spam notification failed: %w", err)
	}
	return nil
}

// DirectSpamReport handles messages replayed with "/spam" or "spam" by admin
func (a *admin) DirectSpamReport(update tbapi.Update) error {
	return a.directReport(update, true)
}

// DirectBanReport handles messages replayed with "/ban" or "ban" by admin. doing all the same as DirectSpamReport
// but without updating spam samples
func (a *admin) DirectBanReport(update tbapi.Update) error {
	return a.directReport(update, false)
}

// DirectWarnReport handles messages replied with "/warn" or "warn" by admin.
// it removes the original message and posts a warning to the main chat.
// for channel messages, the warning targets the channel name instead of the shared Channel_Bot user.
func (a *admin) DirectWarnReport(update tbapi.Update) error {
	warnLogFrom := update.Message.ReplyToMessage.From.UserName
	warnLogID := update.Message.ReplyToMessage.From.ID
	if sc := update.Message.ReplyToMessage.SenderChat; sc != nil && sc.ID != 0 {
		warnLogFrom = a.channelDisplayName(sc)
		warnLogID = sc.ID
	}
	log.Printf("[DEBUG] direct warn by admin %q: msg id: %d, from: %q (%d)",
		update.Message.From.UserName, update.Message.ReplyToMessage.MessageID, warnLogFrom, warnLogID)
	origMsg := update.Message.ReplyToMessage

	// this is a replayed message, it is an example of something we didn't like and want to issue a warning
	msgTxt := origMsg.Text
	if msgTxt == "" { // if no text, try to get it from the transformed message
		m := transform(origMsg)
		msgTxt = m.Text
	}
	log.Printf("[DEBUG] reported warn message from superuser %q (%d): %q",
		update.Message.From.UserName, update.Message.From.ID, msgTxt)
	// check if the reply message will ban a super-user and ignore it
	if a.superUsers.IsSuper(origMsg.From.UserName, origMsg.From.ID) {
		return fmt.Errorf("warn message is from super-user %s (%d), ignored", origMsg.From.UserName, origMsg.From.ID)
	}
	errs := new(multierror.Error)
	// delete original message
	_, err := a.tbAPI.Request(tbapi.DeleteMessageConfig{
		MessageID: origMsg.MessageID,
		ChatID:    a.primChatID})
	if err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to delete message %d: %w", origMsg.MessageID, err))
	} else {
		log.Printf("[INFO] warn message %d deleted", origMsg.MessageID)
	}

	// delete reply message
	_, err = a.tbAPI.Request(tbapi.DeleteMessageConfig{
		MessageID: update.Message.MessageID,
		ChatID:    a.primChatID})
	if err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to delete message %d: %w", update.Message.MessageID, err))
	} else {
		log.Printf("[INFO] admin warn reprot message %d deleted", update.Message.MessageID)
	}

	// make a warning message and replay to origMsg.MessageID
	warnTargetName := "@" + origMsg.From.UserName
	if origMsg.SenderChat != nil && origMsg.SenderChat.ID != 0 && origMsg.SenderChat.ID != a.primChatID {
		chName := a.channelDisplayName(origMsg.SenderChat)
		if origMsg.SenderChat.UserName != "" {
			warnTargetName = "@" + chName
		} else {
			warnTargetName = chName
		}
	}
	// a warning issued on behalf of a chat (linked channel or anonymous admin) comes from a
	// telegram pseudo-user (Channel_Bot, GroupAnonymousBot); name the chat instead
	warnFrom := update.Message.From.UserName
	if sc := update.Message.SenderChat; sc != nil && sc.ID != 0 {
		warnFrom = a.channelDisplayName(sc)
	}
	warnMsg := fmt.Sprintf("warning from %s\n\n%s %s", warnFrom, warnTargetName, a.warnMsg)
	if err := send(tbapi.NewMessage(a.primChatID, escapeMarkDownV1Text(warnMsg)), a.tbAPI); err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to send warning to main chat: %w", err))
	}

	if banErr := a.trackWarnAndMaybeBan(origMsg); banErr != nil {
		errs = multierror.Append(errs, banErr)
	}

	if err := errs.ErrorOrNil(); err != nil {
		return fmt.Errorf("direct warn report failed: %w", err)
	}
	return nil
}

// warnTarget identifies the entity (user or channel) that a warn applies to.
// channelID is 0 for plain users; for channel posts it equals the SenderChat ID.
type warnTarget struct {
	userID    int64
	userName  string
	channelID int64
}

// resolveWarnTarget extracts the warn target from the original message.
// returns (target, true) for plain users and channel posts; (target, false) for
// anonymous admin posts (SenderChat == group itself, From is shared GroupAnonymousBot),
// linked channel posts and updates with no resolvable identity.
func (a *admin) resolveWarnTarget(origMsg *tbapi.Message) (warnTarget, bool) {
	if origMsg.SenderChat != nil && origMsg.SenderChat.ID != 0 {
		// anonymous admin posts have SenderChat.ID == primChatID; From identity is the
		// shared GroupAnonymousBot user. linked channel posts come from the channel that
		// owns the discussion group. tracking warns against either is meaningless
		// (banning the group itself, its linked channel or a shared bot id), so skip entirely.
		if a.isOwnChatSender(origMsg.SenderChat.ID) {
			return warnTarget{}, false
		}
		return warnTarget{
			userID:    origMsg.SenderChat.ID,
			userName:  a.channelDisplayName(origMsg.SenderChat),
			channelID: origMsg.SenderChat.ID,
		}, true
	}
	if origMsg.From != nil && origMsg.From.ID != 0 {
		return warnTarget{userID: origMsg.From.ID, userName: origMsg.From.UserName}, true
	}
	return warnTarget{}, false
}

// trackWarnAndMaybeBan records the warning and triggers an auto-ban when the
// configured threshold is reached within the sliding window. it is a no-op when
// the feature is disabled (threshold == 0), warnings storage is unwired, or the
// target cannot be resolved (anonymous admin posts, missing From/SenderChat).
// returns nil unless the ban itself fails - storage failures are logged but not propagated
// because the warning message has already been posted (best-effort).
func (a *admin) trackWarnAndMaybeBan(origMsg *tbapi.Message) error {
	if a.warnThreshold <= 0 || a.warnings == nil {
		return nil
	}
	target, ok := a.resolveWarnTarget(origMsg)
	if !ok {
		return nil
	}
	ctx := context.TODO()
	if err := a.warnings.Add(ctx, target.userID, target.userName); err != nil {
		log.Printf("[WARN] failed to record warn for %q (%d): %v", target.userName, target.userID, err)
		return nil
	}
	count, err := a.warnings.CountWithin(ctx, target.userID, a.warnWindow)
	if err != nil {
		log.Printf("[WARN] failed to count warns for %q (%d): %v", target.userName, target.userID, err)
		return nil
	}
	if count < a.warnThreshold {
		return nil
	}
	return a.executeWarnBan(target, count)
}

// executeWarnBan bans a user or channel after the warn-threshold is reached within warnWindow.
// it respects dry, training, and softBan modes, and posts an admin-chat notification.
// it does not update spam samples - a warn is not necessarily spam content.
func (a *admin) executeWarnBan(target warnTarget, count int) error {
	log.Printf("[INFO] warn auto-ban triggered for %q (%d): %d warns within %v",
		target.userName, target.userID, count, a.warnWindow)

	banReq := banRequest{
		duration:  bot.PermanentBanDuration,
		userID:    target.userID,
		channelID: target.channelID,
		chatID:    a.primChatID,
		tbAPI:     a.tbAPI,
		dry:       a.dry,
		training:  a.trainingMode,
		userName:  target.userName,
		restrict:  a.softBan,
	}
	if err := banUserOrChannel(banReq); err != nil {
		return fmt.Errorf("failed to auto-ban %q (%d) after %d warns: %w",
			target.userName, target.userID, count, err)
	}

	if a.adminChatID == 0 {
		return nil
	}

	action := "banned"
	switch {
	case a.dry:
		action = "would have banned"
	case a.trainingMode:
		action = "would have banned (training)"
	case a.softBan && target.channelID == 0:
		action = "restricted"
	}

	displayName := target.userName
	if target.channelID == 0 && target.userName != "" {
		displayName = "@" + target.userName
	}
	notification := fmt.Sprintf("**warn auto-%s** %s (%d) after %d warns within %v",
		action, escapeMarkDownV1Text(displayName), target.userID, count, a.warnWindow)
	if err := send(tbapi.NewMessage(a.adminChatID, notification), a.tbAPI); err != nil {
		return fmt.Errorf("failed to send warn auto-ban notification: %w", err)
	}
	return nil
}

// returns the user ID and username from the tg update if's forwarded message,
// or just username in case sender is hidden user
func (a *admin) getForwardUsernameAndID(update tbapi.Update) (fwdID int64, username string) {
	if update.Message.ForwardOrigin != nil {
		if update.Message.ForwardOrigin.IsUser() {
			return update.Message.ForwardOrigin.SenderUser.ID, update.Message.ForwardOrigin.SenderUser.UserName
		}
		if update.Message.ForwardOrigin.IsHiddenUser() {
			return 0, update.Message.ForwardOrigin.SenderUserName
		}
	}
	return 0, ""
}

// channelDisplayName resolves a display name for a channel from its tbapi.Chat.
// returns UserName if set, else Title if set, else "channel_<ID>".
func (a *admin) channelDisplayName(ch *tbapi.Chat) string {
	if ch == nil {
		return ""
	}
	if ch.UserName != "" {
		return ch.UserName
	}
	if ch.Title != "" {
		return ch.Title
	}
	return fmt.Sprintf("channel_%d", ch.ID)
}

// isOwnChatSender checks if the sender chat ID is the primary chat itself (anonymous admin post)
// or its linked channel. only admins post on behalf of either, and telegram accepts a ban of the
// linked channel, which stops the channel from posting in its own discussion group
func (a *admin) isOwnChatSender(senderChatID int64) bool {
	return senderChatID != 0 && (senderChatID == a.primChatID || senderChatID == a.linkedChannelID)
}

// deleteUserMessages deletes all recent messages from a user with rate limiting
func (a *admin) deleteUserMessages(userID int64) (deleted int, err error) {
	ctx := context.Background()
	msgIDs, err := a.locator.GetUserMessageIDs(ctx, userID, a.aggressiveCleanupLimit)
	if err != nil {
		return 0, fmt.Errorf("failed to get user messages: %w", err)
	}

	// rate limit: telegram allows 30 msg/sec, we use 35ms delay (~28.6 msg/sec) to stay safely below
	rateLimiter := time.NewTicker(35 * time.Millisecond)
	defer rateLimiter.Stop()

	const maxConsecutiveFailures = 5
	consecutiveFailures := 0
	failed := 0

	for _, msgID := range msgIDs {
		<-rateLimiter.C

		if consecutiveFailures >= maxConsecutiveFailures {
			return deleted, fmt.Errorf("stopped after %d consecutive failures (deleted %d, failed %d)",
				maxConsecutiveFailures, deleted, failed)
		}

		_, err := a.tbAPI.Request(tbapi.DeleteMessageConfig{
			MessageID: msgID,
			ChatID:    a.primChatID,
		})
		if err == nil {
			deleted++
			consecutiveFailures = 0 // reset on success
		} else {
			failed++
			consecutiveFailures++
			// continue on error - message might already be deleted
		}
	}

	if failed > 0 {
		log.Printf("[INFO] aggressive cleanup completed: deleted %d messages, failed %d", deleted, failed)
	}
	return deleted, nil
}

// actionOutcome checks the mode before the ban error: dry and training make banUserOrChannel return nil
// without calling Telegram, so a nil error there means the ban was skipped
func (a *admin) actionOutcome(delErr, banErr error, banSkipped bool) string {
	del := "message deleted"
	switch {
	case a.dry:
		del = "message would have been deleted"
	case delErr != nil:
		del = "message not deleted"
	}
	ban := "user banned"
	switch {
	case banSkipped:
		ban = "ban skipped for the group or its linked channel"
	case a.dry || a.trainingMode:
		ban = "user would have been banned"
	case banErr != nil:
		ban = "user not banned"
	}
	return del + ", " + ban
}

func (a *admin) modeTag() string {
	switch {
	case a.dry:
		return "[dry run] "
	case a.trainingMode:
		return "[training] "
	}
	return ""
}

// directReport handles messages replayed with "/spam" or "spam", or "/ban" or "ban" by admin
func (a *admin) directReport(update tbapi.Update, updateSamples bool) error {
	logFrom := update.Message.ReplyToMessage.From.UserName
	logID := update.Message.ReplyToMessage.From.ID
	if sc := update.Message.ReplyToMessage.SenderChat; sc != nil && sc.ID != 0 {
		logFrom = a.channelDisplayName(sc)
		logID = sc.ID
	}
	log.Printf("[DEBUG] direct ban by admin %q: msg id: %d, from: %q (%d)",
		update.Message.From.UserName, update.Message.ReplyToMessage.MessageID, logFrom, logID)

	origMsg := update.Message.ReplyToMessage

	// this is a replayed message, it is an example of missed spam
	// we need to update spam filter with this message
	authoredTxt := origMsg.Text
	if authoredTxt == "" { // if no text, try to get it from the transformed message
		m := transform(origMsg)
		authoredTxt = m.Text
	}
	quoteTxt := ""
	if origMsg.Quote != nil && origMsg.Quote.Text != "" {
		quoteTxt = origMsg.Quote.Text
	}
	// msgTxt is the full text (authored + quote) used for logging and spam-sample updates;
	// the diagnostic OnMessage below gets authored and quote separately so its checks match
	// the live path (the prohibited-language hard block scores authored text only)
	msgTxt := authoredTxt
	if quoteTxt != "" {
		msgTxt = authoredTxt + "\n" + quoteTxt
	}
	log.Printf("[DEBUG] reported spam message from superuser %q (%d): %q",
		update.Message.From.UserName, update.Message.From.ID, msgTxt)

	// check if the reply message will ban a super-user and ignore it
	if a.superUsers.IsSuper(origMsg.From.UserName, origMsg.From.ID) {
		return fmt.Errorf("banned message is from super-user %s (%d), ignored", origMsg.From.UserName, origMsg.From.ID)
	}

	errs := new(multierror.Error)

	// detect channel message and set channel ID early, needed for approval removal and diagnostics.
	// skip when SenderChat.ID equals the group's own chat ID (anonymous admin post)
	var channelID int64
	if origMsg.SenderChat != nil && origMsg.SenderChat.ID != 0 && origMsg.SenderChat.ID != a.primChatID {
		channelID = origMsg.SenderChat.ID
	}

	// remove user or channel from the approved list and from storage.
	// use channel ID for channel posts since approval is tracked per-channel, not per Channel_Bot
	removeID := origMsg.From.ID
	if channelID != 0 {
		removeID = channelID
	}
	if err := a.bot.RemoveApprovedUser(removeID); err != nil {
		// error here is not critical, user may not be in the approved list if we run in paranoid mode or
		// if not reached the threshold for approval yet
		log.Printf("[DEBUG] can't remove user %d from approved list: %v", removeID, err)
	}

	// make a message with spam info and send to admin chat
	spamInfo := []string{}
	// check only, don't update the storage with the new approved user as all we care here is to get checks results.
	// pass SenderChat for channel posts so diagnostics match runtime spam checks
	diagMsg := bot.Message{Text: authoredTxt, Quote: quoteTxt, From: bot.User{ID: origMsg.From.ID}}
	if origMsg.SenderChat != nil && origMsg.SenderChat.ID != 0 {
		diagMsg.SenderChat = bot.SenderChat{ID: origMsg.SenderChat.ID, UserName: origMsg.SenderChat.UserName}
	}
	resp := a.bot.OnMessage(diagMsg, true)
	for _, check := range resp.CheckResults {
		spamInfo = append(spamInfo, "- "+check.String())
	}
	displayName := origMsg.From.UserName
	displayID := origMsg.From.ID
	if channelID != 0 {
		displayName = a.channelDisplayName(origMsg.SenderChat)
		displayID = channelID
	}
	// posts by anonymous admins and by the linked channel are deleted but never banned
	ownChatSender := origMsg.SenderChat != nil && a.isOwnChatSender(origMsg.SenderChat.ID)
	outcome := fmt.Sprintf("the user banned by %q and message deleted", update.Message.From.UserName)
	if ownChatSender {
		outcome = fmt.Sprintf("message deleted by %q, ban skipped for the group or its linked channel",
			update.Message.From.UserName)
	}
	e := &entityText{}
	e.bold(fmt.Sprintf("original detection results for %s (%d)", displayName, displayID))
	e.plain("\n\n")
	e.untrusted(msgTxt, a.noLinks)
	e.plain("\n\n")
	if len(spamInfo) == 0 {
		e.bold("can't get spam info")
	}
	e.untrusted(strings.Join(spamInfo, "\n"), a.noLinks)
	e.plain("\n\n\n")
	notify := func(outcome string) {
		e.bold(outcome)
		newMsg := tbapi.NewMessage(a.adminChatID, e.text())
		newMsg.Entities = e.entities()
		if _, err := sendEntities(newMsg, a.tbAPI); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to send spam detection results to admin chat: %w", err))
		}
	}

	if a.dry {
		notify(a.modeTag() + fmt.Sprintf("requested by %q: %s", update.Message.From.UserName,
			a.actionOutcome(nil, nil, ownChatSender)))
		if err := errs.ErrorOrNil(); err != nil {
			return fmt.Errorf("dry run errors: %w", err)
		}
		return nil
	}

	if updateSamples && msgTxt != "" {
		if err := a.bot.UpdateSpam(msgTxt); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to update spam samples: %w", err))
		}
	}

	// delete original message
	_, delErr := a.tbAPI.Request(tbapi.DeleteMessageConfig{
		MessageID: origMsg.MessageID,
		ChatID:    a.primChatID})
	if delErr != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to delete message %d: %w", origMsg.MessageID, delErr))
	} else {
		log.Printf("[INFO] spam message %d deleted", origMsg.MessageID)
	}

	// delete reply message
	_, err := a.tbAPI.Request(tbapi.DeleteMessageConfig{
		MessageID: update.Message.MessageID,
		ChatID:    a.primChatID})
	if err != nil {
		errs = multierror.Append(errs, fmt.Errorf("failed to delete message %d: %w", update.Message.MessageID, err))
	} else {
		log.Printf("[INFO] admin spam reprot message %d deleted", update.Message.MessageID)
	}

	_, username := a.getForwardUsernameAndID(update)
	if username == "" && channelID != 0 && origMsg.SenderChat != nil {
		username = a.channelDisplayName(origMsg.SenderChat)
	}

	// skip ban and cleanup for anonymous admin posts and linked channel posts - banning the shared system
	// bot user (GroupAnonymousBot) would affect all anonymous admin messages in the group, and banning
	// the linked channel would stop it from posting in its own discussion group
	var banErr error
	if ownChatSender {
		log.Printf("[WARN] skipping ban, sender chat %d is the group or its linked channel", origMsg.SenderChat.ID)
	} else {
		// ban user or channel
		banReq := banRequest{duration: bot.PermanentBanDuration, userID: origMsg.From.ID, channelID: channelID,
			chatID: a.primChatID, tbAPI: a.tbAPI, dry: a.dry, training: a.trainingMode, userName: username}

		if banErr = banUserOrChannel(banReq); banErr != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to ban user %d: %w", origMsg.From.ID, banErr))
		}
	}

	if delErr != nil || banErr != nil || a.trainingMode {
		outcome = a.modeTag() + fmt.Sprintf("requested by %q: %s", update.Message.From.UserName,
			a.actionOutcome(delErr, banErr, ownChatSender))
	}
	notify(outcome)

	// aggressive cleanup - delete all messages from the spammer (non-blocking)
	// use channel ID for lookup when the message was sent on behalf of a channel;
	// skip for anonymous admin posts and linked channel posts, same as the ban above
	cleanupUserID := origMsg.From.ID
	if channelID != 0 {
		cleanupUserID = channelID
	}
	if a.aggressiveCleanup && !a.dry && !ownChatSender {
		go func() {
			deleted, err := a.deleteUserMessages(cleanupUserID)
			if err != nil {
				log.Printf("[WARN] aggressive cleanup failed: %v", err)
				return
			}
			if deleted > 0 {
				cleanupName := origMsg.From.UserName
				if origMsg.SenderChat != nil && origMsg.SenderChat.UserName != "" {
					cleanupName = origMsg.SenderChat.UserName
				}
				log.Printf("[INFO] aggressive cleanup: deleted %d messages from %d", deleted, cleanupUserID)
				notifyMsg := fmt.Sprintf("_deleted %d messages from spammer %q (%d)_",
					deleted, escapeMarkDownV1Text(cleanupName), cleanupUserID)
				if err := send(tbapi.NewMessage(a.adminChatID, notifyMsg), a.tbAPI); err != nil {
					log.Printf("[WARN] failed to send deletion notification: %v", err)
				}
			}
		}()
	}

	if err := errs.ErrorOrNil(); err != nil {
		return fmt.Errorf("spam notification failed: %w", err)
	}
	return nil
}

// InlineCallbackHandler handles a callback from Telegram, which is a response to a message with inline keyboard.
// The callback contains user info, which is used to unban the user.
func (a *admin) InlineCallbackHandler(query *tbapi.CallbackQuery) error {
	callbackData := query.Data
	chatID := query.Message.Chat.ID // this is ID of admin chat
	if chatID != a.adminChatID {    // ignore callbacks from other chats, only admin chat is allowed
		return nil
	}

	// if callback msgsData starts with "?", we should show a confirmation message
	if strings.HasPrefix(callbackData, confirmationPrefix) {
		if err := a.callbackAskBanConfirmation(query); err != nil {
			return fmt.Errorf("failed to make ban confirmation dialog: %w", err)
		}
		log.Printf("[DEBUG] unban confirmation request sent, chatID: %d, userID: %s, orig: %q",
			chatID, callbackData[1:], query.Message.Text)
		return nil
	}

	// if callback msgsData starts with "+", we should not unban the user, but rather clear the keyboard and add to spam samples
	if strings.HasPrefix(callbackData, banPrefix) {
		if err := a.callbackBanConfirmed(query); err != nil {
			return fmt.Errorf("failed confirmation ban: %w", err)
		}
		log.Printf("[DEBUG] ban confirmed, chatID: %d, userID: %s, orig: %q", chatID, callbackData, query.Message.Text)
		return nil
	}

	// if callback msgsData starts with "!", we should show a spam info details
	if strings.HasPrefix(callbackData, infoPrefix) {
		if err := a.callbackShowInfo(query); err != nil {
			return fmt.Errorf("failed to show spam info: %w", err)
		}
		log.Printf("[DEBUG] spam info sent, chatID: %d, userID: %s, orig: %q", chatID, callbackData, query.Message.Text)
		return nil
	}

	// no prefix, callback msgsData here is userID, we should unban the user
	log.Printf("[DEBUG] unban action activated, chatID: %d, userID: %s, orig: %q", chatID, callbackData, query.Message.Text)
	if err := a.callbackUnbanConfirmed(query); err != nil {
		return fmt.Errorf("failed to unban user: %w", err)
	}
	log.Printf("[INFO] user unbanned, chatID: %d, userID: %s, orig: %q", chatID, callbackData, query.Message.Text)

	return nil
}

// callbackAskBanConfirmation sends a confirmation message to admin chat with two buttons: "unban" and "keep it banned"
// callback data: ?userID:msgID
func (a *admin) callbackAskBanConfirmation(query *tbapi.CallbackQuery) error {
	callbackData := query.Data

	keepBanned := "Keep it banned"
	if a.trainingMode {
		keepBanned = "Confirm ban"
	}

	// replace button with confirmation/rejection buttons
	confirmationKeyboard := tbapi.NewInlineKeyboardMarkup(
		tbapi.NewInlineKeyboardRow(
			tbapi.NewInlineKeyboardButtonData("Unban for real", callbackData[1:]),     // remove "?" prefix
			tbapi.NewInlineKeyboardButtonData(keepBanned, banPrefix+callbackData[1:]), // set "+" prefix
		),
	)
	editMsg := tbapi.NewEditMessageReplyMarkup(query.Message.Chat.ID, query.Message.MessageID, confirmationKeyboard)
	if err := send(editMsg, a.tbAPI); err != nil {
		return fmt.Errorf("failed to make confiramtion, chatID:%d, msgID:%d, %w", query.Message.Chat.ID, query.Message.MessageID, err)
	}
	return nil
}

// callbackBanConfirmed handles the callback when user kept banned
// it clears the keyboard and updates the message text with confirmation of ban kept in place.
// it also updates spam samples with the original message
// callback data: +userID:msgID
func (a *admin) callbackBanConfirmed(query *tbapi.CallbackQuery) error {
	// clear keyboard and update message text with confirmation
	e := entityTextFrom(query.Message.Text, query.Message.Entities)
	e.plain("\n\n")
	e.italic(fmt.Sprintf("ban confirmed by %s in %v", query.From.UserName, sinceQuery(query)))
	editMsg := tbapi.NewEditMessageText(query.Message.Chat.ID, query.Message.MessageID, e.text())
	editMsg.Entities = e.entities()
	editMsg.ReplyMarkup = &tbapi.InlineKeyboardMarkup{InlineKeyboard: [][]tbapi.InlineKeyboardButton{}}
	if _, err := sendEntities(editMsg, a.tbAPI); err != nil {
		return fmt.Errorf("failed to clear confirmation, chatID:%d, msgID:%d, %w", query.Message.Chat.ID, query.Message.MessageID, err)
	}

	if cleanMsg, err := a.getCleanMessage(query.Message.Text); err == nil && cleanMsg != "" {
		if err = a.bot.UpdateSpam(cleanMsg); err != nil { // update spam samples
			return fmt.Errorf("failed to update spam: %w", err)
		}
	} else {
		// we don't want to fail on this error, as lack of a clean message should not prevent deleteAndBan
		// for soft and training modes, we just don't need to update spam samples with empty messages.
		log.Printf("[DEBUG] failed to get clean message: %v", err)
	}

	userID, msgID, parseErr := parseCallbackData(query.Data)
	if parseErr != nil {
		return fmt.Errorf("failed to parse callback's userID %q: %w", query.Data, parseErr)
	}

	if a.trainingMode {
		// in training mode, the user is not banned automatically, here we do the real ban & delete the message
		if err := a.deleteAndBan(userID, msgID); err != nil {
			return fmt.Errorf("failed to ban user %d: %w", userID, err)
		}
	}

	// for soft ban we need to ban user for real on confirmation
	if a.softBan && !a.trainingMode {
		userName, err := a.extractUsername(query.Message.Text) // try to extract username from the message
		if err != nil {
			log.Printf("[DEBUG] failed to extract username from %q: %v", query.Message.Text, err)
			userName = ""
		}
		banReq := banRequest{duration: bot.PermanentBanDuration, userID: userID, channelID: channelIDFromCallback(userID),
			chatID: a.primChatID, tbAPI: a.tbAPI, dry: a.dry, training: a.trainingMode, userName: userName, restrict: false}
		if err := banUserOrChannel(banReq); err != nil {
			return fmt.Errorf("failed to ban user %d: %w", userID, err)
		}
	}

	return nil
}

// callbackUnbanConfirmed handles the callback when user unbanned.
// it clears the keyboard and updates the message text with confirmation of unban.
// also it unbans the user, adds it to the approved list, updates ham samples with the original message,
// and if configured, it sends the unban message to the concerned user in the moderated chat
// callback data: userID:msgID
func (a *admin) callbackUnbanConfirmed(query *tbapi.CallbackQuery) error {
	callbackData := query.Data
	chatID := query.Message.Chat.ID // this is ID of admin chat
	log.Printf("[DEBUG] unban action activated, chatID: %d, userID: %s", chatID, callbackData)
	// callback msgsData here is userID, we should unban the user
	callbackResponse := tbapi.NewCallback(query.ID, "accepted")
	if _, err := a.tbAPI.Request(callbackResponse); err != nil {
		return fmt.Errorf("failed to send callback response: %w", err)
	}

	userID, _, err := parseCallbackData(callbackData)
	if err != nil {
		return fmt.Errorf("failed to parse callback msgsData %q: %w", callbackData, err)
	}

	// get the original spam message to update ham samples
	if cleanMsg, cleanErr := a.getCleanMessage(query.Message.Text); cleanErr == nil && cleanMsg != "" {
		// update ham samples if we have a clean message
		if upErr := a.bot.UpdateHam(cleanMsg); upErr != nil {
			return fmt.Errorf("failed to update ham: %w", upErr)
		}
	} else {
		// we don't want to fail on this error, as lack of a clean message should not prevent unban action
		log.Printf("[DEBUG] failed to get clean message: %v", cleanErr)
	}

	// unban user or channel if not in training mode (in training mode, the ban is not applied automatically)
	if !a.trainingMode {
		if userID < 0 {
			// negative ID indicates a channel - use channel-specific unban
			if uerr := a.unbanChannel(userID); uerr != nil {
				return uerr
			}
		} else {
			if uerr := a.unban(userID); uerr != nil {
				return uerr
			}
		}
	}

	// add user to the approved list
	name, err := a.extractUsername(query.Message.Text) // try to extract username from the message
	if err != nil {
		log.Printf("[DEBUG] failed to extract username from %q: %v", query.Message.Text, err)
		name = ""
	}
	if err := a.bot.AddApprovedUser(userID, name); err != nil {
		return fmt.Errorf("failed to add user %d to approved list: %w", userID, err)
	}

	// create the original forwarded message with new indication of "unbanned" and an empty keyboard
	e := entityTextFrom(query.Message.Text, query.Message.Entities)
	e.plain("\n\n")
	e.italic(fmt.Sprintf("unbanned by %s in %v", query.From.UserName, sinceQuery(query)))

	// add spam info to the message
	if !strings.Contains(query.Message.Text, "spam detection results") && userID != 0 {
		var checks []string
		if info, found := a.locator.Spam(context.TODO(), userID); found {
			for _, check := range info.Checks {
				checks = append(checks, "- "+check.String())
			}
		}
		if len(checks) > 0 {
			e.plain("\n\n")
			e.bold("original detection results")
			e.plain("\n\n")
			e.untrusted(strings.Join(checks, "\n"), a.noLinks)
		}
	}

	editMsg := tbapi.NewEditMessageText(chatID, query.Message.MessageID, e.text())
	editMsg.Entities = e.entities()
	editMsg.ReplyMarkup = &tbapi.InlineKeyboardMarkup{InlineKeyboard: [][]tbapi.InlineKeyboardButton{}}
	if _, err := sendEntities(editMsg, a.tbAPI); err != nil {
		return fmt.Errorf("failed to edit message, chatID:%d, msgID:%d, %w", chatID, query.Message.MessageID, err)
	}

	if !a.trainingMode && !a.dry && a.unbanMsg != "" && userID > 0 {
		unbanName := a.usernameLabel
		if name != "" {
			unbanName = name
		} else if unbanName == "" {
			unbanName = "User"
		}

		e := &entityText{}
		e.link(unbanName, fmt.Sprintf("tg://user?id=%d", userID))
		e.plain("\n" + a.unbanMsg)

		newMsg := tbapi.NewMessage(a.primChatID, e.text())
		newMsg.Entities = e.entities()

		if _, err := sendEntities(newMsg, a.tbAPI); err != nil {
			log.Printf("[WARN] failed to send unban message: %v", err)
		}
	}

	return nil
}

func (a *admin) unban(userID int64) error {
	if a.softBan { // soft ban, just drop restrictions
		_, err := a.tbAPI.Request(tbapi.RestrictChatMemberConfig{
			UserID: userID, ChatID: a.primChatID,
			Permissions: &tbapi.ChatPermissions{
				CanSendMessages:       true,
				CanSendAudios:         true,
				CanSendDocuments:      true,
				CanSendPhotos:         true,
				CanSendVideos:         true,
				CanSendVideoNotes:     true,
				CanSendVoiceNotes:     true,
				CanSendPolls:          true,
				CanReactToMessages:    true,
				CanSendOtherMessages:  true,
				CanAddWebPagePreviews: true,
				CanEditTag:            true,
				CanChangeInfo:         true,
				CanInviteUsers:        true,
				CanPinMessages:        true,
				CanManageTopics:       true,
			},
		})
		if err != nil {
			return fmt.Errorf("failed to drop restrictions for user %d: %w", userID, err)
		}
		return nil
	}

	// hard ban, unban the user for real
	cfg := tbapi.UnbanChatMemberConfig{
		UserID: userID, ChatID: a.primChatID,
		OnlyIfBanned: true,
	}
	_, err := a.tbAPI.Request(cfg)
	// onlyIfBanned seems to prevent user from being removed from the chat according to this confusing doc:
	// https://core.telegram.org/bots/api#unbanchatmember
	if err != nil {
		return fmt.Errorf("failed to unban user %d: %w", userID, err)
	}
	return nil
}

// unbanChannel unbans a previously banned channel (sender chat) from the group
func (a *admin) unbanChannel(channelID int64) error {
	_, err := a.tbAPI.Request(tbapi.UnbanChatSenderChatConfig{
		ChatID:       a.primChatID,
		SenderChatID: channelID,
	})
	if err != nil {
		return fmt.Errorf("failed to unban channel %d: %w", channelID, err)
	}
	return nil
}

// callbackShowInfo handles the callback when user asks for spam detection details for the ban.
// callback data: !userID:msgID
func (a *admin) callbackShowInfo(query *tbapi.CallbackQuery) error {
	// parseCallbackData returns userID 0 on error, which falls through to "can't get spam info"
	userID, _, _ := parseCallbackData(query.Data)
	var checks []string
	if userID != 0 {
		if info, found := a.locator.Spam(context.TODO(), userID); found {
			for _, check := range info.Checks {
				checks = append(checks, "- "+check.String())
			}
		}
	}

	e := entityTextFrom(query.Message.Text, query.Message.Entities)
	e.plain("\n\n")
	e.bold("spam detection results")
	e.plain("\n")
	if len(checks) > 0 {
		e.untrusted(strings.Join(checks, "\n"), a.noLinks)
	} else {
		e.bold("can't get spam info")
	}
	confirmationKeyboard := [][]tbapi.InlineKeyboardButton{}
	if query.Message.ReplyMarkup != nil && len(query.Message.ReplyMarkup.InlineKeyboard) > 0 {
		confirmationKeyboard = query.Message.ReplyMarkup.InlineKeyboard
		confirmationKeyboard[0] = confirmationKeyboard[0][:1] // remove second button (info)
	}
	editMsg := tbapi.NewEditMessageText(query.Message.Chat.ID, query.Message.MessageID, e.text())
	editMsg.Entities = e.entities()
	editMsg.ReplyMarkup = &tbapi.InlineKeyboardMarkup{InlineKeyboard: confirmationKeyboard}
	if _, err := sendEntities(editMsg, a.tbAPI); err != nil {
		return fmt.Errorf("failed to send spam info, chatID:%d, msgID:%d, %w", query.Message.Chat.ID, query.Message.MessageID, err)
	}
	return nil
}

// deleteAndBan bans the user and deletes the message; deletion is skipped when msgID is 0
// (reaction and join bans have no underlying message).
func (a *admin) deleteAndBan(userID int64, msgID int) error {
	errs := new(multierror.Error)
	userName := a.locator.UserNameByID(context.TODO(), userID)
	banReq := banRequest{
		duration:  bot.PermanentBanDuration,
		userID:    userID,
		channelID: channelIDFromCallback(userID),
		chatID:    a.primChatID,
		tbAPI:     a.tbAPI,
		dry:       a.dry,
		training:  false, // reset training flag, ban for real
		userName:  userName,
	}

	// check if user is super and don't ban if so
	msgFromSuper := a.superUsers.IsSuper(userName, userID)
	if !msgFromSuper {
		if err := banUserOrChannel(banReq); err != nil {
			errs = multierror.Append(errs, fmt.Errorf("failed to ban user %d: %w", userID, err))
		}
	}

	// reaction and join bans have no underlying message (msgID 0), so there is nothing to delete.
	// we allow deleting messages from supers. This can be useful if super is training the bot by adding spam messages
	if msgID != 0 {
		_, err := a.tbAPI.Request(tbapi.DeleteMessageConfig{
			MessageID: msgID,
			ChatID:    a.primChatID})
		if err != nil {
			return fmt.Errorf("failed to delete message %d: %w", msgID, err)
		}
	}

	// any errors happened above will be returned
	if errs.ErrorOrNil() != nil {
		errMsgs := []string{}
		for _, err := range errs.Errors {
			errStr := err.Error()
			errMsgs = append(errMsgs, errStr)
		}
		return errors.New(strings.Join(errMsgs, "\n")) // reformat to be md friendly
	}

	deletedPart := ""
	if msgID != 0 {
		deletedPart = fmt.Sprintf("message %d deleted, ", msgID)
	}
	if msgFromSuper {
		log.Printf("[INFO] %suser %q (%d) is super, not banned", deletedPart, userName, userID)
	} else {
		log.Printf("[INFO] %suser %q (%d) banned", deletedPart, userName, userID)
	}
	return nil
}

// getCleanMessage returns the original message without spam info and buttons
// the messages in admin chat look like this:
//
//	permanently banned {6762723796 VladimirSokolov24 Владимир Соколов}
//
//	the original message is here
//	another line of the original message
//
// spam detection results
func (a *admin) getCleanMessage(msg string) (string, error) {
	// the original message is from the second line, remove newlines and spaces
	msgLines := strings.Split(msg, "\n")
	if len(msgLines) < 2 {
		return "", fmt.Errorf("unexpected message from callback msgsData: %q", msg)
	}

	spamInfoLine := len(msgLines)
	for i, line := range msgLines {
		if strings.HasPrefix(line, "spam detection results") || strings.HasPrefix(line, "**spam detection results**") {
			spamInfoLine = i
			break
		}
	}

	// ensure we have at least one line of content
	if spamInfoLine <= 2 {
		return "", fmt.Errorf("no original message found in callback msgsData: %q", msg)
	}

	cleanMsg := strings.Join(msgLines[2:spamInfoLine], "\n")
	return strings.TrimSpace(cleanMsg), nil
}

func (a *admin) sendWithUnbanMarkup(e *entityText, user bot.User, msgID int) error {
	text := e.text()
	log.Printf("[DEBUG] ban report: user %+v, msgID:%d, text: %q", user, msgID, strings.ReplaceAll(text, "\n", "\\n"))
	tbMsg := tbapi.NewMessage(a.adminChatID, text)
	tbMsg.Entities = e.entities()
	tbMsg.ReplyMarkup = tbapi.NewInlineKeyboardMarkup(
		tbapi.NewInlineKeyboardRow(
			// ?userID to request confirmation
			tbapi.NewInlineKeyboardButtonData("⛔︎ change ban", fmt.Sprintf("%s%d:%d", confirmationPrefix, user.ID, msgID)),
			// !userID to request info
			tbapi.NewInlineKeyboardButtonData("️⚑ info", fmt.Sprintf("%s%d:%d", infoPrefix, user.ID, msgID)),
		),
	)

	if _, err := sendEntities(tbMsg, a.tbAPI); err != nil {
		return fmt.Errorf("can't send message to telegram %q: %w", text, err)
	}
	return nil
}

// extractUsername tries to extract the username from a ban message.
// only the first line of the message is parsed
// supports tg://user markdown links, t.me channel links, plain channel name+ID, and plain {id name...} format.
func (a *admin) extractUsername(text string) (string, error) {
	usernameLine, _, _ := strings.Cut(text, "\n")

	// regex for markdown format: [username](tg://user?id=123456)
	markdownRegex := regexp.MustCompile(`\[(.*?)\]\(tg://user\?id=\d+\)`)
	if matches := markdownRegex.FindStringSubmatch(usernameLine); len(matches) > 1 {
		return matches[1], nil
	}

	// regex for t.me channel link format: [channelname](https://t.me/channelname)
	tmeRegex := regexp.MustCompile(`\[(.*?)\]\(https://t\.me/\S+\)`)
	if matches := tmeRegex.FindStringSubmatch(usernameLine); len(matches) > 1 {
		return matches[1], nil
	}

	// regex for plain format: permanently banned channelname (-100999888), also the rendered
	// "restricted @user (123)" line of a soft-ban notification.
	// uses (.+?) to handle multi-word channel titles like "Spam News Channel"
	plainChannelRegex := regexp.MustCompile(`(?:permanently banned|restricted) (.+?) \(-?\d+\)`)
	if matches := plainChannelRegex.FindStringSubmatch(usernameLine); len(matches) > 1 {
		return matches[1], nil
	}

	// regex for plain format: {200312168 umputun Umputun U}
	plainRegex := regexp.MustCompile(`\{\d+ (\S+) .+?\}`)
	if matches := plainRegex.FindStringSubmatch(usernameLine); len(matches) > 1 {
		return matches[1], nil
	}

	return "", errors.New("username not found")
}
