package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/rakeranjan/antorc/internal/llm"
)

const (
	defaultWebMaxChars = 5000
	hardWebMaxChars    = 24000
	defaultWebTimeout  = 15 * time.Second
	maxWebBodyBytes    = 2 << 20 // 2 MiB
	defaultSearchURL   = "https://html.duckduckgo.com/html/"
	defaultSearchCount = 5
	hardSearchCount    = 10
)

var (
	scriptStyleRe   = regexp.MustCompile(`(?is)<(script|style|noscript|svg|head)\b[^>]*>.*?</(script|style|noscript|svg|head)>`)
	titleTagRe      = regexp.MustCompile(`(?is)<title\b[^>]*>(.*?)</title>`)
	blockCloseRe    = regexp.MustCompile(`(?i)</?(p|div|section|article|li|tr|br|h[1-6]|pre|blockquote)\b[^>]*>`)
	anyTagRe        = regexp.MustCompile(`(?s)<[^>]+>`)
	multiSpaceRe    = regexp.MustCompile(`[ \t]+`)
	multiLineRe     = regexp.MustCompile(`\n{3,}`)
	ddgLinkRe       = regexp.MustCompile(`(?is)<a\b[^>]*class="[^"]*result__a[^"]*"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	ddgSnippetRe    = regexp.MustCompile(`(?is)class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</(?:a|td|div|span)>`)
)

// WebConfig configures SSRF-safe web fetching and optional domain allowlisting.
type WebConfig struct {
	AllowedDomains []string
	SearchURL      string
	MaxChars       int
	Timeout        time.Duration
	UserAgent      string
	AllowPrivateIP bool // only for unit tests against httptest.NewServer
}

// WebConfigFromEnv builds WebConfig from ANTORC_WEB_ALLOWED_DOMAINS and ANTORC_WEB_SEARCH_URL.
func WebConfigFromEnv() WebConfig {
	raw := strings.TrimSpace(os.Getenv("ANTORC_WEB_ALLOWED_DOMAINS"))
	var domains []string
	if raw != "" {
		for _, part := range strings.Split(raw, ",") {
			d := strings.ToLower(strings.TrimSpace(part))
			if d != "" {
				domains = append(domains, d)
			}
		}
	}
	searchURL := strings.TrimSpace(os.Getenv("ANTORC_WEB_SEARCH_URL"))
	if searchURL == "" {
		searchURL = defaultSearchURL
	}
	return WebConfig{
		AllowedDomains: domains,
		SearchURL:      searchURL,
		MaxChars:       defaultWebMaxChars,
		Timeout:        defaultWebTimeout,
		UserAgent:      "AntOrc-WebResearcher/0.1",
	}
}

// WebRunner fetches public web pages with domain allowlisting, SSRF protection,
// and HTML-to-text extraction for bounded LLM context usage.
type WebRunner struct {
	cfg        WebConfig
	httpClient *http.Client
}

// NewWebRunner creates a WebRunner with safe defaults and redirect SSRF checks.
func NewWebRunner(cfg WebConfig, httpClient *http.Client) *WebRunner {
	if cfg.MaxChars <= 0 || cfg.MaxChars > hardWebMaxChars {
		cfg.MaxChars = defaultWebMaxChars
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultWebTimeout
	}
	if strings.TrimSpace(cfg.UserAgent) == "" {
		cfg.UserAgent = "AntOrc-WebResearcher/0.1"
	}
	if strings.TrimSpace(cfg.SearchURL) == "" {
		cfg.SearchURL = defaultSearchURL
	}

	r := &WebRunner{cfg: cfg}
	if httpClient != nil {
		r.httpClient = httpClient
		return r
	}

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !r.cfg.AllowPrivateIP {
				host, _, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				if err := validatePublicHost(ctx, host); err != nil {
					return nil, err
				}
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}

	r.httpClient = &http.Client{
		Timeout:   cfg.Timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			return r.validateURL(req.Context(), req.URL.String())
		},
	}
	return r
}

// WebToolDefinitions returns the tool schemas exposed to web_reader agents.
func WebToolDefinitions() []llm.ToolDefinition {
	return []llm.ToolDefinition{
		toolDef("search_web", "Search the public web for relevant URLs and snippets before calling fetch_web_page. Prefer this whenever you do not already have a verified URL.", `{
			"type": "object",
			"required": ["query"],
			"properties": {
				"query": {"type": "string", "description": "Search query keywords (e.g., 'Infosys INFY stock growth revenue')"},
				"max_results": {"type": "integer", "description": "Maximum results to return (default 5, max 10)"}
			}
		}`),
		toolDef("fetch_web_page", "Fetch and extract readable text from a specific public HTTP/HTTPS webpage (respecting ANTORC_WEB_ALLOWED_DOMAINS if configured).", `{
			"type": "object",
			"required": ["url"],
			"properties": {
				"url": {"type": "string", "description": "Full http:// or https:// URL to fetch"},
				"max_chars": {"type": "integer", "description": "Maximum characters to return (default 8000, max 24000)"}
			}
		}`),
	}
}

// Search queries a public web search endpoint (DuckDuckGo HTML by default) and returns ranked titles, URLs, and snippets.
func (w *WebRunner) Search(ctx context.Context, caller CallerContext, args json.RawMessage) Envelope {
	if !hasWebAccess(caller) {
		return Failure(ErrForbiddenRole, fmt.Sprintf("agent %q lacks web_reader permission", caller.AgentName), false, "Enable web_reader permission on this agent template.", nil)
	}
	var in struct {
		Query      string `json:"query"`
		MaxResults int    `json:"max_results"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return Failure(ErrValidation, "query is required", false, "Provide search keywords in query.", nil)
	}
	maxResults := in.MaxResults
	if maxResults <= 0 {
		maxResults = defaultSearchCount
	}
	if maxResults > hardSearchCount {
		maxResults = hardSearchCount
	}

	baseURL := strings.TrimSpace(w.cfg.SearchURL)
	if baseURL == "" {
		baseURL = defaultSearchURL
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return Failure(ErrValidation, "invalid search endpoint URL", false, "", nil)
	}
	q := u.Query()
	q.Set("q", query)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Failure(ErrValidation, err.Error(), false, "", nil)
	}
	req.Header.Set("User-Agent", w.cfg.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")

	resp, err := w.httpClient.Do(req)
	if err != nil {
		return Failure("TRANSPORT_ERROR", fmt.Sprintf("search failed: %v", err), true, "Retry or pass a direct URL to fetch_web_page.", nil)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWebBodyBytes))
	if err != nil {
		return Failure("TRANSPORT_ERROR", fmt.Sprintf("read search response failed: %v", err), true, "", nil)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Failure("TRANSPORT_ERROR", fmt.Sprintf("search endpoint returned HTTP %d", resp.StatusCode), true, "", map[string]any{
			"status": resp.StatusCode,
			"query":  query,
		})
	}

	results := parseSearchResults(string(body), w.cfg.AllowedDomains, maxResults)
	return Success(map[string]any{
		"query":   query,
		"count":   len(results),
		"results": results,
	})
}

type webSearchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

func parseSearchResults(rawHTML string, allowedDomains []string, maxResults int) []webSearchResult {
	matches := ddgLinkRe.FindAllStringSubmatchIndex(rawHTML, -1)
	if len(matches) == 0 {
		return []webSearchResult{}
	}

	results := make([]webSearchResult, 0, min(maxResults, len(matches)))
	seen := make(map[string]struct{}, maxResults)
	for i, idx := range matches {
		if len(results) >= maxResults {
			break
		}
		rawHref := html.UnescapeString(rawHTML[idx[2]:idx[3]])
		targetURL := unwrapSearchURL(rawHref)
		if targetURL == "" {
			continue
		}
		parsed, err := url.Parse(targetURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			continue
		}
		host := strings.ToLower(parsed.Hostname())
		if host == "" || strings.HasSuffix(host, "duckduckgo.com") && strings.Contains(parsed.Path, "y.js") {
			continue
		}
		if len(allowedDomains) > 0 && !matchesAllowedDomain(host, allowedDomains) {
			continue
		}
		if _, dup := seen[targetURL]; dup {
			continue
		}
		seen[targetURL] = struct{}{}

		title := cleanInlineHTML(rawHTML[idx[4]:idx[5]])
		if title == "" {
			title = targetURL
		}

		// Search for the snippet between this result link and the next result link.
		windowEnd := len(rawHTML)
		if i+1 < len(matches) {
			windowEnd = matches[i+1][0]
		}
		window := rawHTML[idx[1]:windowEnd]
		snippet := ""
		if sm := ddgSnippetRe.FindStringSubmatch(window); len(sm) > 1 {
			snippet = cleanInlineHTML(sm[1])
		}

		results = append(results, webSearchResult{
			Title:   title,
			URL:     targetURL,
			Snippet: snippet,
		})
	}
	return results
}

