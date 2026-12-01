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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"KanhaMusic/kanha/logger"

	td "github.com/Kanha/Meow"

	"KanhaMusic/config"
	"KanhaMusic/kanha/core"
	state "KanhaMusic/kanha/core/models"
	"KanhaMusic/kanha/database"
	"KanhaMusic/kanha/locales"
	"KanhaMusic/kanha/utils"
)

func getEffectiveRoom(chatID int64, cplay bool) (*core.RoomState, error) {
	origChatID := chatID

	if cplay {
		cplayID, err := database.LinkedChannel(chatID)
		if err != nil || cplayID == 0 {
			return nil, errors.New(F(chatID, "cplay_id_not_set"))
		}
		chatID = cplayID
	}
	ass, err := core.Assistants.ForChat(chatID)
	if err != nil {
		return nil, fmt.Errorf("failed to get assistant for your chat: %w", err)
	}
	// The room is shared with every other command that uses this chat (and,
	// for cplay, with the linked channel's own /play), so its ChatID must not
	// be rewritten here. origChatID is kept only for the caller's context.
	_ = origChatID
	r := core.CreateRoom(chatID, ass)
	return r, nil
}

func shouldShowThumb(chatID int64) bool {
	noThumb, err := database.ThumbnailsDisabled(chatID)
	if err != nil {
		// On error, default to showing thumbnails
		return true
	}
	// ThumbnailsDisabled = true means DON'T show thumb
	// So we return the inverse
	return !noThumb
}

// nowPlayingText builds the "now playing" status text for a track.
func nowPlayingText(chatID int64, t *state.Track) string {
	return F(chatID, "stream_now_playing", locales.Arg{
		"url":      t.URL,
		"title":    utils.EscapeHTML(utils.ShortTitle(t.Title, 45)),
		"duration": utils.FormatDuration(t.Duration),
		"by":       t.Requester,
	})
}

// sendNowPlaying sends or edits the "now playing" playback message for the
// given track, honoring the thumbnail/artwork setting, and returns the
// resulting message.
// It attempts to send the custom Kiwi Music Now Playing image first, with
// automatic and complete fallback to showTrackMessage.
func sendNowPlaying(
	c *td.Client,
	statusMsg *td.Message,
	chatID int64,
	r *core.RoomState,
	t *state.Track,
) *td.Message {
	if t == nil {
		return showTrackMessage(c, statusMsg, chatID, r, t, "", false)
	}

	msgText := nowPlayingText(chatID, t)

	// If thumbnails are disabled via /nothumb, respect the setting and use fallback (text-only)
	if !shouldShowThumb(chatID) {
		fallbackMsg := showTrackMessage(c, statusMsg, chatID, r, t, msgText, false)
		logger.Infof("[NowPlaying] Legacy thumbnail fallback sent successfully")
		return fallbackMsg
	}

	// If global URL thumbnail mode is active, try sending the configured photo/video URL
	if mode, thumbURL, err := database.GlobalThumbConfig(); err == nil && mode == database.ThumbModeURL && thumbURL != "" {
		if urlMsg := trySendCustomURLNowPlaying(c, statusMsg, chatID, r, msgText, thumbURL); urlMsg != nil {
			return urlMsg
		}
	}

	// Try custom Kiwi Music Now Playing thumbnail
	if customMsg := trySendCustomNowPlaying(c, statusMsg, chatID, r, t, msgText); customMsg != nil {
		return customMsg
	}

	// Reliable fallback to the existing Now Playing implementation
	fallbackMsg := showTrackMessage(c, statusMsg, chatID, r, t, msgText, false)
	logger.Infof("[NowPlaying] Legacy thumbnail fallback sent successfully")
	return fallbackMsg
}

