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

package config

import (
	"errors"
	"math/rand/v2"
	"time"

	"KanhaMusic/kanha/logger"

	_ "github.com/joho/godotenv/autoload"
)

var (
	// Required
	APIID          = int32(getEnvInt64("API_ID"))
	APIHash        = getEnv("API_HASH")
	Token          = getEnv("TOKEN")
	MongoURI       = getEnv("MONGO_DB_URI")
	StringSessions = getEnvStrings("STRING_SESSIONS")

	// Optional
	DBName           = getEnv("DB_NAME", "Anon")
	SessionType      = getEnv("SESSION_TYPE", "pyrogram")
	LoggerID         = getEnvInt64("LOGGER_ID", 0)
	OwnerID          = getEnvInt64("OWNER_ID", 0)
	OwnerUsername    = getEnv("OWNER_USERNAME", "")
	DevURL           = getEnv("DEV_URL", getEnv("DEVELOPER_URL", ""))
	DisableColour    = getEnvBool("DISABLE_COLOUR", false)
	YukiAPIURL       = getEnv("YUKI_API_URL", getEnv("MEOW_API_URL", "https://music.yukiapi.site"))
	YukiBackupURL    = getEnv("YUKI_BACKUP_URL", "https://play.yukiapi.site")
	YukiAPIKey       = getEnv("YUKI_API_KEY", getEnv("YUKI_KEY", getEnv("MEOW_API_KEY")))
	YukiITag         = getEnv("YUKI_ITAG")
	AloneMusicAPIURL = getEnv("ALONEMUSIC_API_URL", "https://api.riteshyt.in")
	AloneMusicAPIKey = getEnv("ALONEMUSIC_API_KEY")
	OneGrabAPIKey    = getEnv("ONEGRAB_API_KEY")

	DefaultLang    = getEnv("DEFAULT_LANG", "en")
	DurationLimit  = getEnvInt("DURATION_LIMIT", 4200)
	LeaveOnDemoted = getEnvBool("LEAVE_ON_DEMOTED", false)
	QueueLimit     = getEnvInt("QUEUE_LIMIT", 24)

	SupportChat        = getEnv("SUPPORT_CHAT", "https://t.me/MeowClone")
	SupportChannel     = getEnv("SUPPORT_CHANNEL", "https://t.me/Meowcloner")
	CookiesLink        = getEnv("COOKIES_LINK", "")
	CookiesB64         = getEnv("COOKIES_B64", "")
	YouTubeCookiesFile = getEnv("YOUTUBE_COOKIES_FILE", "config/cookie/cookie.txt")
	SetCmds            = getEnvBool("SET_CMDS", false)
	MaxAuthUsers       = getEnvInt("MAX_AUTH_USERS", 25)

	// safe_send: permission-error suppression for group chats.
	// See kanha/core/safe_send.go for full documentation.
	SafeSendMuteTTL     = getEnvDuration("SAFE_SEND_MUTE_TTL", 10*time.Minute)
	SafeSendMaxFailures = getEnvInt("SAFE_SEND_MAX_FAILURES", 5)
	SafeSendAutoLeave   = getEnvBool("SAFE_SEND_AUTO_LEAVE", false)

	StartImages = getEnvStrings("START_IMAGES")

	PingImage = getEnv(
		"PING_IMG_URL",
		"https://telegra.ph/file/91533956c91d0fd7c9f20.jpg",
	)

	RepoImage = getEnv(
		"REPO_IMG_URL",
		"https://yukiapi.site/file/6RldzdNt",
	)

	Port = getEnv("PORT", "8000")

	// MCP (Model Context Protocol) server settings.
	MCPEnabled   = getEnvBool("MCP_ENABLED", true)
	MCPAuthToken = getEnv("MCP_AUTH_TOKEN", "")

	StartTime = time.Now()

	logr = logger.GetLogger("config")
)

func Load() error {
	// Legacy compatibility
	if Token == "" {
		Token = getEnv("BOT_TOKEN")
	}

	if LoggerID == 0 {
		LoggerID = getEnvInt64("LOG_GROUP_ID")
	}

	if len(StringSessions) == 0 {
		StringSessions = getEnvStrings("STRING_SESSION")
	}

	if len(StartImages) == 0 {
		if img := getEnv("START_IMG_URL"); img != "" {
			StartImages = []string{img}
		}
	}

	if err := validateConfig(); err != nil {
		return err
	}

	return nil
}

func validateConfig() error {
	checks := []struct {
		ok  bool
		msg string
	}{
		{APIID != 0, "API_ID is required"},
		{APIHash != "", "API_HASH is required"},
		{Token != "", "TOKEN (or BOT_TOKEN) is required"},
		{MongoURI != "", "MONGO_DB_URI is required"},
		{len(StringSessions) > 0, "STRING_SESSIONS (or STRING_SESSION) is required"},
	}

	for _, check := range checks {
		if !check.ok {
			return errors.New(check.msg)
		}
	}

	return nil
}

func StartImage() string {
	if len(StartImages) == 0 {
		return ""
	}

	return StartImages[rand.IntN(len(StartImages))]
}
