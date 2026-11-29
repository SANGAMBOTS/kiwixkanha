/*
 * ● KanhaMusic
 * ○ A high-performance engine for streaming music in Telegram voicechats.
 *
 * Copyright (C) 2026 Kanha
 *
 * This program is free software: you can redistribute it and/or modify it under the
 * terms of the GNU General Public License as published by the Free Software Foundation,
 * either version 3 of the License, or (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful, but WITHOUT ANY
 * WARRANTY; without even the implied warranty of MERCHANTABILITY or FITNESS FOR A
 * PARTICULAR PURPOSE. See the GNU General Public License for more details.
 *
 * Repository: https://github.com/Oyekanhaa/KanhaMusic
 */

// Package core — safe_send.go
//
// Central safe-send wrapper that suppresses "Not enough rights" and related
// TDLib permission errors from Telegram group chats.
//
// # Why this exists
//
// When @Kiwii_musicBot is added to a group that restricts bots from posting
// text messages (admins-only mode, channel-linked discussion groups, forum
// topics without the right permissions, etc.) every reply attempt logs:
//
//	Bot ERROR: TDLib error 400: Not enough rights to send text messages to the chat
//
// Because the bot receives commands and tries to reply, this fills logs with
// noise.  This wrapper catches those errors, records a single warning, and
// caches the chat in a "muted" set for a configurable TTL.  After the TTL the
// next send is retried — if the admins fixed the permissions the bot resumes
// normally; if not it is silently suppressed again.
//
// # What is NOT suppressed
//
//   - Sends to config.LoggerID (the owner's log group) — those should always
//     surface so the owner can see startup messages and panics.
//   - Sends to private chats (chat_id > 0) — DMs don't have "not enough
//     rights" semantics, so we let those fail normally.
//   - Any error that is NOT a known permission error — bubbled up as usual.
//
// # Configuration (via environment variables / .env)
//
//	SAFE_SEND_MUTE_TTL      Duration string, e.g. "10m", "1h"  (default "10m")
//	SAFE_SEND_MAX_FAILURES  Integer ≥ 1; after this many consecutive permission
//	                        errors auto-leave is triggered if enabled (default 5)
//	SAFE_SEND_AUTO_LEAVE    "true"/"false"; auto-leave chats that keep refusing
//	                        sends (default "false" — opt-in only)
package core

import (
	"strings"
	"sync"
	"time"

	"KanhaMusic/config"
	"KanhaMusic/kanha/logger"

	td "github.com/Kanha/Meow"
)

// ---------------------------------------------------------------------------
// Package-level state (all access is guarded by mu).
// ---------------------------------------------------------------------------

var (
	safeSendMu sync.Mutex

	// mutedChats maps chatID → time when the mute expires.
	mutedChats = make(map[int64]time.Time)

	// failureCounts tracks consecutive permission failures per chat.
	failureCounts = make(map[int64]int)
)

// safeSendLog is the named logger for this module.
var safeSendLog = logger.GetLogger("safe_send")

// ---------------------------------------------------------------------------
// Config (read once at startup; values come from config package env vars).
// ---------------------------------------------------------------------------

// MuteTTL is how long a chat stays silenced after a permission error.
// Set via SAFE_SEND_MUTE_TTL (default 10 min).
var MuteTTL = config.SafeSendMuteTTL

// MaxFailures is the consecutive-failure threshold that triggers auto-leave
// when SafeSendAutoLeave is true.  Set via SAFE_SEND_MAX_FAILURES (default 5).
// 0 disables the counter entirely.
var MaxFailures = config.SafeSendMaxFailures

// AutoLeave controls whether the bot leaves chats that repeatedly deny sends.
// Set via SAFE_SEND_AUTO_LEAVE (default false).
var AutoLeave = config.SafeSendAutoLeave

// ---------------------------------------------------------------------------
// Error classification
// ---------------------------------------------------------------------------