// trySendCustomNowPlaying attempts to obtain the generated custom image (either from
// an active parallel preparation task or on-demand) and send/edit it as a photo message.
// If any step fails, it returns nil so sendNowPlaying falls back seamlessly.
func trySendCustomNowPlaying(
	c *td.Client,
	statusMsg *td.Message,
	chatID int64,
	r *core.RoomState,
	t *state.Track,
	msgText string,
) *td.Message {
	var imagePath string
	var err error

	// 1. Check if a parallel task was already started
	if task := GetActiveNowPlayingTask(chatID, t.ID); task != nil {
		imagePath, err = task.Wait(3 * time.Second)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "timeout") {
				logger.Warnf("[NowPlaying] WARNING: Custom thumbnail preparation timed out. Using legacy fallback.")
			} else {
				logger.Warnf("[NowPlaying] WARNING: Custom thumbnail failed. Using legacy thumbnail fallback. Reason: %v", err)
			}
		}
	}

	// 2. If no active task or task returned empty, attempt on-demand generation
	if imagePath == "" {
		data := NowPlayingData{
			SongTitle:     t.Title,
			Requester:     t.Requester,
			RequesterName: t.RequesterName,
			RequesterID:   t.RequesterID,
			ArtworkURL:    t.Artwork,
			Duration:      t.Duration,
			TrackID:       t.ID,
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		imagePath, err = GenerateNowPlayingImage(ctx, c, data)
		cancel()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "timeout") {
				logger.Warnf("[NowPlaying] WARNING: Custom thumbnail preparation timed out. Using legacy fallback.")
			} else {
				logger.Warnf("[NowPlaying] WARNING: Custom thumbnail failed. Using legacy thumbnail fallback. Reason: %v", err)
			}
			return nil
		}
	}

	if imagePath == "" {
		logger.Warnf("[NowPlaying] WARNING: Custom thumbnail failed. Using legacy thumbnail fallback. Reason: empty image path")
		return nil
	}

	logger.Infof("[NowPlaying] Sending custom thumbnail to Telegram")
	markup := core.GetPlayMarkup(chatID, r, false)

	// 3. Try editing existing status message with the new local photo
	if statusMsg != nil {
		content := &td.InputMessagePhoto{
			Photo: &td.InputPhoto{
				Photo: &td.InputFileLocal{Path: imagePath},
			},
		}
		if caption, err := c.GetFormattedText(msgText, nil, "HTML"); err == nil {
			content.Caption = caption
			m, err := c.EditMessageMedia(
				chatID,
				content,
				statusMsg.Id,
				&td.EditMessageMediaOpts{ReplyMarkup: markup},
			)
			if err == nil && m != nil {
				return m
			}
			logger.Debugf("[NowPlaying] EditMessageMedia failed: %v, attempting SendPhoto", err)
		}
		_ = statusMsg.Delete(c, true)
	}

	// 4. Send as new photo
	photo, err := c.SendPhoto(
		chatID,
		&td.InputFileLocal{Path: imagePath},
		&td.SendPhotoOpts{
			Caption:     msgText,
			ParseMode:   "HTML",
			ReplyMarkup: markup,
		},
	)
	if err != nil {
		logger.Errorf("[NowPlaying] ERROR: Telegram failed to send custom thumbnail: %v", err)
		logger.Warnf("[NowPlaying] WARNING: Custom thumbnail failed. Using legacy thumbnail fallback. Reason: %v", err)
		return nil
	}

	return photo
}

var (
	thumbKindCacheMu sync.RWMutex
	thumbKindCache   = make(map[string]string)
	thumbHTTPClient  = &http.Client{Timeout: 30 * time.Second}
)

func detectThumbMediaKind(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		ext := strings.ToLower(path.Ext(u.Path))
		switch ext {
		case ".mp4", ".mov", ".mkv", ".webm", ".m4v", ".avi":
			return "video"
		case ".gif":
			return "animation"
		case ".jpg", ".jpeg", ".png", ".webp", ".bmp":
			return "photo"
		}
	}

	thumbKindCacheMu.RLock()
	if cached, ok := thumbKindCache[rawURL]; ok {
		thumbKindCacheMu.RUnlock()
		return cached
	}
	thumbKindCacheMu.RUnlock()

	kind := "photo"
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil); err == nil {
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
		req.Header.Set("Accept", "*/*")
		if resp, err := thumbHTTPClient.Do(req); err == nil {
			_ = resp.Body.Close()
			ct := strings.ToLower(resp.Header.Get("Content-Type"))
			switch {
			case strings.HasPrefix(ct, "video/"):
				kind = "video"
			case strings.Contains(ct, "gif"):
				kind = "animation"
			}
		}
	}

	thumbKindCacheMu.Lock()
	thumbKindCache[rawURL] = kind
	thumbKindCacheMu.Unlock()
	return kind
}

