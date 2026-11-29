/*
 * Yuki Music API platform integration for KanhaMusic.
 *
 * Stream endpoints:
 *   Primary Audio: https://music.yukiapi.site/stream/{VIDEO_ID}?key={YOUR_KEY}&type=audio
 *   Backup Audio:  https://play.yukiapi.site/stream/{VIDEO_ID}?key={YOUR_KEY}&type=audio
 *   Direct Video:  https://music.yukiapi.site/stream/{VIDEO_ID}?key={YOUR_KEY}&type=video
 *
 * Search, Lyrics & Info endpoints:
 *   YouTube Music Search: https://music.yukiapi.site/api/search?q={QUERY}&key={YOUR_KEY}
 *   Synced & Plain Lyrics: https://music.yukiapi.site/lyrics?title={TITLE}&artist={ARTIST}&key={YOUR_KEY}
 *   Quick Lyrics Search:  https://music.yukiapi.site/lyrics?q={QUERY}&key={YOUR_KEY}
 *   Track Metadata & Info: https://music.yukiapi.site/info/{VIDEO_ID}?key={YOUR_KEY}
 */

package platforms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"KanhaMusic/config"
	state "KanhaMusic/kanha/core/models"
	"KanhaMusic/kanha/logger"

	td "github.com/Kanha/Meow"
)

const (
	// PlatformYuki identifies the Yuki Music API platform provider.
	PlatformYuki state.PlatformName = "Yuki"

	defaultYukiPrimaryURL = "https://music.yukiapi.site"
	defaultYukiBackupURL  = "https://play.yukiapi.site"

	yukiAPITimeout    = 15 * time.Second
	yukiAudioTimeout  = 300 * time.Second
	yukiVideoTimeout  = 600 * time.Second
	yukiHeaderTimeout = 10 * time.Second

	yukiMinValidBytes  = 10_000
	yukiMaxJSONBytes   = 4 << 20 // 4 MB
	yukiMaxErrorBytes  = 4096
	yukiBrowserUserUA  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36"
	yukiYouTubeBaseURL = "https://www.youtube.com/watch?v="
)

var yukiYouTubeIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

// YukiPlatform implements state.Platform and exposes Yuki Music API search,
// track metadata, lyrics, and high-availability primary/backup stream download.
type YukiPlatform struct {
	apiClient      *http.Client
	streamClient   *http.Client
	primaryBaseURL string
	backupBaseURL  string
	apiKey         string
	itag           string
}

// YukiTrackInfo represents metadata returned by GET /info/{VIDEO_ID}.
type YukiTrackInfo struct {
	ID        string       `json:"id"`
	Title     string       `json:"title"`
	Artist    string       `json:"artist"`
	Duration  int          `json:"duration"`
	Thumbnail string       `json:"thumbnail"`
	URL       string       `json:"url"`
	Formats   []YukiFormat `json:"formats,omitempty"`
}

// YukiFormat describes an optional stream format from GET /info/{VIDEO_ID}.
type YukiFormat struct {
	ITag     string `json:"itag"`
	MimeType string `json:"mime_type"`
	Quality  string `json:"quality"`
	URL      string `json:"url"`
}

// YukiLyricLine represents one timestamped line in synced lyrics.
type YukiLyricLine struct {
	Time string `json:"time"`
	Text string `json:"text"`
}

// YukiLyrics holds plain and synced lyrics returned by GET /lyrics.
type YukiLyrics struct {
	Title  string          `json:"title"`
	Artist string          `json:"artist"`
	Plain  string          `json:"plain"`
	Synced string          `json:"synced"`
	Lines  []YukiLyricLine `json:"lines,omitempty"`
}

func init() {
	Register(NewYukiPlatform())
}

// NewYukiPlatform creates a YukiPlatform configured with isolated HTTP clients.
func NewYukiPlatform() *YukiPlatform {
	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: yukiHeaderTimeout,
		IdleConnTimeout:       90 * time.Second,
	}

	return &YukiPlatform{
		apiClient: &http.Client{
			Timeout: yukiAPITimeout,
		},
		streamClient: &http.Client{
			Timeout:   0, // Controlled per-request by context + ResponseHeaderTimeout.
			Transport: transport,
		},
	}
}

func (y *YukiPlatform) Name() state.PlatformName { return PlatformYuki }
func (y *YukiPlatform) Priority() int            { return 85 }

