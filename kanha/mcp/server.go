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

// Package mcp implements a Model Context Protocol (MCP) JSON-RPC 2.0 server
// over HTTP (/mcp) so AI agents can inspect and control music playback.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"KanhaMusic/config"
	"KanhaMusic/kanha/core"
	state "KanhaMusic/kanha/core/models"
	"KanhaMusic/kanha/logger"
	"KanhaMusic/kanha/platforms"
)

const protocolVersion = "2024-11-05"

var log = logger.GetLogger("mcp")

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// Handler returns the HTTP handler for the /mcp endpoint.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !config.MCPEnabled {
			http.Error(w, "MCP server is disabled", http.StatusNotFound)
			return
		}

		if config.MCPAuthToken != "" {
			auth := strings.TrimSpace(r.Header.Get("Authorization"))
			expected := "Bearer " + config.MCPAuthToken
			if auth != expected {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
		}

		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed; use POST for MCP JSON-RPC", http.StatusMethodNotAllowed)
			return
		}

		var req rpcRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeRPC(w, http.StatusBadRequest, rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			return
		}

		// Notifications have no id and expect 202 Accepted.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		resp := dispatch(req)
		writeRPC(w, http.StatusOK, resp)
	})
}

func dispatch(req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": protocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "kanhamusic-mcp",
					"version": "1.0.0",
				},
			},
		}

	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": toolDefinitions(),
			},
		}

	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
			}
		}
		text, isErr := callTool(params.Name, params.Arguments)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": text},
				},
				"isError": isErr,
			},
		}

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func toolDefinitions() []toolDef {
	chatIDProp := map[string]any{
		"type":        "integer",
		"description": "Telegram group/supergroup chat_id (e.g. -1001234567890)",
	}
	return []toolDef{
		{
			Name:        "list_active_chats",
			Description: "List all active voice chat rooms with their current track, paused state, and queue length.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "now_playing",
			Description: "Get the currently playing track, position, paused state, and upcoming queue for a chat.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"chat_id": chatIDProp},
				"required":   []string{"chat_id"},
			},
		},
		{
			Name:        "play_song",
			Description: "Search and play (or add to queue) a song or URL in a Telegram voice chat.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"chat_id": chatIDProp,
					"query": map[string]any{
						"type":        "string",
						"description": "Song name, artist, or URL to play",
					},
					"video": map[string]any{
						"type":        "boolean",
						"description": "Optional: true to play as video stream",
					},
				},
				"required": []string{"chat_id", "query"},
			},
		},
		{
			Name:        "pause_playback",
			Description: "Pause the active voice chat playback in a chat.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"chat_id": chatIDProp},
				"required":   []string{"chat_id"},
			},
		},
		{
			Name:        "resume_playback",
			Description: "Resume paused voice chat playback in a chat.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"chat_id": chatIDProp},
				"required":   []string{"chat_id"},
			},
		},
		{
			Name:        "skip_track",
			Description: "Skip to the next track in the queue for a chat.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"chat_id": chatIDProp},
				"required":   []string{"chat_id"},
			},
		},
		{
			Name:        "stop_playback",
			Description: "Stop voice chat playback and clear the queue for a chat.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"chat_id": chatIDProp},
				"required":   []string{"chat_id"},
			},
		},
		{
			Name:        "replay_track",
			Description: "Replay the current track from the beginning.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"chat_id": chatIDProp},
				"required":   []string{"chat_id"},
			},
		},
		{
			Name:        "seek_playback",
			Description: "Seek to a specific position in seconds (or relative offset) in the current track.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"chat_id": chatIDProp,
					"seconds": map[string]any{
						"type":        "integer",
						"description": "Target position in seconds",
					},
				},
				"required": []string{"chat_id", "seconds"},
			},
		},
		{
			Name:        "set_speed",
			Description: "Set playback speed multiplier (e.g. 0.5 to 2.0, 1.0 is normal).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"chat_id": chatIDProp,
					"speed": map[string]any{
						"type":        "number",
						"description": "Playback speed (0.5 - 2.0)",
					},
				},
				"required": []string{"chat_id", "speed"},
			},
		},
		{
			Name:        "mute_playback",
			Description: "Mute the assistant in the voice chat.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"chat_id": chatIDProp},
				"required":   []string{"chat_id"},
			},
		},
		{
			Name:        "unmute_playback",
			Description: "Unmute the assistant in the voice chat.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"chat_id": chatIDProp},
				"required":   []string{"chat_id"},
			},
		},
		{
			Name:        "set_loop",
			Description: "Set loop count for the current track (0 = off, >0 = repeat N times).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"chat_id": chatIDProp,
					"count": map[string]any{
						"type":        "integer",
						"description": "Loop count (0 to disable)",
					},
				},
				"required": []string{"chat_id", "count"},
			},
		},
		{
			Name:        "set_shuffle",
			Description: "Enable or disable queue shuffle for a chat.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"chat_id": chatIDProp,
					"enabled": map[string]any{"type": "boolean"},
				},
				"required": []string{"chat_id", "enabled"},
			},
		},
		{
			Name:        "set_autoplay",
			Description: "Enable or disable autoplay recommendations when the queue ends.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"chat_id": chatIDProp,
					"enabled": map[string]any{"type": "boolean"},
				},
				"required": []string{"chat_id", "enabled"},
			},
		},
		{
			Name:        "remove_track",
			Description: "Remove a track from the queue by 0-based index.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"chat_id": chatIDProp,
					"index":   map[string]any{"type": "integer"},
				},
				"required": []string{"chat_id", "index"},
			},
		},
		{
			Name:        "move_track",
			Description: "Move a track in the queue from one 0-based index to another.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"chat_id": chatIDProp,
					"from":    map[string]any{"type": "integer"},
					"to":      map[string]any{"type": "integer"},
				},
				"required": []string{"chat_id", "from", "to"},
			},
		},
		{
			Name:        "leave_chat",
			Description: "Stop playback and make the bot leave a Telegram group chat.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"chat_id": chatIDProp},
				"required":   []string{"chat_id"},
			},
		},
		{
			Name:        "bot_stats",
			Description: "Get bot runtime statistics (uptime, active rooms count).",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
}