// isSendPermissionError returns true when err is a TDLib error indicating the
// bot lacks permission to post in a chat.  We match by error code and a
// substring of the error message so we don't catch unrelated 400/403 errors.
func isSendPermissionError(err error) bool {
	if err == nil {
		return false
	}

	tdErr, ok := err.(td.Error)
	if !ok {
		// Try pointer receiver too.
		pErr, pOk := err.(*td.Error)
		if !pOk {
			return false
		}
		tdErr = *pErr
	}

	msg := strings.ToLower(tdErr.Message)

	switch tdErr.Code {
	case 400:
		return strings.Contains(msg, "not enough rights") ||
			strings.Contains(msg, "chat_write_forbidden") ||
			strings.Contains(msg, "user_banned_in_channel") ||
			strings.Contains(msg, "chat not found") ||
			strings.Contains(msg, "user not found") ||
			strings.Contains(msg, "bot was kicked") ||
			strings.Contains(msg, "have no rights to send a message")
	case 403:
		// 403 always means the bot was kicked or blocked.
		return true
	default:
		return false
	}
}

// isGroupChat returns true for group/supergroup/channel chat IDs.
// Private chats (positive IDs) are excluded from muting.
func isGroupChat(chatID int64) bool {
	return chatID < 0
}

// isProtectedChat returns true for chats whose sends must never be silenced
// (the logger chat and the owner's private chat).
func isProtectedChat(chatID int64) bool {
	return chatID == config.LoggerID || chatID == config.OwnerID
}

// ---------------------------------------------------------------------------
// Muted-chat cache
// ---------------------------------------------------------------------------

// muteChat adds chatID to the muted set for MuteTTL.
func muteChat(chatID int64) {
	safeSendMu.Lock()
	mutedChats[chatID] = time.Now().Add(MuteTTL)
	safeSendMu.Unlock()
}

// unmuteChat removes chatID from the muted set (used in tests).
func unmuteChat(chatID int64) {
	safeSendMu.Lock()
	delete(mutedChats, chatID)
	delete(failureCounts, chatID)
	safeSendMu.Unlock()
}

