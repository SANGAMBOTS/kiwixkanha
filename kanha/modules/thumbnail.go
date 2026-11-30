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

package modules

import (
	"fmt"
	"net/url"
	"strings"

	td "github.com/Kanha/Meow"

	"KanhaMusic/config"
	"KanhaMusic/kanha/core"
	"KanhaMusic/kanha/database"
	"KanhaMusic/kanha/locales"
	"KanhaMusic/kanha/logger"
	"KanhaMusic/kanha/utils"
)

func init() {
	helpTexts["/nothumb"] = `<i>Toggle thumbnail/artwork display in playback messages.</i>

<u>Usage:</u>
<b>/nothumb</b> — Show current status
<b>/nothumb [enable|disable]</b> — Change setting

<b>⚙️ Behavior:</b>
• <b>Disabled (default):</b> Shows track artwork/thumbnail
• <b>Enabled:</b> Hides artwork, text-only messages

<b>💡 Examples:</b>
<code>/nothumb enable</code> — Disable thumbnails
<code>/nothumb disable</code> — Enable thumbnails

<b>⚠️ Note:</b>
This setting affects all future playback messages in this chat.`

	helpTexts["/setthumb"] = `<i>Set a global photo or video thumbnail URL for Now Playing messages (Sudo/Owner only).</i>

<u>Usage:</u>
<b>/setthumb [url]</b> — Save a Catbox, Yukisbox, or direct photo/video URL`

	chThumbHelp := `<i>Switch the global Now Playing thumbnail style between Kiwi Thumbnail and URL Thumbnail (Sudo/Owner only).</i>

<u>Usage:</u>
<b>/chthumb</b> or <b>/changethumb</b> — Open thumbnail mode selector`
	helpTexts["/chthumb"] = chThumbHelp
	helpTexts["/changethumb"] = chThumbHelp
}

func nothumbHandler(c *td.Client, m *td.Message) error {
	if !isSuperGroup(c, m) || !filterAuthUsers(c, m) {
		return nil
	}
	chatID := m.ChatID()
	args := strings.Fields(m.Text())

	current, err := database.ThumbnailsDisabled(chatID)
	if err != nil {
		_, err := m.ReplyText(c, F(chatID, "nothumb_fetch_fail"), nil)
		return err
	}

	if len(args) < 2 {
		action := utils.IfElse(!current, "enabled", "disabled")
		_, err := m.ReplyText(c, F(chatID, "nothumb_status", locales.Arg{
			"cmd":    getCommand(m),
			"action": action,
		}), nil)
		return err
	}

	value, err := utils.ParseBool(args[1])
	if err != nil {
		_, err := m.ReplyText(c, F(chatID, "invalid_bool"), nil)
		return err
	}

	if current == value {
		action := utils.IfElse(!value, "enabled", "disabled")
		_, err := m.ReplyText(c, F(chatID, "nothumb_already", locales.Arg{
			"action": action,
		}), nil)
		return err
	}

	if err := database.SetThumbnailsDisabled(chatID, value); err != nil {
		_, err := m.ReplyText(c, F(chatID, "nothumb_update_fail"), nil)
		return err
	}

	action := utils.IfElse(!value, "enabled", "disabled")
	_, rerr := m.ReplyText(c, F(chatID, "nothumb_updated", locales.Arg{
		"action": action,
	}), nil)
	return rerr
}

func validateThumbURL(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return "", fmt.Errorf("empty URL")
	}
	u, err := url.ParseRequestURI(cleaned)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("please provide a valid http/https photo or video URL")
	}
	return u.String(), nil
}

func globalThumbView(mode, thumbURL string) (string, td.ReplyMarkup) {
	kiwiLabel := "🎨 Kiwi Thumbnail"
	urlLabel := "🔗 URL Thumbnail"
	modeDisplay := "Kiwi Thumbnail"

	if mode == database.ThumbModeURL {
		urlLabel = "✅ 🔗 URL Thumbnail"
		modeDisplay = "URL Thumbnail"
	} else {
		kiwiLabel = "✅ 🎨 Kiwi Thumbnail"
	}

	urlDisplay := "<i>Not set</i>"
	if thumbURL != "" {
		urlDisplay = fmt.Sprintf("<code>%s</code>", utils.EscapeHTML(thumbURL))
	}

	text := fmt.Sprintf(
		"🖼️ <b>Global Thumbnail Settings</b>\n\n"+
			"<b>Current Mode:</b> %s\n"+
			"<b>Saved URL:</b> %s\n\n"+
			"<i>Choose which thumbnail style the bot should use globally for Now Playing messages:</i>",
		modeDisplay,
		urlDisplay,
	)

	markup := &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				core.DataBtn(kiwiLabel, "gthumb:"+database.ThumbModeKiwi),
				core.DataBtn(urlLabel, "gthumb:"+database.ThumbModeURL),
			},
			{
				core.DataBtn(F(0, "CLOSE_BTN"), "close"),
			},
		},
	}
	return text, markup
}