func downloadCachedThumbURL(rawURL, kind string) (string, error) {
	ext := ".jpg"
	switch kind {
	case "video":
		ext = ".mp4"
	case "animation":
		ext = ".gif"
	}
	if u, err := url.Parse(rawURL); err == nil {
		if pExt := strings.ToLower(path.Ext(u.Path)); pExt != "" && len(pExt) <= 5 {
			ext = pExt
		}
	}

	sum := sha256.Sum256([]byte(rawURL))
	localPath := filepath.Join("downloads", "thumb_"+hex.EncodeToString(sum[:8])+ext)
	if info, err := os.Stat(localPath); err == nil && info.Size() > 0 {
		return localPath, nil
	}

	if err := os.MkdirAll("downloads", 0o755); err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "*/*")

	resp, err := thumbHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("thumbnail URL returned HTTP %d", resp.StatusCode)
	}

	out, err := os.Create(localPath)
	if err != nil {
		return "", err
	}
	n, copyErr := io.Copy(out, io.LimitReader(resp.Body, 30<<20))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || n == 0 {
		_ = os.Remove(localPath)
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return "", fmt.Errorf("empty thumbnail response (status=%d, content-type=%q)", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return localPath, nil
}

func buildThumbInputContent(kind string, file td.InputFile, caption *td.FormattedText) td.InputMessageContent {
	switch kind {
	case "video":
		return &td.InputMessageVideo{
			Video: &td.InputVideo{
				Video:             file,
				SupportsStreaming: true,
			},
			Caption: caption,
		}
	case "animation":
		return &td.InputMessageAnimation{
			Animation: &td.InputAnimation{
				Animation: file,
			},
			Caption: caption,
		}
	default:
		return &td.InputMessagePhoto{
			Photo: &td.InputPhoto{
				Photo: file,
			},
			Caption: caption,
		}
	}
}

func sendThumbMedia(
	c *td.Client,
	chatID int64,
	kind string,
	file td.InputFile,
	msgText string,
	markup td.ReplyMarkup,
) (*td.Message, error) {
	switch kind {
	case "video":
		return c.SendVideo(chatID, file, &td.SendVideoOpts{
			Caption:           msgText,
			ParseMode:         "HTML",
			ReplyMarkup:       markup,
			SupportsStreaming: true,
		})
	case "animation":
		return c.SendAnimation(chatID, file, &td.SendAnimationOpts{
			Caption:     msgText,
			ParseMode:   "HTML",
			ReplyMarkup: markup,
		})
	default:
		return c.SendPhoto(chatID, file, &td.SendPhotoOpts{
			Caption:     msgText,
			ParseMode:   "HTML",
			ReplyMarkup: markup,
		})
	}
}

func trySendCustomURLNowPlaying(
	c *td.Client,
	statusMsg *td.Message,
	chatID int64,
	r *core.RoomState,
	msgText string,
	thumbURL string,
) *td.Message {
	cleanURL := utils.CleanURL(thumbURL)
	kind := detectThumbMediaKind(cleanURL)
	markup := core.GetPlayMarkup(chatID, r, false)

	// ── Priority 1: use cached Telegram file_id (no network, most reliable) ──
	if fileID, err := database.GlobalThumbFileID(); err == nil && fileID != "" {
		cachedFile := td.InputFileRemote{Id: fileID}
		if statusMsg != nil {
			if caption, err := c.GetFormattedText(msgText, nil, "HTML"); err == nil {
				content := buildThumbInputContent(kind, cachedFile, caption)
				if m, err := c.EditMessageMedia(chatID, content, statusMsg.Id, &td.EditMessageMediaOpts{ReplyMarkup: markup}); err == nil && m != nil {
					return m
				}
			}
			_ = statusMsg.Delete(c, true)
		}
		if m, err := sendThumbMedia(c, chatID, kind, cachedFile, msgText, markup); err == nil && m != nil {
			// Also cache the new file_id if the message returned a different one (Telegram may remap IDs).
			if newID := m.RemoteFileID(); newID != "" && newID != fileID {
				_ = database.SetGlobalThumbFileID(newID)
			}
			return m
		} else if err != nil {
			if strings.Contains(err.Error(), "Video as Photo") {
				if m, verr := sendThumbMedia(c, chatID, "video", cachedFile, msgText, markup); verr == nil && m != nil {
					if newID := m.RemoteFileID(); newID != "" && newID != fileID {
						_ = database.SetGlobalThumbFileID(newID)
					}
					return m
				}
			}
			logger.Warnf("[NowPlaying] Cached file_id send failed (%v), trying remote URL", err)
			// file_id may be stale — clear it so next /setthumb re-uploads
			_ = database.SetGlobalThumbFileID("")
		}
	}

	if !strings.HasPrefix(strings.ToLower(cleanURL), "http://") && !strings.HasPrefix(strings.ToLower(cleanURL), "https://") {
		return nil
	}

	// ── Priority 2: try sending the remote URL directly via TDLib ──
	remoteFile := td.InputFileRemote{Id: cleanURL}

	if statusMsg != nil {
		if caption, err := c.GetFormattedText(msgText, nil, "HTML"); err == nil {
			content := buildThumbInputContent(kind, remoteFile, caption)
			if m, err := c.EditMessageMedia(chatID, content, statusMsg.Id, &td.EditMessageMediaOpts{ReplyMarkup: markup}); err == nil && m != nil {
				// Cache the file_id for future use
				if fid := m.RemoteFileID(); fid != "" {
					_ = database.SetGlobalThumbFileID(fid)
				}
				return m
			}
		}
		_ = statusMsg.Delete(c, true)
	}

	if m, err := sendThumbMedia(c, chatID, kind, remoteFile, msgText, markup); err == nil && m != nil {
		if fid := m.RemoteFileID(); fid != "" {
			_ = database.SetGlobalThumbFileID(fid)
		}
		return m
	} else if err != nil {
		logger.Warnf("[NowPlaying] Remote URL thumbnail send failed (%v), trying local cache download", err)
	}

	// ── Priority 3: download locally and send as InputFileLocal ──
	localPath, err := downloadCachedThumbURL(cleanURL, kind)
	if err != nil {
		logger.Errorf("[NowPlaying] Global URL thumbnail download failed (%v), falling back to Kiwi", err)
		return nil
	}
	m, err := sendThumbMedia(c, chatID, kind, &td.InputFileLocal{Path: localPath}, msgText, markup)
	if err != nil {
		logger.Errorf("[NowPlaying] Local cached URL thumbnail send failed (%v), falling back to Kiwi", err)
		return nil
	}
	// Cache the file_id from the local upload for all future sends.
	if fid := m.RemoteFileID(); fid != "" {
		_ = database.SetGlobalThumbFileID(fid)
		logger.Infof("[NowPlaying] file_id cached after local upload: %s…", fid[:min(20, len(fid))])
	}
	return m
}

// showTrackMessage sends or edits a track message with optional artwork,
// honoring the thumbnail/artwork setting for the chat, and returns the
// resulting message.
func showTrackMessage(
	c *td.Client,
	statusMsg *td.Message,
	chatID int64,
	r *core.RoomState,
	t *state.Track,
	msgText string,
	queued bool,
) *td.Message {
	markup := core.GetPlayMarkup(chatID, r, queued)

	opts := &td.SendTextMessageOpts{
		ParseMode:             "HTML",
		ReplyMarkup:           markup,
		DisableWebPagePreview: true,
	}

	if t.Artwork != "" && shouldShowThumb(chatID) {
		content := &td.InputMessagePhoto{
			Photo: &td.InputPhoto{
				Photo: td.InputFileRemote{Id: utils.CleanURL(t.Artwork)},
			},
		}
		if statusMsg != nil {
			if caption, err := c.GetFormattedText(msgText, nil, "HTML"); err == nil {
				content.Caption = caption
				m, err := c.EditMessageMedia(
					chatID,
					content,
					statusMsg.Id,
					&td.EditMessageMediaOpts{ReplyMarkup: markup},
				)
				if err == nil {
					return m
				}
				logger.Errorf("EditMessageMedia (track message) failed: %v", err)
			}
		}
		if statusMsg != nil {
			_ = statusMsg.Delete(c, true)
		}
		photo, err := c.SendPhoto(
			chatID,
			td.InputFileRemote{Id: utils.CleanURL(t.Artwork)},
			&td.SendPhotoOpts{
				Caption:     msgText,
				ParseMode:   "HTML",
				ReplyMarkup: markup,
				HasSpoiler:  true,
			},
		)
		if err != nil {
			logger.Errorf("SendPhoto (track message) failed: %v", err)
			m, _ := c.SendTextMessage(chatID, msgText, opts)
			return m
		}
		return photo
	}

	if statusMsg != nil {
		m, err := utils.EOR(c, statusMsg, msgText, &td.EditTextMessageOpts{
			ParseMode:             "HTML",
			ReplyMarkup:           markup,
			DisableWebPagePreview: true,
		})
		if err == nil && m != nil {
			return m
		}
		logger.Errorf("edit track message failed, sending a new one: %v", err)
	}
	m, err := c.SendTextMessage(chatID, msgText, opts)
	if err != nil {
		logger.Errorf("SendTextMessage (track message) failed: %v", err)
	}
	return m
}

func F(chatID int64, key string, values ...locales.Arg) string {
	lang, err := database.Language(chatID)
	if err != nil {
		logger.Errorf("failed to get language for %d: %v", chatID, err)
		lang = config.DefaultLang
	}
	var val locales.Arg
	if len(values) > 0 {
		val = values[0]
	}
	return locales.Get(lang, key, val)
}

func isLoggerEnabled() bool {
	l, err := database.IsLoggerEnabled()
	if err != nil {
		logger.Errorf("failed to check if logger is enabled: %v", err)
		return false
	}
	return l
}

func sendPlayLogs(c *td.Client, m *td.Message, track *state.Track, queued bool) {
	if config.LoggerID == 0 || config.LoggerID == m.ChatID() ||
		m.SenderID() == config.OwnerID || !isLoggerEnabled() {
		return
	}

	header := F(m.ChatID(), "logger_playback_started")
	if queued {
		header = F(m.ChatID(), "logger_playback_queued")
	}

	chat, _ := m.GetChat(c)
	groupName := "N/A"
	groupLink := ""
	if chat != nil {
		groupName = chat.Title
		if l, err := m.GetLink(c); err == nil && l != nil && l.IsPublic {
			groupLink = l.Link
		}
	}

	var sb strings.Builder
	sb.WriteString("🎵 ")
	if groupLink != "" {
		fmt.Fprintf(&sb, "<b><a href=\"%s\">%s</a></b>\n\n", groupLink, header)
	} else {
		fmt.Fprintf(&sb, "<b><u>%s</u></b>\n\n", header)
	}

	sender, _ := m.GetUser(c)
	requestedBy := mentionOf(sender, m.SenderID())

	sb.WriteString(F(m.ChatID(), "logger_playback_template", locales.Arg{
		"track_url":       track.URL,
		"track":           utils.EscapeHTML(utils.ShortTitle(track.Title)),
		"source":          string(track.Source),
		"group":           groupName,
		"group_id":        m.ChatID(),
		"requested_by":    requestedBy,
		"requested_by_id": m.SenderID(),
	}))

	_, err := core.Bot.SendTextMessage(
		config.LoggerID,
		sb.String(),
		&td.SendTextMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true},
	)
	if err != nil {
		logger.Error("failed to send logger msg: " + err.Error())
	}
}

