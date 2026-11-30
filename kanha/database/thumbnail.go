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

package database

import "strings"

const (
	ThumbModeKiwi = "kiwi"
	ThumbModeURL  = "url"
)

// GlobalThumbConfig returns the bot-wide thumbnail mode ("kiwi" or "url"), custom URL, and cached file_id.
func GlobalThumbConfig() (string, string, error) {
	s, err := getBotState()
	if err != nil {
		return ThumbModeKiwi, "", err
	}
	mode := strings.ToLower(strings.TrimSpace(s.ThumbMode))
	if mode != ThumbModeURL {
		mode = ThumbModeKiwi
	}
	return mode, strings.TrimSpace(s.ThumbURL), nil
}

// GlobalThumbMode returns the bot-wide thumbnail mode ("kiwi" or "url").
func GlobalThumbMode() (string, error) {
	mode, _, err := GlobalThumbConfig()
	return mode, err
}

// SetGlobalThumbMode sets the bot-wide thumbnail mode ("kiwi" or "url").
func SetGlobalThumbMode(mode string) error {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized != ThumbModeURL {
		normalized = ThumbModeKiwi
	}
	return modifyBotState(func(s *BotState) bool {
		if s.ThumbMode == normalized {
			return false
		}
		s.ThumbMode = normalized
		return true
	})
}

// GlobalThumbURL returns the globally configured custom thumbnail URL.
func GlobalThumbURL() (string, error) {
	_, u, err := GlobalThumbConfig()
	return u, err
}

// SetGlobalThumbURL sets the globally configured custom thumbnail URL.
func SetGlobalThumbURL(thumbURL string) error {
	trimmed := strings.TrimSpace(thumbURL)
	return modifyBotState(func(s *BotState) bool {
		if s.ThumbURL == trimmed {
			return false
		}
		s.ThumbURL = trimmed
		return true
	})
}

// GlobalThumbFileID returns the Telegram file_id cached for the custom thumbnail.
func GlobalThumbFileID() (string, error) {
	s, err := getBotState()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(s.ThumbFileID), nil
}

// SetGlobalThumbFileID stores the Telegram file_id for the custom thumbnail.
func SetGlobalThumbFileID(fileID string) error {
	trimmed := strings.TrimSpace(fileID)
	return modifyBotState(func(s *BotState) bool {
		if s.ThumbFileID == trimmed {
			return false
		}
		s.ThumbFileID = trimmed
		return true
	})
}

// ThumbnailsDisabled returns whether thumbnails are disabled for the chat.
// Returns false by default (thumbnails enabled).
func ThumbnailsDisabled(chatID int64) (bool, error) {
	settings, err := getChatSettings(chatID)
	if err != nil {
		return false, err
	}
	return settings.ThumbnailsDisabled, nil
}

// SetThumbnailsDisabled sets whether thumbnails should be disabled for the chat.
func SetThumbnailsDisabled(chatID int64, disabled bool) error {
	return modifyChatSettings(chatID, func(s *ChatSettings) bool {
		if s.ThumbnailsDisabled == disabled {
			return false
		}
		s.ThumbnailsDisabled = disabled
		return true
	})
}