func setThumbHandler(c *td.Client, m *td.Message) error {
	if !checkSudo(c, m) {
		return nil
	}

	raw := strings.TrimSpace(m.Args())
	if raw == "" && m.ReplyToMessageID() > 0 {
		if reply, err := c.GetMessage(m.ChatID(), m.ReplyToMessageID()); err == nil && reply != nil {
			if fid := reply.RemoteFileID(); fid != "" {
				if err := database.SetGlobalThumbFileID(fid); err != nil {
					_, rerr := m.ReplyText(c, "❌ Failed to save thumbnail file_id: "+err.Error(), nil)
					return rerr
				}
				_ = database.SetGlobalThumbURL("tg://media")
				if err := database.SetGlobalThumbMode(database.ThumbModeURL); err != nil {
					_, rerr := m.ReplyText(c, "❌ Saved media, but failed to switch mode: "+err.Error(), nil)
					return rerr
				}
				_, markup := globalThumbView(database.ThumbModeURL, "Telegram Media (cached)")
				_, rerr := m.ReplyText(c, "✅ <b>Global thumbnail set from replied media!</b>\n\n<b>Active Mode:</b> URL/Custom Thumbnail\n<i>Now Playing will use this media instantly across all chats.</i>", &td.SendTextMessageOpts{
					ParseMode:   "HTML",
					ReplyMarkup: markup,
				})
				return rerr
			}
			raw = strings.TrimSpace(reply.Text())
		}
	}

	if raw == "" {
		_, currentURL, _ := database.GlobalThumbConfig()
		urlDisplay := "<i>Not set</i>"
		if currentURL != "" {
			urlDisplay = fmt.Sprintf("<code>%s</code>", utils.EscapeHTML(currentURL))
		}
		_, err := m.ReplyText(c, fmt.Sprintf(
			"🖼️ <b>Set Global Thumbnail URL</b>\n\n"+
				"<b>Usage:</b> <code>/setthumb https://files.catbox.moe/...</code>\n"+
				"<b>Current URL:</b> %s\n\n"+
				"<i>Supports hosted photo or video URLs (Catbox, Yukisbox, etc.). Use /chthumb to switch modes.</i>",
			urlDisplay,
		), &td.SendTextMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true})
		return err
	}

	// Take first token if extra text was included.
	if fields := strings.Fields(raw); len(fields) > 0 {
		raw = fields[0]
	}

	validURL, err := validateThumbURL(raw)
	if err != nil {
		_, rerr := m.ReplyText(c, "❌ Invalid URL: "+err.Error(), nil)
		return rerr
	}

	if err := database.SetGlobalThumbURL(validURL); err != nil {
		_, rerr := m.ReplyText(c, "❌ Failed to save thumbnail URL to database: "+err.Error(), nil)
		return rerr
	}
	// Clear old file_id so it gets re-uploaded for the new URL.
	_ = database.SetGlobalThumbFileID("")

	if err := database.SetGlobalThumbMode(database.ThumbModeURL); err != nil {
		_, rerr := m.ReplyText(c, "❌ Saved URL, but failed to switch mode: "+err.Error(), nil)
		return rerr
	}

	// Upload the file to Telegram now to obtain a stable file_id.
	// This avoids Railway → Catbox network failures at playback time.
	uploadStatus, _ := m.ReplyText(c, "⏳ Uploading thumbnail to Telegram… (this may take a moment)", &td.SendTextMessageOpts{ParseMode: "HTML"})
	go uploadThumbAndCacheFileID(c, validURL, uploadStatus, m.ChatID())

	mode, _, _ := database.GlobalThumbConfig()
	_, markup := globalThumbView(mode, validURL)
	_, rerr := m.ReplyText(c, fmt.Sprintf(
		"✅ <b>Global thumbnail URL saved!</b>\n\n"+
			"<b>URL:</b> <code>%s</code>\n"+
			"<b>Active Mode:</b> %s\n\n"+
			"<i>Uploading file to Telegram for instant playback… Select a mode below or use /chthumb anytime:</i>",
		utils.EscapeHTML(validURL),
		utils.IfElse(mode == database.ThumbModeURL, "URL Thumbnail", "Kiwi Thumbnail"),
	), &td.SendTextMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	return rerr
}