// sendAutoplayLogs posts the same "playback started" log as sendPlayLogs, but
// for tracks started by autoplay, where there is no user command message.
// statusMsg is the bot's own message in the chat (used only for a public link).
func sendAutoplayLogs(c *td.Client, chatID int64, track *state.Track, statusMsg *td.Message) {
	if track == nil || config.LoggerID == 0 || config.LoggerID == chatID || !isLoggerEnabled() {
		return
	}

	groupName := "N/A"
	groupLink := ""
	if chat, err := c.GetChat(chatID); err == nil && chat != nil {
		groupName = chat.Title
		if statusMsg != nil {
			if l, lerr := statusMsg.GetLink(c); lerr == nil && l != nil && l.IsPublic {
				groupLink = l.Link
			}
		}
	}

	header := F(chatID, "logger_playback_started")

	var sb strings.Builder
	sb.WriteString("🎵 ")
	if groupLink != "" {
		fmt.Fprintf(&sb, "<b><a href=\"%s\">%s</a></b>\n\n", groupLink, header)
	} else {
		fmt.Fprintf(&sb, "<b><u>%s</u></b>\n\n", header)
	}

	sb.WriteString(F(chatID, "logger_playback_template", locales.Arg{
		"track_url":       track.URL,
		"track":           utils.EscapeHTML(utils.ShortTitle(track.Title)),
		"source":          string(track.Source),
		"group":           groupName,
		"group_id":        chatID,
		"requested_by":    track.Requester,
		"requested_by_id": "autoplay",
	}))

	if _, err := core.Bot.SendTextMessage(
		config.LoggerID,
		sb.String(),
		&td.SendTextMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true},
	); err != nil {
		logger.Error("failed to send autoplay logger msg: " + err.Error())
	}
}

