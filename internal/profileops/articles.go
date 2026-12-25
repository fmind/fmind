package profileops

import (
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultSource is the canonical fmind.dev profile JSON endpoint.
	DefaultSource = "https://www.fmind.dev/api/profile"
	// AllowedHost restricts HTTPS requests and article URLs to www.fmind.dev.
	AllowedHost = "www.fmind.dev"
	// AllowedPathPrefix restricts article links to canonical /articles/ paths.
	AllowedPathPrefix = "/articles/"
	// MaxBytes bounds HTTP responses and local JSON payloads to 5 MiB.
	MaxBytes = 5 * 1024 * 1024
	// MaxRedirects caps HTTP redirect hops per fetch.
	MaxRedirects = 5
	// RequestTimeout bounds the end-to-end duration of an HTTP fetch.
	RequestTimeout = 15 * time.Second
	// StartMarker delimits the beginning of the generated README article block.
	StartMarker = "<!-- articles:start -->"
	// EndMarker delimits the end of the generated README article block.
	EndMarker = "<!-- articles:end -->"

	userAgent        = "fmind-profile-updater"
	naiveISO8601Nano = "2006-01-02T15:04:05.999999999"
	maxUnicodeRune   = 0x10FFFF
)

var (
	allowedArticlePathRE  = regexp.MustCompile(`^/articles/[A-Za-z0-9][A-Za-z0-9/._-]*$`)
	dateRE                = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	unsafeURLCharsRE      = regexp.MustCompile(`[ <>()\[\]\\` + "`" + `\x00-\x1f\x7f]`)
	forbiddenTitleCharsRE = regexp.MustCompile(`[<>\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)
	numericEntityRE       = regexp.MustCompile(`&#(?:[xX]([0-9A-Fa-f]+)|([0-9]+));`)
	markdownTitleEscaper  = strings.NewReplacer(
		`\`, `\\`,
		`[`, `\[`,
		`]`, `\]`,
		"`", "\\`",
		`*`, `\*`,
		`_`, `\_`,
		`~`, `\~`,
	)
	disallowedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("::ffff:0:0:0/96"),
	}
)

// Article represents one validated, Markdown-escaped entry ready to render.
type Article struct {
	Title string
	URL   string
	Date  string
}

// RawArticle models the untrusted JSON fields read from the profile payload.
type RawArticle struct {
	Date  *string `json:"date"`
	Slug  *string `json:"slug"`
	Title *string `json:"title"`
	URL   *string `json:"url"`
}

// UpdateOptions configures README article updates.
type UpdateOptions struct {
	Source      string
	ReadmePath  string
	Limit       int
	CheckOnly   bool
	Client      *http.Client
	AllowedHost string
}

type profilePayload struct {
	Articles *[]RawArticle `json:"articles"`
}

type parsedArticle struct {
	sortTime time.Time
	slug     string
	article  Article
}

// NewHTTPClient returns a hardened HTTP client pinned to AllowedHost.
func NewHTTPClient(proxyFn func(*http.Request) (*url.URL, error)) *http.Client {
	return buildHTTPClient(AllowedHost, proxyFn)
}

// LoadPayload reads and parses the articles list from an allowed HTTPS origin or local file.
func LoadPayload(ctx context.Context, source string, client *http.Client, allowedHost string) ([]RawArticle, error) {
	host := effectiveHost(allowedHost)
	var (
		raw []byte
		err error
	)
	lower := strings.ToLower(source)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		raw, err = fetchHTTPS(ctx, source, client, host)
	} else {
		raw, err = readLocalFile(source)
	}
	if err != nil {
		return nil, err
	}

	var payload profilePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse JSON payload: %w", err)
	}
	if payload.Articles == nil {
		return nil, errors.New("expected 'articles' array in payload")
	}
	return *payload.Articles, nil
}

// SelectArticles validates, sorts newest-first in UTC, and returns up to limit entries.
func SelectArticles(raw []RawArticle, limit int, allowedHost string) ([]Article, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("limit must be positive, got %d", limit)
	}
	if len(raw) == 0 {
		return nil, errors.New("expected non-empty 'articles' list in payload")
	}

	host := effectiveHost(allowedHost)
	candidates := make([]parsedArticle, 0, len(raw))
	for _, item := range raw {
		parsed, err := parseArticle(item, host)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, parsed)
	}

	slices.SortFunc(candidates, func(a, b parsedArticle) int {
		if cmp := b.sortTime.Compare(a.sortTime); cmp != 0 {
			return cmp
		}
		return strings.Compare(b.slug, a.slug)
	})

	count := min(limit, len(candidates))
	result := make([]Article, count)
	for i := range count {
		result[i] = candidates[i].article
	}
	return result, nil
}

// RenderBlock formats validated articles inside the marker-delimited Markdown block.
func RenderBlock(entries []Article) string {
	var b strings.Builder
	b.WriteString(StartMarker)
	b.WriteString("\n\n")
	for i, entry := range entries {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "- [%s](%s) (%s)", entry.Title, entry.URL, entry.Date)
	}
	b.WriteString("\n\n")
	b.WriteString(EndMarker)
	return b.String()
}

// UpdateReadme refreshes the Latest articles block in opts.ReadmePath atomically.
func UpdateReadme(ctx context.Context, opts UpdateOptions) (bool, error) {
	if opts.Limit <= 0 {
		return false, fmt.Errorf("limit must be positive, got %d", opts.Limit)
	}
	if opts.ReadmePath == "" {
		return false, errors.New("readme path must not be empty")
	}
	if opts.Source == "" {
		opts.Source = DefaultSource
	}

	dir := filepath.Dir(opts.ReadmePath)
	base := filepath.Base(opts.ReadmePath)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, fmt.Errorf("open directory %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(base)
	if err != nil {
		return false, fmt.Errorf("stat %s: %w", opts.ReadmePath, err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("refusing to operate on non-regular file: %s", opts.ReadmePath)
	}

	data, err := readRootFile(root, base, opts.ReadmePath)
	if err != nil {
		return false, err
	}
	text := string(data)

	start, end, err := locateMarkers(text, opts.ReadmePath)
	if err != nil {
		return false, err
	}

	host := effectiveHost(opts.AllowedHost)
	rawArticles, err := LoadPayload(ctx, opts.Source, opts.Client, host)
	if err != nil {
		return false, err
	}
	entries, err := SelectArticles(rawArticles, opts.Limit, host)
	if err != nil {
		return false, err
	}

	updated := text[:start] + RenderBlock(entries) + text[end+len(EndMarker):]
	if updated == text {
		return false, nil
	}
	if opts.CheckOnly {
		return true, nil
	}

	if err := writeAtomic(root, dir, base, opts.ReadmePath, updated); err != nil {
		return false, err
	}
	return true, nil
}

func effectiveHost(host string) string {
	if host == "" {
		return AllowedHost
	}
	return host
}

func isDisallowedIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	unmapped := addr.Unmap()
	if !unmapped.IsGlobalUnicast() ||
		unmapped.IsPrivate() ||
		unmapped.IsLoopback() ||
		unmapped.IsLinkLocalUnicast() ||
		unmapped.IsLinkLocalMulticast() ||
		unmapped.IsMulticast() ||
		unmapped.IsUnspecified() {
		return true
	}
	for _, prefix := range disallowedPrefixes {
		if prefix.Contains(addr) || prefix.Contains(unmapped) {
			return true
		}
	}
	return false
}

func pinnedDialContext(
	dialer *net.Dialer,
	lookup func(ctx context.Context, network, host string) ([]netip.Addr, error),
) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("split host/port %q: %w", address, err)
		}
		ipNet := "ip"
		switch network {
		case "tcp4":
			ipNet = "ip4"
		case "tcp6":
			ipNet = "ip6"
		}
		addrs, err := lookup(ctx, ipNet, host)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", host, err)
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("resolve %s: no addresses returned", host)
		}
		for _, addr := range addrs {
			if isDisallowedIP(addr) {
				return nil, fmt.Errorf("refusing connection to disallowed IP %s for %s", addr, host)
			}
		}
		var errs []error
		for _, addr := range addrs {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(addr.Unmap().String(), port))
			if dialErr == nil {
				return conn, nil
			}
			errs = append(errs, dialErr)
		}
		return nil, errors.Join(errs...)
	}
}

func buildHTTPClient(allowedHost string, proxyFn func(*http.Request) (*url.URL, error)) *http.Client {
	baseProxy := proxyFn
	if baseProxy == nil {
		baseProxy = http.ProxyFromEnvironment
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy: func(req *http.Request) (*url.URL, error) {
			proxyURL, err := baseProxy(req)
			if err != nil || proxyURL == nil {
				return proxyURL, err
			}
			scheme := strings.ToLower(proxyURL.Scheme)
			if scheme != "http" && scheme != "https" {
				return nil, fmt.Errorf("unsupported proxy scheme %q (only http and https are allowed)", scheme)
			}
			return proxyURL, nil
		},
		DialContext: pinnedDialContext(dialer, net.DefaultResolver.LookupNetIP),
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          2,
		DisableCompression:    true,
	}

	return &http.Client{
		Transport: transport,
		Timeout:   RequestTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > MaxRedirects {
				return fmt.Errorf("too many redirects (max %d)", MaxRedirects)
			}
			if err := validateRemoteURL(req.URL.String(), allowedHost); err != nil {
				return err
			}
			req.Header.Set("User-Agent", userAgent)
			req.Header.Set("Accept", "application/json")
			return nil
		},
	}
}

func fetchHTTPS(ctx context.Context, rawURL string, client *http.Client, allowedHost string) ([]byte, error) {
	if err := validateRemoteURL(rawURL, allowedHost); err != nil {
		return nil, err
	}
	httpClient := client
	if httpClient == nil {
		httpClient = buildHTTPClient(allowedHost, nil)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", rawURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP status %d for %s", resp.StatusCode, req.URL.String())
	}

	return readBounded(resp.Body)
}

func readLocalFile(source string) ([]byte, error) {
	//nolint:gosec // Local source path is explicitly supplied via CLI flag for offline tests and runs.
	f, err := os.Open(source)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", source, err)
	}
	defer func() { _ = f.Close() }()
	return readBounded(f)
}

func readBounded(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(&io.LimitedReader{R: r, N: MaxBytes + 1})
	if err != nil {
		return nil, fmt.Errorf("read payload: %w", err)
	}
	if len(raw) > MaxBytes {
		return nil, fmt.Errorf("payload exceeds maximum allowed size of %d bytes", MaxBytes)
	}
	return raw, nil
}

func hasForbiddenUnicode(text string) bool {
	if !utf8.ValidString(text) {
		return true
	}
	for _, r := range text {
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

func hasForbiddenTitleEntity(text string) bool {
	if hasForbiddenUnicode(html.UnescapeString(text)) {
		return true
	}
	for _, match := range numericEntityRE.FindAllStringSubmatch(text, -1) {
		var (
			cp  uint64
			err error
		)
		if match[1] != "" {
			cp, err = strconv.ParseUint(match[1], 16, 64)
		} else {
			cp, err = strconv.ParseUint(match[2], 10, 64)
		}
		if err != nil || cp > maxUnicodeRune {
			return true
		}
		r := rune(cp)
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Cs, r) {
			return true
		}
	}
	return false
}

func validateRemoteURL(rawURL, allowedHost string) error {
	if unsafeURLCharsRE.MatchString(rawURL) || hasForbiddenUnicode(rawURL) {
		return fmt.Errorf("unsafe characters in URL: %q", rawURL)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL %q: %w", rawURL, err)
	}
	if parsed.Scheme != "https" || parsed.Host != allowedHost || parsed.User != nil || parsed.Opaque != "" {
		return fmt.Errorf("untrusted URL origin: %q", rawURL)
	}
	return nil
}

func validateArticleURL(rawURL, allowedHost string) error {
	if err := validateRemoteURL(rawURL, allowedHost); err != nil {
		return err
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid article URL %q: %w", rawURL, err)
	}
	if strings.Contains(rawURL, "%") ||
		parsed.RawPath != "" ||
		strings.Contains(rawURL, "&") ||
		html.UnescapeString(rawURL) != rawURL ||
		strings.ContainsAny(rawURL, "?#") ||
		strings.Contains(parsed.Path, "//") ||
		slices.ContainsFunc(strings.Split(parsed.Path, "/"), func(seg string) bool {
			return seg == "." || seg == ".."
		}) ||
		!strings.HasPrefix(parsed.Path, AllowedPathPrefix) ||
		!strings.HasPrefix(path.Clean(parsed.Path), AllowedPathPrefix) ||
		!allowedArticlePathRE.MatchString(parsed.Path) {
		return fmt.Errorf("article URL must be a canonical %q path: %q", AllowedPathPrefix, rawURL)
	}
	return nil
}

func validateArticleDate(raw string) (time.Time, string, error) {
	if len(raw) < 10 || !dateRE.MatchString(raw[:10]) {
		return time.Time{}, "", fmt.Errorf("invalid article date format: %q", raw)
	}
	if len(raw) == 10 {
		t, err := time.Parse(time.DateOnly, raw)
		if err != nil {
			return time.Time{}, "", fmt.Errorf("invalid article date: %w", err)
		}
		utc := t.UTC()
		return utc, utc.Format(time.DateOnly), nil
	}
	if raw[10] != 'T' {
		return time.Time{}, "", fmt.Errorf("invalid article date format: %q", raw)
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		utc := t.UTC()
		return utc, utc.Format(time.DateOnly), nil
	}
	t, err := time.Parse(naiveISO8601Nano, raw)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("invalid article date format: %q", raw)
	}
	utc := t.UTC()
	return utc, utc.Format(time.DateOnly), nil
}

func parseArticle(item RawArticle, allowedHost string) (parsedArticle, error) {
	if item.Date == nil {
		return parsedArticle{}, errors.New("missing or invalid article date")
	}
	sortTime, displayDate, err := validateArticleDate(*item.Date)
	if err != nil {
		return parsedArticle{}, err
	}
	if item.URL == nil {
		return parsedArticle{}, errors.New("missing or invalid article URL")
	}
	if err := validateArticleURL(*item.URL, allowedHost); err != nil {
		return parsedArticle{}, err
	}
	if item.Title == nil {
		return parsedArticle{}, errors.New("missing or invalid article title")
	}
	rawTitle := *item.Title
	if forbiddenTitleCharsRE.MatchString(rawTitle) {
		return parsedArticle{}, fmt.Errorf("invalid article title: %q", rawTitle)
	}
	collapsed := strings.Join(strings.Fields(rawTitle), " ")
	if collapsed == "" || hasForbiddenUnicode(collapsed) || hasForbiddenTitleEntity(collapsed) {
		return parsedArticle{}, fmt.Errorf("invalid article title: %q", rawTitle)
	}
	escapedTitle := markdownTitleEscaper.Replace(collapsed)

	slug := ""
	if item.Slug != nil {
		slug = *item.Slug
	}
	return parsedArticle{
		sortTime: sortTime,
		slug:     slug,
		article: Article{
			Title: escapedTitle,
			URL:   *item.URL,
			Date:  displayDate,
		},
	}, nil
}

func locateMarkers(text, readmePath string) (start, end int, err error) {
	if strings.Count(text, StartMarker) != 1 || strings.Count(text, EndMarker) != 1 {
		return 0, 0, fmt.Errorf("expected exactly one %q and one %q in %s", StartMarker, EndMarker, readmePath)
	}
	start = strings.Index(text, StartMarker)
	end = strings.Index(text, EndMarker)
	if start >= end {
		return 0, 0, fmt.Errorf("marker %q must appear before %q in %s", StartMarker, EndMarker, readmePath)
	}
	return start, end, nil
}

func readRootFile(root *os.Root, base, displayPath string) ([]byte, error) {
	f, err := root.Open(base)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", displayPath, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", displayPath, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing to read non-regular file: %s", displayPath)
	}
	data, err := readBounded(f)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", displayPath, err)
	}
	return data, nil
}

func writeAtomic(root *os.Root, dir, base, displayPath, content string) error {
	info, err := root.Lstat(base)
	if err != nil {
		return fmt.Errorf("lstat %s: %w", displayPath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to replace non-regular file: %s", displayPath)
	}
	mode := info.Mode().Perm()

	tmp, err := os.CreateTemp(dir, "."+base+".*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	tmpBase := filepath.Base(tmpName)
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := root.Rename(tmpBase, base); err != nil {
		return fmt.Errorf("replace %s: %w", displayPath, err)
	}
	committed = true

	if runtime.GOOS != "windows" {
		dirFile, err := root.Open(".")
		if err != nil {
			return fmt.Errorf("open directory %s: %w", dir, err)
		}
		syncErr := dirFile.Sync()
		closeErr := dirFile.Close()
		if err := errors.Join(syncErr, closeErr); err != nil {
			return fmt.Errorf("sync directory %s: %w", dir, err)
		}
	}
	return nil
}