func (y *YukiPlatform) CanGet(_ string) bool { return false }

func (y *YukiPlatform) Get(query string, video bool) ([]*state.Track, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, errors.New("yuki: empty query")
	}
	if !y.isConfigured() {
		return nil, errors.New("yuki: API key is not configured")
	}

	ctx, cancel := context.WithTimeout(context.Background(), yukiAPITimeout)
	defer cancel()

	return y.Search(ctx, q, video)
}

// CanDownload reports whether Yuki can download tracks for the given source.
func (y *YukiPlatform) CanDownload(source state.PlatformName) bool {
	if !y.isConfigured() {
		return false
	}
	switch source {
	case PlatformYouTube, PlatformYuki, PlatformSpotify, PlatformDeezer:
		return true
	default:
		return false
	}
}

// Download fetches the audio or video stream for track using Yuki's primary
// stream endpoint and automatically fails over to the backup stream endpoint.
func (y *YukiPlatform) Download(
	ctx context.Context,
	track *state.Track,
	_ *td.Message,
) (string, error) {
	if track == nil {
		return "", errors.New("yuki: nil track")
	}

	apiKey := y.getAPIKey()
	if apiKey == "" {
		return "", errors.New("yuki: API key is not configured")
	}

	endpoints := y.streamBaseURLs()
	if len(endpoints) == 0 {
		return "", errors.New("yuki: no stream endpoint configured")
	}

	if strings.ContainsAny(track.ID, `/\`) || track.ID == "." || track.ID == ".." {
		return "", errors.New("yuki: invalid track ID")
	}

	if p := findFile(track); p != "" {
		logger.Debug("Yuki: cache hit " + p)
		return p, nil
	}

	mediaType, ext, timeout := "audio", ".mp3", yukiAudioTimeout
	if track.Video {
		mediaType, ext, timeout = "video", ".mp4", yukiVideoTimeout
	}

	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	videoID, err := y.resolveVideoID(dctx, track)
	if err != nil {
		return "", err
	}

	path := getPath(track, ext)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", fmt.Errorf("yuki: create download directory: %w", err)
	}

	itag := y.getITag()
	var errs []string
	for i, baseURL := range endpoints {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}

		streamURL, buildErr := buildYukiStreamURL(baseURL, videoID, apiKey, mediaType, itag)
		if buildErr != nil {
			errs = append(errs, buildErr.Error())
			continue
		}

		role := "primary"
		if i > 0 {
			role = "backup"
		}

		logger.Debugf("Yuki: downloading %s stream (%s) for %s", mediaType, role, videoID)
		if err := y.downloadFromURL(dctx, streamURL, path, apiKey); err != nil {
			if isDownloadCancelled(err) && ctx.Err() != nil {
				return "", ctx.Err()
			}
			errMsg := sanitizeAPIError(err, apiKey).Error()
			errs = append(errs, fmt.Sprintf("%s (%s): %s", role, baseURL, errMsg))
			if i+1 < len(endpoints) {
				logger.Warnf("Yuki: %s stream failed for %s (%s); failing over to backup", role, videoID, errMsg)
			}
			continue
		}

		logger.Infof("Yuki: %s stream download completed (%s) -> %s", mediaType, role, path)
		return path, nil
	}

	return "", sanitizeAPIError(
		fmt.Errorf("yuki: all stream endpoints failed: %s", strings.Join(errs, "; ")),
		apiKey,
	)
}

// Search queries Yuki's YouTube Music Search endpoint (/api/search?q=...&key=...).
func (y *YukiPlatform) Search(ctx context.Context, query string, video bool) ([]*state.Track, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, errors.New("yuki: empty search query")
	}
	apiKey := y.getAPIKey()
	if apiKey == "" {
		return nil, errors.New("yuki: API key is not configured")
	}

	primary := y.getPrimaryURL()
	if primary == "" {
		return nil, errors.New("yuki: primary API URL is not configured")
	}

	endpoint, err := buildYukiQueryURL(primary+"/api/search", map[string]string{
		"q":   q,
		"key": apiKey,
	})
	if err != nil {
		return nil, err
	}

	payload, err := y.getJSON(ctx, endpoint, apiKey)
	if err != nil {
		return nil, fmt.Errorf("yuki search failed: %w", err)
	}

	tracks := parseYukiSearchTracks(payload, video)
	if len(tracks) == 0 {
		return nil, errors.New("yuki search returned no tracks")
	}
	return tracks, nil
}

// GetInfo fetches track metadata and format info from /info/{VIDEO_ID}?key=....
func (y *YukiPlatform) GetInfo(ctx context.Context, videoID string) (*YukiTrackInfo, error) {
	vid := strings.TrimSpace(videoID)
	if vid == "" {
		return nil, errors.New("yuki: empty video id")
	}
	apiKey := y.getAPIKey()
	if apiKey == "" {
		return nil, errors.New("yuki: API key is not configured")
	}
	primary := y.getPrimaryURL()
	if primary == "" {
		return nil, errors.New("yuki: primary API URL is not configured")
	}

	endpoint, err := buildYukiQueryURL(
		primary+"/info/"+url.PathEscape(vid),
		map[string]string{"key": apiKey},
	)
	if err != nil {
		return nil, err
	}

	payload, err := y.getJSON(ctx, endpoint, apiKey)
	if err != nil {
		return nil, fmt.Errorf("yuki info failed: %w", err)
	}

	info := parseYukiTrackInfo(payload, vid)
	if info == nil || (info.Title == "" && info.ID == "") {
		return nil, errors.New("yuki info returned empty metadata")
	}
	return info, nil
}

// GetLyrics fetches synced and plain lyrics via /lyrics?title=...&artist=...&key=....
func (y *YukiPlatform) GetLyrics(ctx context.Context, title, artist string) (*YukiLyrics, error) {
	t := strings.TrimSpace(title)
	a := strings.TrimSpace(artist)
	if t == "" && a == "" {
		return nil, errors.New("yuki: empty lyrics title and artist")
	}

	params := make(map[string]string)
	if t != "" {
		params["title"] = t
	}
	if a != "" {
		params["artist"] = a
	}
	return y.fetchLyrics(ctx, params)
}

// SearchLyrics fetches lyrics via quick search /lyrics?q={QUERY}&key=....
func (y *YukiPlatform) SearchLyrics(ctx context.Context, query string) (*YukiLyrics, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, errors.New("yuki: empty lyrics query")
	}
	return y.fetchLyrics(ctx, map[string]string{"q": q})
}

func (y *YukiPlatform) fetchLyrics(ctx context.Context, params map[string]string) (*YukiLyrics, error) {
	apiKey := y.getAPIKey()
	if apiKey == "" {
		return nil, errors.New("yuki: API key is not configured")
	}
	primary := y.getPrimaryURL()
	if primary == "" {
		return nil, errors.New("yuki: primary API URL is not configured")
	}

	params["key"] = apiKey
	endpoint, err := buildYukiQueryURL(primary+"/lyrics", params)
	if err != nil {
		return nil, err
	}

	payload, err := y.getJSON(ctx, endpoint, apiKey)
	if err != nil {
		return nil, fmt.Errorf("yuki lyrics failed: %w", err)
	}

	lyrics := parseYukiLyrics(payload)
	if lyrics == nil || (lyrics.Plain == "" && lyrics.Synced == "" && len(lyrics.Lines) == 0) {
		return nil, errors.New("yuki lyrics not found")
	}
	return lyrics, nil
}

// ToTrack converts YukiTrackInfo into a standard *state.Track.
func (info *YukiTrackInfo) ToTrack(video bool) *state.Track {
	if info == nil || info.ID == "" {
		return nil
	}
	trackURL := info.URL
	if trackURL == "" {
		trackURL = yukiYouTubeBaseURL + info.ID
	}
	return &state.Track{
		ID:       info.ID,
		Title:    info.Title,
		Artist:   info.Artist,
		Duration: info.Duration,
		Artwork:  info.Thumbnail,
		URL:      trackURL,
		Video:    video,
		Source:   PlatformYouTube,
	}
}

func (y *YukiPlatform) isConfigured() bool {
	return y.getAPIKey() != "" && len(y.streamBaseURLs()) > 0
}

func (y *YukiPlatform) getAPIKey() string {
	if strings.TrimSpace(y.apiKey) != "" {
		return strings.TrimSpace(y.apiKey)
	}
	return strings.TrimSpace(config.YukiAPIKey)
}

func (y *YukiPlatform) getPrimaryURL() string {
	base := strings.TrimSpace(y.primaryBaseURL)
	if base == "" {
		base = strings.TrimSpace(config.YukiAPIURL)
	}
	if base == "" {
		base = defaultYukiPrimaryURL
	}
	return strings.TrimRight(base, "/")
}

func (y *YukiPlatform) getBackupURL() string {
	if strings.TrimSpace(y.backupBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(y.backupBaseURL), "/")
	}
	// If the caller overrode primaryBaseURL (e.g. in tests) without setting
	// backupBaseURL, do not leak requests to the global config backup URL.
	if strings.TrimSpace(y.primaryBaseURL) != "" {
		return ""
	}
	base := strings.TrimSpace(config.YukiBackupURL)
	if base == "" {
		base = defaultYukiBackupURL
	}
	return strings.TrimRight(base, "/")
}

func (y *YukiPlatform) getITag() string {
	if strings.TrimSpace(y.itag) != "" {
		return strings.TrimSpace(y.itag)
	}
	return strings.TrimSpace(config.YukiITag)
}

func (y *YukiPlatform) streamBaseURLs() []string {
	primary := y.getPrimaryURL()
	backup := y.getBackupURL()

	var urls []string
	if primary != "" {
		urls = append(urls, primary)
	}
	if backup != "" && !strings.EqualFold(backup, primary) {
		urls = append(urls, backup)
	}
	return urls
}

func (y *YukiPlatform) resolveVideoID(ctx context.Context, track *state.Track) (string, error) {
	if track.Source == PlatformYouTube || track.Source == PlatformYuki {
		if yukiYouTubeIDRe.MatchString(track.ID) {
			return track.ID, nil
		}
		if vid := extractYouTubeIDFromURL(track.URL); vid != "" {
			return vid, nil
		}
		if strings.TrimSpace(track.ID) != "" {
			return track.ID, nil
		}
	}

	// For non-YouTube tracks (Spotify, Deezer), resolve to a matching YouTube video ID.
	query := strings.TrimSpace(track.Title)
	if artist := strings.TrimSpace(track.Artist); artist != "" &&
		!strings.Contains(strings.ToLower(query), strings.ToLower(artist)) {
		query = strings.TrimSpace(query + " " + artist)
	}
	if query == "" {
		return "", errors.New("yuki: missing video id and title")
	}

	if tracks, err := y.Search(ctx, query, track.Video); err == nil && len(tracks) > 0 && tracks[0].ID != "" {
		return tracks[0].ID, nil
	}

	if ytRaw, ok := GetPlatform(PlatformYouTube); ok {
		if yt, ok := ytRaw.(*YouTubePlatform); ok {
			if tracks, err := yt.VideoSearch(query, true); err == nil && len(tracks) > 0 && tracks[0].ID != "" {
				return tracks[0].ID, nil
			}
		}
	}

	return "", fmt.Errorf("yuki: could not resolve YouTube video id for %q", track.Title)
}

func (y *YukiPlatform) downloadFromURL(
	ctx context.Context,
	streamURL string,
	destPath string,
	apiKey string,
) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return sanitizeAPIError(fmt.Errorf("create request failed: %w", err), apiKey)
	}
	req.Header.Set("User-Agent", yukiBrowserUserUA)
	req.Header.Set("Accept", "*/*")

	client := y.streamClient
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := client.Do(req)
	if err != nil {
		if isDownloadCancelled(err) {
			return err
		}
		return sanitizeAPIError(fmt.Errorf("request failed: %w", err), apiKey)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := readYukiErrorBody(resp.Body)
		if msg != "" {
			return sanitizeAPIError(fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg), apiKey)
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") ||
		strings.Contains(ct, "text/json") ||
		strings.Contains(ct, "text/html") ||
		strings.Contains(ct, "text/plain") {
		msg := readYukiErrorBody(resp.Body)
		if msg != "" {
			return sanitizeAPIError(fmt.Errorf("non-media content-type %s: %s", ct, msg), apiKey)
		}
		return fmt.Errorf("non-media content-type: %s", ct)
	}

	partPath := destPath + ".part"
	_ = os.Remove(partPath)

	if err := saveYukiBody(resp.Body, partPath); err != nil {
		_ = os.Remove(partPath)
		if isDownloadCancelled(err) {
			return err
		}
		return sanitizeAPIError(err, apiKey)
	}

	if err := validateYukiMediaFile(partPath); err != nil {
		_ = os.Remove(partPath)
		return err
	}

	if err := os.Rename(partPath, destPath); err != nil {
		_ = os.Remove(partPath)
		return fmt.Errorf("finalize file failed: %w", err)
	}

	return nil
}

func (y *YukiPlatform) getJSON(ctx context.Context, rawURL, apiKey string) (any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, sanitizeAPIError(fmt.Errorf("create request failed: %w", err), apiKey)
	}
	req.Header.Set("User-Agent", yukiBrowserUserUA)
	req.Header.Set("Accept", "application/json")

	client := y.apiClient
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, sanitizeAPIError(err, apiKey)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := readYukiErrorBody(resp.Body)
		if msg != "" {
			return nil, sanitizeAPIError(fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg), apiKey)
		}
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, yukiMaxJSONBytes))
	if err != nil {
		return nil, sanitizeAPIError(err, apiKey)
	}

	var payload any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("invalid JSON response: %w", err)
	}
	return payload, nil
}

func buildYukiStreamURL(baseURL, videoID, apiKey, mediaType, itag string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return "", errors.New("empty stream base URL")
	}
	params := map[string]string{
		"key": apiKey,
	}
	if mediaType != "" {
		params["type"] = mediaType
	}
	if itag != "" {
		params["itag"] = itag
	}
	return buildYukiQueryURL(base+"/stream/"+url.PathEscape(videoID), params)
}

func buildYukiQueryURL(endpoint string, params map[string]string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("invalid yuki endpoint URL: %w", err)
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func saveYukiBody(reader io.Reader, path string) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create output file: %w", err)
	}
	_, copyErr := io.Copy(f, reader)
	closeErr := f.Close()
	if copyErr != nil {
		return fmt.Errorf("stream read failed: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close output file: %w", closeErr)
	}
	return nil
}

func validateYukiMediaFile(path string) error {
	info, err := os.Stat(path)
	if err != nil || info.Size() < yukiMinValidBytes {
		return errors.New("yuki returned an invalid or empty file")
	}

	f, err := os.Open(path)
	if err == nil {
		buf := make([]byte, 512)
		n, _ := f.Read(buf)
		_ = f.Close()
		if n > 0 {
			lower := strings.ToLower(string(buf[:n]))
			if strings.Contains(lower, "<html") ||
				strings.Contains(lower, "<!doctype") ||
				strings.Contains(lower, "{\"detail\"") ||
				strings.Contains(lower, "{\"error\"") {
				return errors.New("yuki returned an HTML or JSON error payload instead of media")
			}
		}
	}
	return nil
}

func readYukiErrorBody(r io.Reader) string {
	data, err := io.ReadAll(io.LimitReader(r, yukiMaxErrorBytes))
	if err != nil || len(data) == 0 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(data, &obj) == nil {
		for _, k := range []string{"detail", "error", "message", "msg"} {
			if s := strings.TrimSpace(safeStr(obj[k])); s != "" {
				return s
			}
		}
	}
	return strings.TrimSpace(string(data))
}

func extractYouTubeIDFromURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	if m := videoIDRe1.FindStringSubmatch(rawURL); len(m) > 1 {
		return m[1]
	}
	if m := videoIDRe2.FindStringSubmatch(rawURL); len(m) > 1 {
		return m[1]
	}
	return ""
}

func parseYukiSearchTracks(payload any, video bool) []*state.Track {
	items := extractYukiItemSlice(payload)
	if len(items) == 0 {
		return nil
	}

	var tracks []*state.Track
	for _, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		info := parseYukiTrackMap(m, "")
		if info == nil || info.ID == "" || info.Title == "" {
			continue
		}
		tracks = append(tracks, info.ToTrack(video))
	}
	return tracks
}

func extractYukiItemSlice(payload any) []any {
	switch v := payload.(type) {
	case []any:
		return v
	case map[string]any:
		for _, key := range []string{"results", "tracks", "items", "videos", "songs", "data"} {
			if arr, ok := v[key].([]any); ok {
				return arr
			}
		}
		if nested, ok := v["data"].(map[string]any); ok {
			return extractYukiItemSlice(nested)
		}
	}
	return nil
}

func parseYukiTrackInfo(payload any, fallbackID string) *YukiTrackInfo {
	m, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	for _, wrapper := range []string{"data", "result", "track", "info", "video"} {
		if inner, ok := m[wrapper].(map[string]any); ok {
			m = inner
			break
		}
	}
	return parseYukiTrackMap(m, fallbackID)
}

func parseYukiTrackMap(m map[string]any, fallbackID string) *YukiTrackInfo {
	if m == nil {
		return nil
	}

	id := yukiStrField(m, "id", "video_id", "videoId", "vid")
	if id == "" {
		id = extractYouTubeIDFromURL(yukiStrField(m, "url", "webpage_url", "link"))
	}
	if id == "" {
		id = fallbackID
	}

	title := yukiStrField(m, "title", "name")
	artist := yukiStrField(m, "artist", "artists_text", "author", "channel", "uploader")
	if artist == "" {
		artist = parseYukiArtists(m["artists"])
	}

	dur := parseYukiDuration(m)
	thumb := yukiStrField(m, "thumbnail", "artwork", "thumb", "cover", "image")
	if thumb == "" {
		thumb = getThumbnailURL(map[string]any{"thumbnail": map[string]any{"thumbnails": m["thumbnails"]}})
	}
	if thumb == "" {
		if arr, ok := m["thumbnails"].([]any); ok && len(arr) > 0 {
			if last, ok := arr[len(arr)-1].(map[string]any); ok {
				thumb = yukiStrField(last, "url")
			}
		}
	}

	trackURL := yukiStrField(m, "url", "webpage_url", "link")
	if trackURL == "" && id != "" {
		trackURL = yukiYouTubeBaseURL + id
	}

	var formats []YukiFormat
	if rawFormats, ok := m["formats"].([]any); ok {
		for _, rf := range rawFormats {
			fm, ok := rf.(map[string]any)
			if !ok {
				continue
			}
			formats = append(formats, YukiFormat{
				ITag:     yukiAnyStr(fm["itag"]),
				MimeType: yukiStrField(fm, "mime_type", "mimeType", "ext"),
				Quality:  yukiStrField(fm, "quality", "qualityLabel", "abr"),
				URL:      yukiStrField(fm, "url"),
			})
		}
	}

	return &YukiTrackInfo{
		ID:        id,
		Title:     title,
		Artist:    artist,
		Duration:  dur,
		Thumbnail: thumb,
		URL:       trackURL,
		Formats:   formats,
	}
}

func parseYukiLyrics(payload any) *YukiLyrics {
	m, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	if inner, ok := m["data"].(map[string]any); ok {
		m = inner
	}

	res := &YukiLyrics{
		Title:  yukiStrField(m, "title", "track", "name"),
		Artist: yukiStrField(m, "artist", "author"),
		Plain:  yukiStrField(m, "plain", "plain_lyrics", "plainLyrics", "lyrics", "text"),
		Synced: yukiStrField(m, "synced", "synced_lyrics", "syncedLyrics", "lrc"),
	}

	if rawLines, ok := m["lines"].([]any); ok {
		for _, rl := range rawLines {
			lm, ok := rl.(map[string]any)
			if !ok {
				continue
			}
			text := yukiStrField(lm, "text", "line", "words", "lyric")
			ts := yukiAnyStr(lm["time"])
			if ts == "" {
				ts = yukiAnyStr(lm["timestamp"])
			}
			if ts == "" {
				ts = yukiAnyStr(lm["startTimeMs"])
			}
			if text != "" || ts != "" {
				res.Lines = append(res.Lines, YukiLyricLine{Time: ts, Text: text})
			}
		}
	}
	return res
}

func parseYukiArtists(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case []any:
		var names []string
		for _, item := range val {
			switch a := item.(type) {
			case string:
				if s := strings.TrimSpace(a); s != "" {
					names = append(names, s)
				}
			case map[string]any:
				if s := yukiStrField(a, "name", "title"); s != "" {
					names = append(names, s)
				}
			}
		}
		return strings.Join(names, ", ")
	}
	return ""
}

func parseYukiDuration(m map[string]any) int {
	for _, key := range []string{"duration_seconds", "durationSeconds", "lengthSeconds", "duration"} {
		v, exists := m[key]
		if !exists || v == nil {
			continue
		}
		switch val := v.(type) {
		case float64:
			if val > 0 {
				return int(val)
			}
		case int:
			if val > 0 {
				return val
			}
		case string:
			s := strings.TrimSpace(val)
			if s == "" {
				continue
			}
			if strings.Contains(s, ":") {
				if d := parseDuration(s); d > 0 {
					return d
				}
			}
			if n, err := strconv.Atoi(s); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func yukiStrField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(safeStr(m[k])); s != "" {
			return s
		}
	}
	return ""
}

func yukiAnyStr(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	}
	return ""
}