func WithBlacklistCallback(
	handler func(*td.Client, *td.UpdateNewCallbackQuery) error,
) func(*td.Client, *td.UpdateNewCallbackQuery) error {
	return func(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
		if blocked, _ := database.IsBlacklistedUser(cb.SenderUserId); blocked {
			return nil
		}
		if blockedChat, _ := database.IsBlacklistedChat(cb.ChatId); blockedChat &&
			!isOwnerOrSudo(cb.SenderUserId) {
			return nil
		}

		if !canBypassMaintenance(cb.SenderUserId) {
			cb.Answer(c, 0, true, F(cb.ChatId, "maint", locales.Arg{"reason": ""}), "")
			return td.EndGroups
		}

		return handler(c, cb)
	}
}

func WithBlacklistMessage(
	handler func(*td.Client, *td.Message) error,
) func(*td.Client, *td.Message) error {
	return func(c *td.Client, m *td.Message) error {
		if blockedChat, _ := database.IsBlacklistedChat(m.ChatID()); blockedChat &&
			!isOwnerOrSudo(m.SenderID()) {
			if _, err := m.ReplyText(c, F(m.ChatID(), "blacklist_chat_blocked"), nil); err != nil {
				logger.Error(err)
			}
			leaveChat(c, m.ChatID())
			return nil
		}
		if blocked, _ := database.IsBlacklistedUser(m.SenderID()); blocked {
			if chat, err := m.GetChat(c); err == nil {
				if sg, ok := chat.Type.(*td.ChatTypeSupergroup); ok && sg.IsChannel {
					if chatOwnerID, err := utils.GetChatOwner(c, m.ChatID()); err == nil && chatOwnerID == m.SenderID() {
						if _, rerr := m.ReplyText(c, F(m.ChatID(), "blacklist_owner_blocked_leave"), nil); rerr != nil {
							logger.Error(rerr)
						}
						leaveChat(c, m.ChatID())
						return nil
					}
				}
			}

			if m.IsPrivate() || messageMentionsBot(c, m) {
				if _, rerr := m.ReplyText(c, F(m.ChatID(), "blacklist_user_blocked"), nil); rerr != nil {
					logger.Error(rerr)
				}
			}
			return nil
		}

		if !canBypassMaintenance(m.SenderID()) {
			if m.IsPrivate() || messageMentionsBot(c, m) {
				reason, _ := database.MaintenanceReason()
				msg := F(m.ChatID(), "maint", locales.Arg{
					"reason": F(
						m.ChatID(),
						"maint_reason",
						locales.Arg{"reason": reason},
					),
				})
				if _, rerr := m.ReplyText(c, msg, nil); rerr != nil {
					logger.Error(rerr)
				}
			}
			return td.EndGroups
		}

		err := handler(c, m)

		if m.IsCommand() {
			if m.IsPrivate() {
				if err := m.Delete(c, true); err != nil {
					logger.Debugf("failed to delete command message: %v", err)
				}
			} else if isEnabled, _ := database.CommandDelete(m.ChatID()); isEnabled {
				if err := m.Delete(c, true); err != nil {
					logger.Debugf("failed to delete command message: %v", err)
				}
			} else {
				cleanMode, _ := database.CleanMode(m.ChatID())
				if cleanMode {
					cleanScheduler.schedule(m.ChatID(), m.Id)
				}
			}
		}

		return err
	}
}