// uploadThumbAndCacheFileID downloads the thumbnail URL as a local file,
// uploads it to config.LoggerID (or owner PM) to get a stable Telegram file_id,
// saves that file_id in the database, and optionally edits the status message.
func uploadThumbAndCacheFileID(c *td.Client, thumbURL string, statusMsg *td.Message, chatID int64) {
	cleanURL := utils.CleanURL(thumbURL)
	kind := detectThumbMediaKind(cleanURL)

	localPath, err := downloadCachedThumbURL(cleanURL, kind)
	if err != nil {
		logger.Errorf("[SetThumb] Could not download thumbnail for pre-upload (%v); file_id will be cached on first play", err)
		if statusMsg != nil {
			_, _ = statusMsg.EditText(c, "⚠️ Could not pre-upload thumbnail (download failed). Will retry on first song play.", &td.EditTextMessageOpts{ParseMode: "HTML"})
		}
		return
	}

	// Determine target chat for the silent upload (logger or owner).
	targetChat := config.LoggerID
	if targetChat == 0 {
		targetChat = config.OwnerID
	}
	if targetChat == 0 {
		targetChat = chatID
	}

	var uploaded *td.Message
	switch kind {
	case "video":
		uploaded, err = c.SendVideo(targetChat, &td.InputFileLocal{Path: localPath}, &td.SendVideoOpts{
			Caption:             "🖼️ [Kiwi] Global thumbnail pre-upload",
			DisableNotification: true,
		})
	case "animation":
		uploaded, err = c.SendAnimation(targetChat, &td.InputFileLocal{Path: localPath}, &td.SendAnimationOpts{
			Caption:             "🖼️ [Kiwi] Global thumbnail pre-upload",
			DisableNotification: true,
		})
	default:
		uploaded, err = c.SendPhoto(targetChat, &td.InputFileLocal{Path: localPath}, &td.SendPhotoOpts{
			Caption:             "🖼️ [Kiwi] Global thumbnail pre-upload",
			DisableNotification: true,
		})
	}

	if err != nil || uploaded == nil {
		logger.Errorf("[SetThumb] Pre-upload to Telegram failed (%v); file_id not cached", err)
		if statusMsg != nil {
			_, _ = statusMsg.EditText(c, "⚠️ Pre-upload to Telegram failed. Will retry on first song play.", &td.EditTextMessageOpts{ParseMode: "HTML"})
		}
		return
	}

	fileID := uploaded.RemoteFileID()
	if fileID == "" {
		logger.Warnf("[SetThumb] Uploaded message has no remote file_id")
		if statusMsg != nil {
			_, _ = statusMsg.EditText(c, "⚠️ Uploaded but could not extract file_id. Will retry on first play.", &td.EditTextMessageOpts{ParseMode: "HTML"})
		}
		return
	}

	if err := database.SetGlobalThumbFileID(fileID); err != nil {
		logger.Errorf("[SetThumb] Failed to save file_id to DB: %v", err)
	} else {
		logger.Infof("[SetThumb] Thumbnail pre-uploaded. file_id cached: %s…", fileID[:min(20, len(fileID))])
	}

	if statusMsg != nil {
		_, _ = statusMsg.EditText(c, "✅ Thumbnail uploaded and cached! Now Playing will use it instantly.", &td.EditTextMessageOpts{ParseMode: "HTML"})
	}
}

func changeThumbHandler(c *td.Client, m *td.Message) error {
	if !checkSudo(c, m) {
		return nil
	}

	mode, thumbURL, err := database.GlobalThumbConfig()
	if err != nil {
		_, rerr := m.ReplyText(c, "❌ Failed to load global thumbnail settings.", nil)
		return rerr
	}

	text, markup := globalThumbView(mode, thumbURL)
	_, rerr := m.ReplyText(c, text, &td.SendTextMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	return rerr
}

func globalThumbCallbackHandler(c *td.Client, u *td.UpdateNewCallbackQuery) error {
	if !isOwnerOrSudo(u.SenderUserId) {
		u.Answer(c, 0, true, F(u.ChatId, "only_sudo"), "")
		return nil
	}

	parts := strings.SplitN(u.DataString(), ":", 2)
	if len(parts) != 2 || parts[0] != "gthumb" {
		u.Answer(c, 0, true, F(u.ChatId, "invalid_request"), "")
		return nil
	}

	targetMode := parts[1]
	if targetMode != database.ThumbModeKiwi && targetMode != database.ThumbModeURL {
		u.Answer(c, 0, true, F(u.ChatId, "invalid_request"), "")
		return nil
	}

	currentMode, thumbURL, err := database.GlobalThumbConfig()
	if err != nil {
		u.Answer(c, 0, true, "❌ Failed to read thumbnail settings.", "")
		return nil
	}

	if targetMode == database.ThumbModeURL && thumbURL == "" {
		u.Answer(c, 0, true, "⚠️ No thumbnail URL set! Send /setthumb <url> first.", "")
		return nil
	}

	if currentMode == targetMode {
		u.Answer(c, 0, false, "Already using this thumbnail mode.", "")
		return nil
	}

	if err := database.SetGlobalThumbMode(targetMode); err != nil {
		u.Answer(c, 0, true, "❌ Failed to update thumbnail mode.", "")
		return nil
	}

	u.Answer(c, 0, false, "✅ Global thumbnail mode updated!", "")
	text, markup := globalThumbView(targetMode, thumbURL)
	_, err = u.EditMessageText(c, text, &td.EditTextMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	return err
}