func callTool(name string, args map[string]any) (string, bool) {
	switch name {
	case "list_active_chats":
		rooms := core.AllRooms()
		out := make([]map[string]any, 0, len(rooms))
		for cid, r := range rooms {
			if r == nil || r.Destroyed() {
				continue
			}
			title := ""
			if t := r.Track(); t != nil {
				title = t.Title
			}
			out = append(out, map[string]any{
				"chat_id":   cid,
				"active":    r.Active(),
				"paused":    r.Paused(),
				"track":     title,
				"queue_len": len(r.Queue()),
			})
		}
		return toJSON(out), false

	case "now_playing":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists || r.Destroyed() || r.Track() == nil {
			return "no active playback in this chat", true
		}
		t := r.Track()
		q := r.Queue()
		queueTitles := make([]string, 0, len(q))
		for _, qt := range q {
			queueTitles = append(queueTitles, qt.Title)
		}
		return toJSON(map[string]any{
			"chat_id":  chatID,
			"title":    t.Title,
			"duration": t.Duration,
			"position": r.Position(),
			"paused":   r.Paused(),
			"queue":    queueTitles,
		}), false

	case "play_song":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		query, _ := args["query"].(string)
		query = strings.TrimSpace(query)
		if query == "" {
			return "missing query", true
		}
		video, _ := args["video"].(bool)

		tracks, err := platforms.ResolveQuery(query, video)
		if err != nil || len(tracks) == 0 {
			return fmt.Sprintf("search failed: %v", err), true
		}
		t := tracks[0]
		t.Requester = "🤖 MCP Agent"

		r, exists := core.RoomFor(chatID)
		if !exists {
			cs, err := core.ChatStateFor(chatID)
			if err != nil {
				return fmt.Sprintf("failed to get chat state: %v", err), true
			}
			r = core.CreateRoom(chatID, cs.Assistant)
		}

		if r.Active() {
			r.AddTracks([]*state.Track{t})
			return toJSON(map[string]any{
				"status": "queued",
				"title":  t.Title,
				"id":     t.ID,
			}), false
		}

		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		path, err := platforms.Download(ctx, t, nil)
		if err != nil {
			return fmt.Sprintf("download failed: %v", err), true
		}
		if err := r.Play(t, path, true); err != nil {
			return fmt.Sprintf("play failed: %v", err), true
		}
		log.Infof("[MCP] Playing %q in chat %d", t.Title, chatID)
		return toJSON(map[string]any{
			"status": "playing",
			"title":  t.Title,
			"id":     t.ID,
		}), false

	case "pause_playback":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists || !r.Active() {
			return "no active playback in this chat", true
		}
		paused, err := r.Pause()
		if err != nil {
			return fmt.Sprintf("pause failed: %v", err), true
		}
		return toJSON(map[string]any{"paused": paused}), false

	case "resume_playback":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists || !r.Active() {
			return "no active playback in this chat", true
		}
		resumed, err := r.Resume()
		if err != nil {
			return fmt.Sprintf("resume failed: %v", err), true
		}
		return toJSON(map[string]any{"resumed": resumed}), false

	case "skip_track":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists || !r.Active() {
			return "no active playback in this chat", true
		}
		next := r.NextTrack()
		if next == nil {
			_ = r.Stop()
			core.DropRoom(chatID)
			return toJSON(map[string]any{"status": "stopped_queue_empty"}), false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		path, err := platforms.Download(ctx, next, nil)
		if err != nil {
			return fmt.Sprintf("download next failed: %v", err), true
		}
		if err := r.Play(next, path, true); err != nil {
			return fmt.Sprintf("play next failed: %v", err), true
		}
		return toJSON(map[string]any{"status": "skipped", "now_playing": next.Title}), false

	case "stop_playback":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists {
			return "no active room in this chat", true
		}
		if err := r.Stop(); err != nil {
			return fmt.Sprintf("stop failed: %v", err), true
		}
		core.DropRoom(chatID)
		return toJSON(map[string]any{"status": "stopped"}), false

	case "replay_track":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists || !r.Active() {
			return "no active playback in this chat", true
		}
		if err := r.Replay(); err != nil {
			return fmt.Sprintf("replay failed: %v", err), true
		}
		return toJSON(map[string]any{"status": "replaying"}), false

	case "seek_playback":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		sec, ok := getInt64Arg(args, "seconds")
		if !ok {
			return "missing or invalid seconds", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists || !r.Active() {
			return "no active playback in this chat", true
		}
		if err := r.Seek(int(sec)); err != nil {
			return fmt.Sprintf("seek failed: %v", err), true
		}
		return toJSON(map[string]any{"status": "seeked", "seconds": sec}), false

	case "set_speed":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		speed, ok := args["speed"].(float64)
		if !ok || speed <= 0 {
			return "missing or invalid speed", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists || !r.Active() {
			return "no active playback in this chat", true
		}
		if err := r.SetSpeed(speed); err != nil {
			return fmt.Sprintf("set_speed failed: %v", err), true
		}
		return toJSON(map[string]any{"status": "ok", "speed": speed}), false

	case "mute_playback":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists || !r.Active() {
			return "no active playback in this chat", true
		}
		muted, err := r.Mute()
		if err != nil {
			return fmt.Sprintf("mute failed: %v", err), true
		}
		return toJSON(map[string]any{"muted": muted}), false

	case "unmute_playback":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists || !r.Active() {
			return "no active playback in this chat", true
		}
		unmuted, err := r.Unmute()
		if err != nil {
			return fmt.Sprintf("unmute failed: %v", err), true
		}
		return toJSON(map[string]any{"unmuted": unmuted}), false

	case "set_loop":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		count, ok := getInt64Arg(args, "count")
		if !ok {
			return "missing or invalid count", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists {
			return "no active room in this chat", true
		}
		r.SetLoop(int(count))
		return toJSON(map[string]any{"loop": count}), false

	case "set_shuffle":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		enabled, _ := args["enabled"].(bool)
		r, exists := core.RoomFor(chatID)
		if !exists {
			return "no active room in this chat", true
		}
		r.SetShuffle(enabled)
		return toJSON(map[string]any{"shuffle": enabled}), false

	case "set_autoplay":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		enabled, _ := args["enabled"].(bool)
		r, exists := core.RoomFor(chatID)
		if !exists {
			return "no active room in this chat", true
		}
		r.SetAutoplay(enabled)
		return toJSON(map[string]any{"autoplay": enabled}), false

	case "remove_track":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		idx, ok := getInt64Arg(args, "index")
		if !ok {
			return "missing or invalid index", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists {
			return "no active room in this chat", true
		}
		r.RemoveTrack(int(idx))
		return toJSON(map[string]any{"removed_index": idx}), false

	case "move_track":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		from, ok := getInt64Arg(args, "from")
		if !ok {
			return "missing or invalid from", true
		}
		to, ok := getInt64Arg(args, "to")
		if !ok {
			return "missing or invalid to", true
		}
		r, exists := core.RoomFor(chatID)
		if !exists {
			return "no active room in this chat", true
		}
		r.MoveTrack(int(from), int(to))
		return toJSON(map[string]any{"moved_from": from, "to": to}), false

	case "leave_chat":
		chatID, ok := getInt64Arg(args, "chat_id")
		if !ok {
			return "missing or invalid chat_id", true
		}
		if r, exists := core.RoomFor(chatID); exists {
			_ = r.Stop()
			core.DropRoom(chatID)
		}
		if core.Bot != nil {
			if err := core.Bot.LeaveChat(chatID); err != nil {
				return fmt.Sprintf("leave_chat failed: %v", err), true
			}
		}
		return toJSON(map[string]any{"status": "left", "chat_id": chatID}), false

	case "bot_stats":
		rooms := core.AllRooms()
		return toJSON(map[string]any{
			"uptime":       time.Since(config.StartTime).Round(time.Second).String(),
			"active_rooms": len(rooms),
		}), false

	default:
		return "unknown tool: " + name, true
	}
}

func getInt64Arg(args map[string]any, key string) (int64, bool) {
	v, ok := args[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	default:
		return 0, false
	}
}

func toJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func writeRPC(w http.ResponseWriter, status int, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}