// canBypassMaintenance reports whether the user is allowed to use the bot
// while maintenance mode is active (owner or sudo users).
func canBypassMaintenance(userID int64) bool {
	isMaint, _ := database.IsMaintenanceEnabled()
	if !isMaint {
		return true
	}
	if userID == config.OwnerID {
		return true
	}
	ok, _ := database.IsSudo(userID)
	return ok
}

// messageMentionsBot reports whether the first word of the message mentions
// the bot by username (e.g. "/cmd@BotUsername").
func messageMentionsBot(c *td.Client, m *td.Message) bool {
	fields := strings.Fields(m.Text())
	if len(fields) == 0 {
		return false
	}
	_, mention, ok := strings.Cut(fields[0], "@")
	if !ok || mention == "" {
		return false
	}
	username := ""
	if c.Me != nil && c.Me.Usernames != nil && len(c.Me.Usernames.ActiveUsernames) > 0 {
		username = strings.ToLower(c.Me.Usernames.ActiveUsernames[0])
	}
	return username != "" && strings.EqualFold(mention, username)
}

func leaveChat(c *td.Client, chatID int64) {
	go func() {
		time.Sleep(1 * time.Second)
		if err := c.LeaveChat(chatID); err != nil {
			logger.Errorf("failed to leave blacklisted chatID=%d: %v", chatID, err)
		}
		core.Assistants.WithAssistant(
			chatID,
			func(ass *core.Assistant) { ass.Client.LeaveChannel(chatID) },
		)
	}()
}
