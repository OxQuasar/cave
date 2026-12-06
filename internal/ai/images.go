package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const commonsAPI = "https://commons.wikimedia.org/w/api.php"

var commonsClient = &http.Client{
	Timeout: 8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type imageMatch struct {
	Title   string `json:"title"`
	URL     string `json:"image_url"`
	Source  string `json:"source_url"`
	License string `json:"license"`
}

type imageSearch func(context.Context, string) ([]imageMatch, error)

func searchCommons(ctx context.Context, query string, client *http.Client) ([]imageMatch, error) {
	// Only search keywords go to Commons. Neither the model nor the response
	// controls the endpoint, and the production client never follows redirects.
	params := url.Values{
		"action": {"query"}, "format": {"json"}, "formatversion": {"2"},
		"generator": {"search"}, "gsrsearch": {"filetype:bitmap " + query},
		"gsrnamespace": {"6"}, "gsrlimit": {"20"},
		"prop": {"imageinfo"}, "iiprop": {"url|mime|extmetadata"},
		"iiextmetadatafilter": {"LicenseShortName"}, "iiurlwidth": {"1280"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, commonsAPI+"?"+params.Encode(), nil)
	if err != nil {
		return nil, errors.New("could not build the image search request")
	}
	req.Header.Set("User-Agent", "Cave/1.0 (https://github.com/OxQuasar/cave)")
	req.Header.Set("Accept", "application/json")
	unavailable := errors.New("Wikimedia Commons image search is unavailable; try again or use a direct image URL")
	resp, err := client.Do(req)
	if err != nil {
		return nil, unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, unavailable
	}
	const maxResponse = 256 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse {
		return nil, unavailable
	}
	type page struct {
		Title     string
		Index     int
		ImageInfo []struct {
			ThumbURL, URL, DescriptionURL, Mime string
			ExtMetadata                         struct{ LicenseShortName struct{ Value string } }
		}
	}
	var data struct {
		Error json.RawMessage
		Query struct{ Pages []page }
	}
	if json.Unmarshal(body, &data) != nil || len(data.Error) != 0 {
		return nil, unavailable
	}
	pages := data.Query.Pages
	slices.SortStableFunc(pages, func(a, b page) int { return a.Index - b.Index })
	matches := make([]imageMatch, 0, 5)
	for _, page := range pages {
		if len(page.ImageInfo) == 0 || len(page.Title) > 512 {
			continue
		}
		info := page.ImageInfo[0]
		switch info.Mime {
		case "image/jpeg", "image/png", "image/gif", "image/webp":
		default:
			continue
		}
		license := info.ExtMetadata.LicenseShortName.Value
		// Keep the MVP to Commons results identified as public domain or CC0.
		if license != "Public domain" && license != "CC0" {
			continue
		}
		asset := info.ThumbURL
		if asset == "" {
			asset = info.URL
		}
		if !commonsURL(asset, "upload.wikimedia.org", "thumb.wikimedia.org") || !commonsURL(info.DescriptionURL, "commons.wikimedia.org") {
			continue
		}
		matches = append(matches, imageMatch{strings.TrimPrefix(page.Title, "File:"), asset, info.DescriptionURL, license})
		if len(matches) == cap(matches) {
			break
		}
	}
	return matches, nil
}

func commonsURL(raw string, hosts ...string) bool {
	u, err := url.Parse(raw)
	return err == nil && len(raw) <= 2048 && u.Scheme == "https" && u.User == nil &&
		u.Path != "" && u.Fragment == "" && slices.Contains(hosts, u.Host)
}
