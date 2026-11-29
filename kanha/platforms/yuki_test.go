package platforms

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	state "KanhaMusic/kanha/core/models"
)

func makeValidAudioPayload(size int) []byte {
	if size < yukiMinValidBytes+64 {
		size = yukiMinValidBytes + 64
	}
	buf := make([]byte, size)
	copy(buf[:4], []byte("ID3\x04"))
	return buf
}

func TestYukiDownloadPrimaryAndBackupFailover(t *testing.T) {
	tmpDir := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	t.Run("primary audio stream succeeds", func(t *testing.T) {
		var gotPath, gotKey, gotType, gotITag string
		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotKey = r.URL.Query().Get("key")
			gotType = r.URL.Query().Get("type")
			gotITag = r.URL.Query().Get("itag")
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(makeValidAudioPayload(20_000))
		}))
		defer primary.Close()

		var backupCalled atomic.Bool
		backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			backupCalled.Store(true)
			w.WriteHeader(http.StatusOK)
		}))
		defer backup.Close()

		y := NewYukiPlatform()
		y.primaryBaseURL = primary.URL
		y.backupBaseURL = backup.URL
		y.apiKey = "secret_key_123"

		track := &state.Track{
			ID:     "Zi_XLOBDo_Y",
			Title:  "Test Track",
			Source: PlatformYouTube,
		}
		path, err := y.Download(context.Background(), track, nil)
		if err != nil {
			t.Fatalf("Download() error = %v", err)
		}
		if backupCalled.Load() {
			t.Fatalf("backup should not be called when primary succeeds")
		}
		if gotPath != "/stream/Zi_XLOBDo_Y" || gotKey != "secret_key_123" || gotType != "audio" || gotITag != "" {
			t.Fatalf("unexpected request: path=%q key=%q type=%q itag=%q", gotPath, gotKey, gotType, gotITag)
		}
		if !strings.HasSuffix(path, filepath.Join("downloads", "audio_Zi_XLOBDo_Y.mp3")) {
			t.Fatalf("unexpected path: %s", path)
		}
		_ = os.Remove(path)
	})

	t.Run("primary fails over to backup audio stream", func(t *testing.T) {
		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"detail":"upstream error"}`))
		}))
		defer primary.Close()

		var backupHit atomic.Bool
		backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			backupHit.Store(true)
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(makeValidAudioPayload(20_000))
		}))
		defer backup.Close()

		y := NewYukiPlatform()
		y.primaryBaseURL = primary.URL
		y.backupBaseURL = backup.URL
		y.apiKey = "secret_key_123"

		track := &state.Track{
			ID:     "dQw4w9WgXcQ",
			Title:  "Failover Track",
			Source: PlatformYouTube,
		}
		path, err := y.Download(context.Background(), track, nil)
		if err != nil {
			t.Fatalf("expected backup failover to succeed, got: %v", err)
		}
		if !backupHit.Load() {
			t.Fatalf("expected backup server to be called")
		}
		_ = os.Remove(path)
	})

	t.Run("video stream passes type=video and optional itag", func(t *testing.T) {
		var gotType, gotITag string
		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotType = r.URL.Query().Get("type")
			gotITag = r.URL.Query().Get("itag")
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write(makeValidAudioPayload(20_000))
		}))
		defer primary.Close()

		y := NewYukiPlatform()
		y.primaryBaseURL = primary.URL
		y.apiKey = "secret_key_123"
		y.itag = "18"

		track := &state.Track{
			ID:     "vid12345678",
			Title:  "Video Track",
			Video:  true,
			Source: PlatformYouTube,
		}
		path, err := y.Download(context.Background(), track, nil)
		if err != nil {
			t.Fatalf("video Download() error = %v", err)
		}
		if gotType != "video" || gotITag != "18" {
			t.Fatalf("expected type=video itag=18, got type=%q itag=%q", gotType, gotITag)
		}
		if !strings.HasSuffix(path, ".mp4") {
			t.Fatalf("expected .mp4 path, got %s", path)
		}
		_ = os.Remove(path)
	})

	t.Run("error redacts API key and rejects HTML payload", func(t *testing.T) {
		primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body>Bad Gateway</body></html>"))
		}))
		defer primary.Close()

		y := NewYukiPlatform()
		y.primaryBaseURL = primary.URL
		y.apiKey = "super_secret_yuki_key"

		track := &state.Track{
			ID:     "bad12345678",
			Title:  "Bad Payload",
			Source: PlatformYouTube,
		}
		_, err := y.Download(context.Background(), track, nil)
		if err == nil {
			t.Fatalf("expected error for HTML response")
		}
		if strings.Contains(err.Error(), "super_secret_yuki_key") {
			t.Fatalf("API key leaked in error: %v", err)
		}
	})
}

func TestYukiSearchInfoLyricsAndSpotifyResolution(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{
						"id":        "Zi_XLOBDo_Y",
						"title":     "Billie Jean",
						"artist":    "Michael Jackson",
						"duration":  294,
						"thumbnail": "https://img.example.com/bj.jpg",
					},
				},
			})
		case "/info/Zi_XLOBDo_Y":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":        "Zi_XLOBDo_Y",
				"title":     "Billie Jean",
				"artist":    "Michael Jackson",
				"duration":  "4:54",
				"thumbnail": "https://img.example.com/bj.jpg",
			})
		case "/lyrics":
			if r.URL.Query().Get("q") != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"title": "Billie Jean",
					"plain": "She was more like a beauty queen...",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title":  r.URL.Query().Get("title"),
				"artist": r.URL.Query().Get("artist"),
				"plain":  "Billie Jean is not my lover",
				"synced": "[00:29.00]Billie Jean is not my lover",
			})
		case "/stream/Zi_XLOBDo_Y":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(makeValidAudioPayload(15_000))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	y := NewYukiPlatform()
	y.primaryBaseURL = srv.URL
	y.apiKey = "test_key_abc"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Search
	tracks, err := y.Search(ctx, "Billie Jean", false)
	if err != nil || len(tracks) != 1 {
		t.Fatalf("Search() failed: tracks=%v err=%v", tracks, err)
	}
	if tracks[0].ID != "Zi_XLOBDo_Y" || tracks[0].Duration != 294 || tracks[0].Source != PlatformYouTube {
		t.Fatalf("unexpected searched track: %+v", tracks[0])
	}

	// Info
	info, err := y.GetInfo(ctx, "Zi_XLOBDo_Y")
	if err != nil {
		t.Fatalf("GetInfo() error = %v", err)
	}
	if info.Title != "Billie Jean" || info.Duration != 294 {
		t.Fatalf("unexpected info: %+v", info)
	}

	// Lyrics by title + artist
	lyr, err := y.GetLyrics(ctx, "Billie Jean", "Michael Jackson")
	if err != nil {
		t.Fatalf("GetLyrics() error = %v", err)
	}
	if lyr.Plain == "" || lyr.Synced == "" {
		t.Fatalf("expected plain and synced lyrics, got %+v", lyr)
	}

	// Lyrics quick search
	qLyr, err := y.SearchLyrics(ctx, "Billie Jean")
	if err != nil || qLyr.Plain == "" {
		t.Fatalf("SearchLyrics() failed: %+v err=%v", qLyr, err)
	}

	// Spotify track resolution via Yuki /api/search -> /stream/{VIDEO_ID}
	tmpDir := t.TempDir()
	origWD, _ := os.Getwd()
	_ = os.Chdir(tmpDir)
	defer func() { _ = os.Chdir(origWD) }()

	spotifyTrack := &state.Track{
		ID:     "5ChkMS8OtdzJeqyybCc9R5",
		Title:  "Billie Jean - Michael Jackson",
		Source: PlatformSpotify,
	}
	dlPath, err := y.Download(ctx, spotifyTrack, nil)
	if err != nil {
		t.Fatalf("Spotify track Download() via Yuki failed: %v", err)
	}
	if !strings.Contains(dlPath, "5ChkMS8OtdzJeqyybCc9R5") {
		t.Fatalf("expected downloaded path to cache by Spotify track ID, got %s", dlPath)
	}
	_ = os.Remove(dlPath)
}
