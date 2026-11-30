package youtube

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	dbpkg "randomtube/internal/db"
)

type VideoItem struct {
	YoutubeID string
	Title     string
}

type Fetcher struct {
	apiKey string
	client *http.Client
	// BaseURL is the YouTube Data API base, overridable in tests.
	BaseURL string
}

const defaultBaseURL = "https://www.googleapis.com/youtube/v3"

func New(apiKey string) *Fetcher {
	return &Fetcher{apiKey: apiKey, client: &http.Client{}, BaseURL: defaultBaseURL}
}

type SourceType int

const (
	SourcePlaylist SourceType = iota
	SourceChannel
)

type Source struct {
	Type SourceType
	ID   string
	// VideoID is the seed video from a "watch?v=...&list=..." URL. It isn't
	// necessarily a member of the playlist (e.g. YouTube Mix playlists don't
	// list it), so it's fetched and imported separately alongside the playlist.
	VideoID string
}

var (
	rePlaylistID = regexp.MustCompile(`[?&]list=([A-Za-z0-9_-]+)`)
	reVideoID    = regexp.MustCompile(`[?&]v=([A-Za-z0-9_-]+)`)
	reChannelID  = regexp.MustCompile(`/channel/([A-Za-z0-9_-]+)`)
	reHandle     = regexp.MustCompile(`/@([A-Za-z0-9_.-]+)`)
	reUserPath   = regexp.MustCompile(`/user/([A-Za-z0-9_.-]+)`)
)

func ParseURL(rawURL string) (*Source, error) {
	if m := rePlaylistID.FindStringSubmatch(rawURL); m != nil {
		src := &Source{Type: SourcePlaylist, ID: m[1]}
		if vm := reVideoID.FindStringSubmatch(rawURL); vm != nil {
			src.VideoID = vm[1]
		}
		return src, nil
	}
	if m := reChannelID.FindStringSubmatch(rawURL); m != nil {
		return &Source{Type: SourceChannel, ID: m[1]}, nil
	}
	if m := reHandle.FindStringSubmatch(rawURL); m != nil {
		return &Source{Type: SourceChannel, ID: "@" + m[1]}, nil
	}
	if m := reUserPath.FindStringSubmatch(rawURL); m != nil {
		return &Source{Type: SourceChannel, ID: m[1]}, nil
	}
	// bare channel/handle
	rawURL = strings.TrimSpace(rawURL)
	if strings.HasPrefix(rawURL, "UC") && !strings.Contains(rawURL, "/") {
		return &Source{Type: SourceChannel, ID: rawURL}, nil
	}
	if strings.HasPrefix(rawURL, "PL") || strings.HasPrefix(rawURL, "UU") {
		return &Source{Type: SourcePlaylist, ID: rawURL}, nil
	}
	return nil, fmt.Errorf("cannot parse YouTube URL: %s", rawURL)
}

// maxMixItems caps imports from YouTube "Mix"/radio playlists (IDs prefixed
// with "RD"), which are algorithmically generated on the fly and have no
// fixed length, so the API would otherwise keep paging indefinitely.
const maxMixItems = 500

func (f *Fetcher) FetchAll(ctx context.Context, src *Source, onBatch func([]VideoItem)) (int, error) {
	_, total, err := f.FetchAllWithTitle(ctx, src, onBatch)
	return total, err
}

func (f *Fetcher) FetchAllWithTitle(ctx context.Context, src *Source, onBatch func([]VideoItem)) (string, int, error) {
	if src.Type == SourcePlaylist {
		isMix := strings.HasPrefix(src.ID, "RD")
		maxItems := 0
		var title string
		if isMix {
			maxItems = maxMixItems
		} else {
			title = f.fetchPlaylistTitle(ctx, src.ID)
		}

		var firstVideoTitle string
		wrappedOnBatch := func(batch []VideoItem) {
			if firstVideoTitle == "" && len(batch) > 0 {
				firstVideoTitle = batch[0].Title
			}
			onBatch(batch)
		}

		total, err := f.fetchPlaylist(ctx, src.ID, maxItems, wrappedOnBatch)
		if err != nil {
			// A "watch?v=...&list=..." URL can point at a playlist we have no
			// way to read via API key — e.g. YouTube's own per-user "Liked
			// videos" (list=LL) or "Watch later" (list=WL), which 404 as
			// playlistNotFound no matter who's asking. When that happens and
			// we still have the seed video from the URL, fall back to just
			// importing that one video instead of failing the whole import.
			if src.VideoID != "" && isPlaylistNotFound(err) {
				seedTitle, n, seedErr := f.fetchSeedVideo(ctx, src.VideoID, onBatch)
				if title == "" {
					title = seedTitle
				}
				return title, n, seedErr
			}
			return title, total, err
		}
		if src.VideoID != "" {
			seedTitle, n, err := f.fetchSeedVideo(ctx, src.VideoID, onBatch)
			total += n
			if isMix && seedTitle != "" {
				title = "Mix: " + seedTitle
			}
			if err != nil {
				return title, total, err
			}
		}
		if isMix && title == "" {
			if plTitle := f.fetchPlaylistTitle(ctx, src.ID); plTitle != "" {
				title = plTitle
			} else if firstVideoTitle != "" {
				title = "Mix: " + firstVideoTitle
			}
		}
		return title, total, nil
	}
	playlistID, channelTitle, err := f.channelUploadsPlaylist(ctx, src.ID)
	if err != nil {
		return "", 0, err
	}
	total, err := f.fetchPlaylist(ctx, playlistID, 0, onBatch)
	return channelTitle, total, err
}

