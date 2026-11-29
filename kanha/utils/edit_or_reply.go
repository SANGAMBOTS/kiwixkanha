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

package utils

import (
	"fmt"
	"runtime"

	td "github.com/Kanha/Meow"

	"KanhaMusic/kanha/logger"
)

// SafeSendFn is an optional hook set by kanha/core at startup.
// It allows EOR to route the fallback reply through the permission-error
// suppression layer without creating an import cycle (utils → core → utils).
//
// If nil, the raw m.ReplyText is used (original behaviour, no suppression).
var SafeSendFn func(c *td.Client, msg *td.Message, text string, opts *td.SendTextMessageOpts) (*td.Message, error)

func callerInfo(skip int) string {
	_, file, line, ok := runtime.Caller(skip)
	if !ok {
		return "unknown:0"
	}
	return fmt.Sprintf("%s:%d", file, line)
}

// EOR edits a message, falling back to delete + reply on edit failure.
// Permission errors (bot has no right to post) are swallowed silently via the
// safe_send wrapper so they don't appear as handler errors in the logs.
func EOR(
	c *td.Client,
	msg *td.Message,
	text string,
	opts *td.EditTextMessageOpts,
) (*td.Message, error) {
	if msg == nil {
		logger.Error("[EOR] nil msg at " + callerInfo(2))
		return nil, nil
	}

	m, err := msg.EditText(c, text, opts)
	if err != nil {
		_ = msg.Delete(c, true)
		replyOpts := &td.SendTextMessageOpts{}
		if opts != nil {
			replyOpts.ParseMode = opts.ParseMode
			replyOpts.ReplyMarkup = opts.ReplyMarkup
			replyOpts.DisableWebPagePreview = opts.DisableWebPagePreview
		}
		// Use SafeSendFn (injected by kanha/core at startup) so permission
		// errors are suppressed and muted-chat logic is applied.
		// Falls back to raw ReplyText if the hook is not set.
		if SafeSendFn != nil {
			m, err = SafeSendFn(c, msg, text, replyOpts)
		} else {
			m, err = msg.ReplyText(c, text, replyOpts)
		}
	}

	if err != nil {
		logger.Error(
			"[EOR] " + err.Error() + " | called from " + callerInfo(2),
		)
	}
	return m, err
}

// ToInt64s converts a slice of int32 message IDs to a slice of int64.
func ToInt64s(ids []int32) []int64 {
	out := make([]int64, len(ids))
	for i, id := range ids {
		out[i] = int64(id)
	}
	return out
}