// isMuted returns true when chatID is in the muted set and the TTL has not
// yet expired.  Expired entries are cleaned up lazily on access.
func isMuted(chatID int64) bool {
	safeSendMu.Lock()
	defer safeSendMu.Unlock()

	exp, ok := mutedChats[chatID]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		// TTL expired — remove so the next attempt goes through.
		delete(mutedChats, chatID)
		delete(failureCounts, chatID)
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// Failure counter & auto-leave
// ---------------------------------------------------------------------------

// recordFailure increments the consecutive failure count for chatID.
// If the count reaches MaxFailures AND AutoLeave is enabled, the bot leaves
// the chat immediately.
func recordFailure(c *td.Client, chatID int64) {
	if MaxFailures <= 0 {
		return
	}

	safeSendMu.Lock()
	failureCounts[chatID]++
	count := failureCounts[chatID]
	safeSendMu.Unlock()

	if AutoLeave && count >= MaxFailures {
		safeSendLog.Warnf(
			"chat %d exceeded %d consecutive send failures — leaving chat (SAFE_SEND_AUTO_LEAVE=true)",
			chatID, MaxFailures,
		)
		go func() {
			if err := c.LeaveChat(chatID); err != nil {
				safeSendLog.Warnf("failed to leave chat %d: %v", chatID, err)
			}
		}()
	}
}

// resetFailures clears the failure counter on a successful send.
func resetFailures(chatID int64) {
	safeSendMu.Lock()
	delete(failureCounts, chatID)
	safeSendMu.Unlock()
}

// ---------------------------------------------------------------------------
// Core wrapper — handleSendError
// ---------------------------------------------------------------------------

// handleSendError is the shared error handler called by all Safe* functions.
// Returns (nil, nil) when the error was a permission error that should be
// swallowed, or (nil, err) for other errors.
func handleSendError(c *td.Client, chatID int64, err error) (*td.Message, error) {
	if !isSendPermissionError(err) {
		return nil, err
	}

	safeSendLog.Warnf(
		"[safe_send] suppressed permission error in chat %d: %v (muting for %s)",
		chatID, err, MuteTTL,
	)
	muteChat(chatID)
	recordFailure(c, chatID)
	return nil, nil //nolint:nilnil // intentional: permission error silenced
}

// ---------------------------------------------------------------------------
// Public Safe* send functions
// ---------------------------------------------------------------------------

// SafeSend sends a text message to chatID, suppressing permission errors for
// group chats.  It is safe to call from any goroutine.
//
// Rules:
//   - If chatID is in the muted set, the send is skipped and (nil, nil) is
//     returned — the caller should treat this as "sent OK, no message ref".
//   - On a permission error, the chat is muted and (nil, nil) is returned.
//   - On any other error, (nil, err) is returned as normal.
//   - Logger/owner chats and private chats bypass all muting logic.
func SafeSend(
	c *td.Client,
	chatID int64,
	text string,
	opts *td.SendTextMessageOpts,
) (*td.Message, error) {
	if c == nil {
		return nil, nil
	}

	// Never mute protected or private chats.
	if !isGroupChat(chatID) || isProtectedChat(chatID) {
		return c.SendTextMessage(chatID, text, opts)
	}

	if isMuted(chatID) {
		return nil, nil
	}

	msg, err := c.SendTextMessage(chatID, text, opts)
	if err != nil {
		return handleSendError(c, chatID, err)
	}

	resetFailures(chatID)
	return msg, nil
}

// SafeReply replies to msg in the same topic/thread, suppressing permission
// errors.  It automatically propagates msg.TopicId so forum-topic messages
// land in the right thread.
//
// opts may be nil; a zero-value opts is used in that case.
func SafeReply(
	c *td.Client,
	msg *td.Message,
	text string,
	opts *td.SendTextMessageOpts,
) (*td.Message, error) {
	if msg == nil {
		return nil, nil
	}

	if opts == nil {
		opts = &td.SendTextMessageOpts{}
	}

	// Propagate forum topic so the reply lands in the right thread.
	if opts.TopicId == nil && msg.TopicId != nil {
		opts.TopicId = msg.TopicId
	}

	// Set reply-to so the reply is threaded to the original command.
	if opts.ReplyToMessageID == 0 {
		opts.ReplyToMessageID = msg.Id
	}

	return SafeSend(c, msg.ChatId, text, opts)
}

// SafeSendRich sends a rich (entity-formatted) text message, suppressing
// permission errors for group chats.
func SafeSendRich(
	c *td.Client,
	chatID int64,
	rich *td.InputRichMessage,
	opts *td.SendTextMessageOpts,
) (*td.Message, error) {
	if c == nil {
		return nil, nil
	}

	if !isGroupChat(chatID) || isProtectedChat(chatID) {
		return c.SendRichMessage(chatID, rich, opts)
	}

	if isMuted(chatID) {
		return nil, nil
	}

	msg, err := c.SendRichMessage(chatID, rich, opts)
	if err != nil {
		return handleSendError(c, chatID, err)
	}

	resetFailures(chatID)
	return msg, nil
}

// SafeSendMessage sends an arbitrary InputMessageContent to chatID, suppressing
// permission errors.  Use this for photos, audio, documents, etc.
func SafeSendMessage(
	c *td.Client,
	chatID int64,
	content td.InputMessageContent,
	opts *td.SendMessageOpts,
) (*td.Message, error) {
	if c == nil {
		return nil, nil
	}

	if !isGroupChat(chatID) || isProtectedChat(chatID) {
		return c.SendMessage(chatID, content, opts)
	}

	if isMuted(chatID) {
		return nil, nil
	}

	msg, err := c.SendMessage(chatID, content, opts)
	if err != nil {
		return handleSendError(c, chatID, err)
	}

	resetFailures(chatID)
	return msg, nil
}

// ---------------------------------------------------------------------------
// Permission pre-check (optional, reduces send attempts in known-bad chats)
// ---------------------------------------------------------------------------

// CanBotSendMessages queries TDLib for the bot's own membership status in
// chatID and returns false when the bot is restricted or banned from posting.
//
// This is an optional pre-flight check; the main protection is in SafeSend.
// Use it in handlers that want to avoid a round-trip to Telegram entirely.
//
// Returns true when the status cannot be determined (fail-open).
func CanBotSendMessages(c *td.Client, chatID int64) bool {
	if c == nil || c.Me == nil {
		return true
	}

	member, err := c.GetChatMember(chatID, &td.MessageSenderUser{UserId: c.Me.Id})
	if err != nil {
		// Fail-open: we couldn't check, so let the send attempt proceed.
		return true
	}

	switch s := member.Status.(type) {
	case *td.ChatMemberStatusBanned:
		_ = s
		return false
	case *td.ChatMemberStatusLeft:
		return false
	case *td.ChatMemberStatusRestricted:
		return s.Permissions.CanSendBasicMessages
	default:
		return true
	}
}