// fetchSeedVideo fetches the "watch?v=..." video that accompanied a playlist
// URL and reports it through onBatch, same as a playlist item would be.
func (f *Fetcher) fetchSeedVideo(ctx context.Context, videoID string, onBatch func([]VideoItem)) (string, int, error) {
	titles, err := f.FetchVideosInfo(ctx, []string{videoID})
	if err != nil {
		return "", 0, err
	}
	title, ok := titles[videoID]
	if !ok {
		return "", 0, nil
	}
	onBatch([]VideoItem{{YoutubeID: videoID, Title: title}})
	return title, 1, nil
}

func (f *Fetcher) fetchPlaylistTitle(ctx context.Context, playlistID string) string {
	params := url.Values{
		"part":   {"snippet"},
		"id":     {playlistID},
		"key":    {f.apiKey},
		"fields": {"items/snippet/title"},
	}
	resp, err := f.get(ctx, f.BaseURL+"/playlists", params)
	if err != nil {
		return ""
	}
	var data struct {
		Items []struct {
			Snippet struct {
				Title string `json:"title"`
			} `json:"snippet"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp, &data); err != nil || len(data.Items) == 0 {
		return ""
	}
	return data.Items[0].Snippet.Title
}

// FetchVideosInfo looks up titles for the given YouTube video IDs and
// reports which ones actually exist (are public/not deleted). IDs that
// YouTube doesn't return — private, deleted, or invalid — are simply
// absent from the result map.
func (f *Fetcher) FetchVideosInfo(ctx context.Context, ids []string) (map[string]string, error) {
	titles := make(map[string]string, len(ids))

	const chunkSize = 50
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]

		params := url.Values{
			"part":   {"snippet"},
			"id":     {strings.Join(chunk, ",")},
			"key":    {f.apiKey},
			"fields": {"items(id,snippet/title)"},
		}
		resp, err := f.get(ctx, f.BaseURL+"/videos", params)
		if err != nil {
			return nil, err
		}

		var data struct {
			Items []struct {
				ID      string `json:"id"`
				Snippet struct {
					Title string `json:"title"`
				} `json:"snippet"`
			} `json:"items"`
		}
		if err := json.Unmarshal(resp, &data); err != nil {
			return nil, fmt.Errorf("parse videos response: %w", err)
		}
		for _, item := range data.Items {
			titles[item.ID] = item.Snippet.Title
		}
	}

	return titles, nil
}

func (f *Fetcher) channelUploadsPlaylist(ctx context.Context, channelID string) (string, string, error) {
	params := url.Values{
		"part":   {"snippet,contentDetails"},
		"key":    {f.apiKey},
		"fields": {"items(snippet/title,contentDetails/relatedPlaylists/uploads)"},
	}

	// handle @handle vs UCxxx
	if strings.HasPrefix(channelID, "@") {
		params.Set("forHandle", channelID[1:])
	} else if strings.HasPrefix(channelID, "UC") {
		params.Set("id", channelID)
	} else {
		params.Set("forUsername", channelID)
	}

	resp, err := f.get(ctx, f.BaseURL+"/channels", params)
	if err != nil {
		return "", "", err
	}

	var data struct {
		Items []struct {
			Snippet struct {
				Title string `json:"title"`
			} `json:"snippet"`
			ContentDetails struct {
				RelatedPlaylists struct {
					Uploads string `json:"uploads"`
				} `json:"relatedPlaylists"`
			} `json:"contentDetails"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp, &data); err != nil {
		return "", "", fmt.Errorf("parse channels response: %w", err)
	}
	if len(data.Items) == 0 {
		return "", "", fmt.Errorf("channel not found: %s", channelID)
	}
	return data.Items[0].ContentDetails.RelatedPlaylists.Uploads, data.Items[0].Snippet.Title, nil
}

func (f *Fetcher) fetchPlaylist(ctx context.Context, playlistID string, maxItems int, onBatch func([]VideoItem)) (int, error) {
	total := 0
	pageToken := ""
	seen := make(map[string]bool)

	for {
		params := url.Values{
			"part":       {"snippet"},
			"playlistId": {playlistID},
			"maxResults": {"50"},
			"key":        {f.apiKey},
			"fields":     {"nextPageToken,items/snippet(title,resourceId/videoId)"},
		}
		if pageToken != "" {
			params.Set("pageToken", pageToken)
		}

		resp, err := f.get(ctx, f.BaseURL+"/playlistItems", params)
		if err != nil {
			return total, err
		}

		var data struct {
			NextPageToken string `json:"nextPageToken"`
			Items         []struct {
				Snippet struct {
					Title      string `json:"title"`
					ResourceID struct {
						VideoID string `json:"videoId"`
					} `json:"resourceId"`
				} `json:"snippet"`
			} `json:"items"`
		}
		if err := json.Unmarshal(resp, &data); err != nil {
			return total, fmt.Errorf("parse playlist response: %w", err)
		}

		batch := make([]VideoItem, 0, len(data.Items))
		newInPage := 0
		for _, item := range data.Items {
			vid := item.Snippet.ResourceID.VideoID
			if vid == "" {
				continue
			}
			if !seen[vid] {
				seen[vid] = true
				newInPage++
			}
			batch = append(batch, VideoItem{
				YoutubeID: vid,
				Title:     item.Snippet.Title,
			})
		}
		if len(batch) > 0 {
			// playlistItems.list happily lists videos that are private, deleted,
			// or region-blocked (sometimes as literal "Deleted video" /
			// "Private video" placeholders); cross-check against videos.list so
			// we don't import things the embedded player can't actually play.
			ids := make([]string, len(batch))
			for i, v := range batch {
				ids[i] = v.YoutubeID
			}
			available, err := f.FetchVideosInfo(ctx, ids)
			if err != nil {
				return total, err
			}
			playable := batch[:0]
			for _, v := range batch {
				if _, ok := available[v.YoutubeID]; ok {
					playable = append(playable, v)
				}
			}
			if len(playable) > 0 {
				onBatch(playable)
				total += len(playable)
			}
		}

		if data.NextPageToken == "" {
			break
		}
		if maxItems > 0 && total >= maxItems {
			break
		}
		// A page with no new video IDs means we've looped back into
		// already-seen content (dynamic/"Mix" playlists never end and
		// cycle through the same videos), so stop paging.
		if len(data.Items) > 0 && newInPage == 0 {
			break
		}
		pageToken = data.NextPageToken

		select {
		case <-ctx.Done():
			return total, ctx.Err()
		default:
		}
	}
	return total, nil
}

// apiError is returned by get for a non-200 YouTube API response, keeping
// the status code around so callers can react to specific failures (e.g.
// playlistNotFound) instead of matching on the error string.
type apiError struct {
	status int
	body   []byte
}

func (e *apiError) Error() string {
	return fmt.Sprintf("youtube API %d: %s", e.status, e.body)
}

// isPlaylistNotFound reports whether err is YouTube's 404 for a playlistId
// it can't resolve (deleted, or one only accessible to its owner, like the
// built-in "Liked videos"/"Watch later" playlists).
func isPlaylistNotFound(err error) bool {
	var ae *apiError
	if !errors.As(err, &ae) {
		return false
	}
	return ae.status == http.StatusNotFound && strings.Contains(string(ae.body), "playlistNotFound")
}

func (f *Fetcher) get(ctx context.Context, endpoint string, params url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &apiError{status: resp.StatusCode, body: body}
	}
	return body, nil
}

func RunImport(ctx context.Context, database *sql.DB, fetcher *Fetcher, jobID int64, rawURL string, categoryID *int64) {
	if err := dbpkg.SetImportJobRunning(database, jobID); err != nil {
		return
	}

	src, err := ParseURL(rawURL)
	if err != nil {
		_ = dbpkg.FinishImportJob(database, jobID, err.Error())
		return
	}

	imported := 0
	title, _, fetchErr := fetcher.FetchAllWithTitle(ctx, src, func(batch []VideoItem) {
		for _, item := range batch {
			_ = dbpkg.UpsertVideo(database, item.YoutubeID, item.Title, categoryID)
			imported++
		}
		_ = dbpkg.UpdateImportJobProgress(database, jobID, 0, imported)
	})
	if title != "" {
		_ = dbpkg.UpdateImportJobTitle(database, jobID, title)
	}

	errMsg := ""
	if fetchErr != nil {
		errMsg = fetchErr.Error()
	}
	_ = dbpkg.UpdateImportJobProgress(database, jobID, imported, imported)
	_ = dbpkg.FinishImportJob(database, jobID, errMsg)
}