func unwrapSearchURL(rawHref string) string {
	href := strings.TrimSpace(rawHref)
	if strings.HasPrefix(href, "//") {
		href = "https:" + href
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if uddg := strings.TrimSpace(u.Query().Get("uddg")); uddg != "" {
		return uddg
	}
	return href
}

func cleanInlineHTML(s string) string {
	stripped := anyTagRe.ReplaceAllString(s, " ")
	unescaped := html.UnescapeString(stripped)
	return strings.TrimSpace(multiSpaceRe.ReplaceAllString(unescaped, " "))
}

// Fetch retrieves a webpage, strips HTML noise, and returns clean text.
func (w *WebRunner) Fetch(ctx context.Context, caller CallerContext, args json.RawMessage) Envelope {
	if !hasWebAccess(caller) {
		return Failure(ErrForbiddenRole, fmt.Sprintf("agent %q lacks web_reader permission", caller.AgentName), false, "Enable web_reader permission on this agent template.", nil)
	}
	var in struct {
		URL      string `json:"url"`
		MaxChars int    `json:"max_chars"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return Failure(ErrValidation, "invalid arguments: "+err.Error(), false, "", nil)
	}

	targetURL := strings.TrimSpace(in.URL)
	if err := w.validateURL(ctx, targetURL); err != nil {
		return Failure(ErrValidation, err.Error(), false, "Provide a valid public http(s) URL matching ANTORC_WEB_ALLOWED_DOMAINS.", nil)
	}

	maxChars := in.MaxChars
	if maxChars <= 0 || maxChars > hardWebMaxChars {
		maxChars = w.cfg.MaxChars
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return Failure(ErrValidation, err.Error(), false, "", nil)
	}
	req.Header.Set("User-Agent", w.cfg.UserAgent)
	req.Header.Set("Accept", "text/html, text/plain, text/markdown, application/json;q=0.9, */*;q=0.5")

	resp, err := w.httpClient.Do(req)
	if err != nil {
		return Failure("TRANSPORT_ERROR", fmt.Sprintf("fetch failed: %v", err), true, "Verify the URL is reachable and allowed.", nil)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWebBodyBytes))
	if err != nil {
		return Failure("TRANSPORT_ERROR", fmt.Sprintf("read body failed: %v", err), true, "", nil)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Failure("TRANSPORT_ERROR", fmt.Sprintf("website returned HTTP %d", resp.StatusCode), false, "", map[string]any{
			"url":    resp.Request.URL.String(),
			"status": resp.StatusCode,
		})
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	rawText := string(body)
	title := ""
	cleanText := rawText
	if strings.Contains(ct, "html") || strings.Contains(strings.ToLower(rawText[:min(len(rawText), 512)]), "<html") {
		title, cleanText = extractReadableText(rawText)
	} else {
		cleanText = strings.TrimSpace(rawText)
	}

	truncated := false
	runes := []rune(cleanText)
	if len(runes) > maxChars {
		cleanText = string(runes[:maxChars])
		truncated = true
	}

	return Success(map[string]any{
		"url":          resp.Request.URL.String(),
		"status":       resp.StatusCode,
		"content_type": ct,
		"title":        title,
		"char_count":   len([]rune(cleanText)),
		"truncated":    truncated,
		"content":      cleanText,
	})
}

func (w *WebRunner) validateURL(ctx context.Context, rawURL string) error {
	if rawURL == "" {
		return errors.New("url is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported url scheme %q (only http/https allowed)", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return errors.New("url must include a host")
	}

	if len(w.cfg.AllowedDomains) > 0 && !matchesAllowedDomain(host, w.cfg.AllowedDomains) {
		return fmt.Errorf("domain %q is not in ANTORC_WEB_ALLOWED_DOMAINS (%s)", host, strings.Join(w.cfg.AllowedDomains, ", "))
	}

	if !w.cfg.AllowPrivateIP {
		if err := validatePublicHost(ctx, host); err != nil {
			return err
		}
	}
	return nil
}

func matchesAllowedDomain(host string, allowed []string) bool {
	for _, entry := range allowed {
		entry = strings.TrimPrefix(entry, "*.")
		entry = strings.TrimPrefix(entry, ".")
		if host == entry || strings.HasSuffix(host, "."+entry) {
			return true
		}
	}
	return false
}

func validatePublicHost(ctx context.Context, host string) error {
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("access to local/internal host %q is blocked", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip) {
			return fmt.Errorf("access to private/loopback IP %s is blocked", ip.String())
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("dns lookup failed for %q: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("no IP addresses resolved for %q", host)
	}
	for _, ip := range ips {
		if isBlockedIP(ip) {
			return fmt.Errorf("host %q resolved to blocked IP %s", host, ip.String())
		}
	}
	return nil
}

func isBlockedIP(ip net.IP) bool {
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified()
}

func extractReadableText(rawHTML string) (title string, text string) {
	if m := titleTagRe.FindStringSubmatch(rawHTML); len(m) > 1 {
		title = strings.TrimSpace(html.UnescapeString(anyTagRe.ReplaceAllString(m[1], "")))
	}
	cleaned := scriptStyleRe.ReplaceAllString(rawHTML, " ")
	cleaned = blockCloseRe.ReplaceAllString(cleaned, "\n")
	cleaned = anyTagRe.ReplaceAllString(cleaned, " ")
	cleaned = html.UnescapeString(cleaned)

	lines := strings.Split(cleaned, "\n")
	outLines := make([]string, 0, len(lines))
	for _, l := range lines {
		l = multiSpaceRe.ReplaceAllString(strings.TrimSpace(l), " ")
		if l != "" {
			outLines = append(outLines, l)
		}
	}
	joined := strings.Join(outLines, "\n")
	joined = multiLineRe.ReplaceAllString(joined, "\n\n")
	return title, strings.TrimSpace(joined)
}

func hasWebAccess(caller CallerContext) bool {
	if caller.AgentName == "web-researcher" {
		return true
	}
	for _, p := range caller.Permissions {
		if strings.EqualFold(p, "web_reader") {
			return true
		}
	}
	return false
}
