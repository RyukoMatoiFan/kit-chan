package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type webSearch struct {
	client    *http.Client
	ddg, wiki string
}

var errSearchUnavailable = errors.New("search unavailable")
var errNoSearchResults = errors.New("no search results")

func (s webSearch) fetch(ctx context.Context, endpoint string, params url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Kit-chan/1.0 (desktop assistant)")
	client := http.Client{Timeout: 8 * time.Second}
	if s.client != nil {
		client = *s.client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errSearchUnavailable
	}
	return io.ReadAll(io.LimitReader(res.Body, 128<<10))
}

var (
	ddgTitle   = regexp.MustCompile("(?is)<a\\b([^>]*\\b(?:result__a|result-link)\\b[^>]*)>(.*?)</a>")
	ddgHref    = regexp.MustCompile("(?i)\\bhref\\s*=\\s*[\"']([^\"']+)[\"']")
	ddgSnippet = regexp.MustCompile("(?is)<(?:a|td|div)\\b[^>]*\\b(?:result__snippet|result-snippet)\\b[^>]*>(.*?)</(?:a|td|div)>")
	searchTag  = regexp.MustCompile("<[^>]*>")
)

func searchText(s string, limit int) string {
	text := strings.Join(strings.Fields(html.UnescapeString(searchTag.ReplaceAllString(s, " "))), " ")
	if utf8.RuneCountInString(text) > limit {
		return string([]rune(text)[:limit])
	}
	return text
}

type searchResults []string

func (r *searchResults) add(title, link, snippet string) {
	u, err := url.Parse(html.UnescapeString(link))
	if err != nil {
		return
	}
	if (u.Hostname() == "duckduckgo.com" || u.Hostname() == "" || strings.HasSuffix(u.Hostname(), ".duckduckgo.com")) && u.Path == "/l/" {
		u, err = url.Parse(u.Query().Get("uddg"))
		if err != nil {
			return
		}
	}
	title = searchText(title, 110)
	if title == "" || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return
	}
	line := title + "\n" + u.String()
	if len(*r) >= 5 || utf8.RuneCountInString(line) > 498 {
		return
	}
	line += "\n" + searchText(snippet, 498-utf8.RuneCountInString(line))
	*r = append(*r, line)
}

func parseDDG(body string) searchResults {
	var results searchResults
	matches := ddgTitle.FindAllStringSubmatchIndex(body, 32)
	for i, m := range matches {
		href := ddgHref.FindStringSubmatch(body[m[2]:m[3]])
		if href == nil {
			continue
		}
		end := len(body)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		snippet := ""
		if hit := ddgSnippet.FindStringSubmatch(body[m[1]:end]); hit != nil {
			snippet = hit[1]
		}
		results.add(body[m[4]:m[5]], href[1], snippet)
		if len(results) == 5 {
			break
		}
	}
	return results
}

func (s webSearch) search(ctx context.Context, query string) (string, error) {
	nav, _ := ctx.Value(navigationKey{}).(*turnNavigation)
	label := DataLabel{Source: SourceUser}
	var policy DataPolicy
	if nav != nil {
		label.Tainted = nav.tainted
		policy = nav.policy
	}
	q, err := policy.SanitizePublicSearchQuery(label, query)
	if err != nil {
		return "", err
	}
	return s.searchPublic(ctx, q)
}
func (s webSearch) searchPublic(ctx context.Context, q PublicSearchQuery) (string, error) {
	query := q.text
	if query == "" {
		return "", errPrivacyBlocked
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if s.ddg == "" {
		s.ddg = "https://html.duckduckgo.com/html/"
	}
	if s.wiki == "" {
		lang := "en"
		if i18n.Language() == "ru" {
			lang = "ru"
		}
		s.wiki = "https://" + lang + ".wikipedia.org/w/api.php"
	}
	first, done := context.WithTimeout(ctx, 5*time.Second)
	data, err := s.fetch(first, s.ddg, url.Values{"q": {query}})
	done()
	if errors.Is(err, errSearchUnavailable) {
		return "", err
	}
	if err == nil {
		if hits := parseDDG(string(data)); len(hits) > 0 {
			return strings.Join(hits, "\n"), nil
		}
	}
	data, err = s.fetch(ctx, s.wiki, url.Values{"action": {"opensearch"}, "format": {"json"}, "limit": {"5"}, "search": {query}})
	if err != nil {
		return "", err
	}
	var raw []json.RawMessage
	var titles, descriptions, links []string
	if json.Unmarshal(data, &raw) != nil || len(raw) != 4 || json.Unmarshal(raw[1], &titles) != nil || json.Unmarshal(raw[2], &descriptions) != nil || json.Unmarshal(raw[3], &links) != nil {
		return "", errNoSearchResults
	}
	var hits searchResults
	for i, title := range titles {
		if i >= len(links) || len(hits) >= 5 {
			break
		}
		desc := ""
		if i < len(descriptions) {
			desc = descriptions[i]
		}
		hits.add(title, links[i], desc)
	}
	if len(hits) == 0 {
		return "", errNoSearchResults
	}
	return strings.Join(hits, "\n"), nil
}
