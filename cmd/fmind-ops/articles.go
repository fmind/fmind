package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json/v2"
	"errors"
	"fmt"
	"html"
	"io"
	randv2 "math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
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
	defaultSource      = "https://www.fmind.dev/api/profile"
	allowedHost        = "www.fmind.dev"
	allowedPathPrefix  = "/articles/"
	maxBytes           = 5 * 1024 * 1024
	maxRedirects       = 5
	requestTimeout     = 15 * time.Second
	maxFetchAttempts   = 3
	defaultRetryBase   = 500 * time.Millisecond
	defaultRetryMax    = 4 * time.Second
	maxDrainBytes      = 4096
	startMarker        = "<!-- articles:start -->"
	endMarker          = "<!-- articles:end -->"
	userAgent          = "fmind-ops"
	naiveISO8601Nano   = "2006-01-02T15:04:05.999999999"
	maxUnicodeRune     = 0x10FFFF
	minDialAttempt     = 1 * time.Second
	maxDialAttempt     = 4 * time.Second
	maxTempCreateTries = 16
)

var (
	errPermanent          = errors.New("permanent fetch failure")
	allowedArticlePathRE  = regexp.MustCompile(`^/articles/[A-Za-z0-9][A-Za-z0-9/._-]*$`)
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
		netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2001:2::/48"),
		netip.MustParsePrefix("2001:20::/28"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("fec0::/10"),
		netip.MustParsePrefix("::ffff:0:0:0/96"),
	}
)

type article struct {
	title string
	url   string
	date  string
}

type rawArticle struct {
	Date  *string `json:"date"`
	Slug  *string `json:"slug"`
	Title *string `json:"title"`
	URL   *string `json:"url"`
}

type updateOptions struct {
	source      string
	readmePath  string
	limit       int
	checkOnly   bool
	client      *http.Client
	allowedHost string
	retryBase   time.Duration
}

type profilePayload struct {
	Articles *[]rawArticle `json:"articles"`
}

type parsedArticle struct {
	sortTime time.Time
	slug     string
	article  article
}

func loadPayload(ctx context.Context, source string, client *http.Client, host string, retryBase time.Duration) ([]rawArticle, error) {
	effective := effectiveHost(host)
	var (
		raw []byte
		err error
	)
	lower := strings.ToLower(source)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		raw, err = fetchHTTPS(ctx, source, client, effective, retryBase)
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

func selectArticles(raw []rawArticle, limit int, host string) ([]article, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("limit must be positive, got %d", limit)
	}
	if len(raw) == 0 {
		return nil, errors.New("expected non-empty 'articles' list in payload")
	}

	effective := effectiveHost(host)
	candidates := make([]parsedArticle, 0, len(raw))
	for _, item := range raw {
		parsed, err := parseArticle(item, effective)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, parsed)
	}

	slices.SortStableFunc(candidates, func(a, b parsedArticle) int {
		return cmp.Or(
			b.sortTime.Compare(a.sortTime),
			strings.Compare(b.slug, a.slug),
			strings.Compare(b.article.url, a.article.url),
			strings.Compare(b.article.title, a.article.title),
		)
	})

	count := min(limit, len(candidates))
	result := make([]article, count)
	for i := range count {
		result[i] = candidates[i].article
	}
	return result, nil
}

func renderBlock(entries []article) string {
	var b strings.Builder
	b.WriteString(startMarker)
	b.WriteString("\n\n")
	for i, entry := range entries {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "- [%s](%s) (%s)", entry.title, entry.url, entry.date)
	}
	b.WriteString("\n\n")
	b.WriteString(endMarker)
	return b.String()
}

func updateReadme(ctx context.Context, opts updateOptions) (bool, error) {
	if opts.limit <= 0 {
		return false, fmt.Errorf("limit must be positive, got %d", opts.limit)
	}
	if opts.source == "" {
		return false, errors.New("source must not be empty")
	}
	if opts.readmePath == "" {
		return false, errors.New("readme path must not be empty")
	}

	dir, base := filepath.Split(opts.readmePath)
	if base == "" || base == "." || base == ".." {
		return false, fmt.Errorf("invalid readme path: %q", opts.readmePath)
	}
	if dir == "" {
		dir = "."
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, fmt.Errorf("open directory %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(base)
	if err != nil {
		return false, fmt.Errorf("stat %s: %w", opts.readmePath, err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("refusing to operate on non-regular file: %s", opts.readmePath)
	}

	data, err := readRootFile(root, base, opts.readmePath)
	if err != nil {
		return false, err
	}
	text := string(data)

	start, end, err := locateMarkers(text, opts.readmePath)
	if err != nil {
		return false, err
	}

	host := effectiveHost(opts.allowedHost)
	rawArticles, err := loadPayload(ctx, opts.source, opts.client, host, opts.retryBase)
	if err != nil {
		return false, err
	}
	entries, err := selectArticles(rawArticles, opts.limit, host)
	if err != nil {
		return false, err
	}

	updated := text[:start] + renderBlock(entries) + text[end+len(endMarker):]
	if updated == text {
		return false, nil
	}
	if opts.checkOnly {
		return true, nil
	}

	if err := writeAtomic(root, dir, base, opts.readmePath, updated); err != nil {
		return false, err
	}
	return true, nil
}

func effectiveHost(host string) string {
	if host == "" {
		return allowedHost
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
		if prefix.Contains(unmapped) {
			return true
		}
	}
	return false
}

func interleaveAddrs(addrs []netip.Addr) []netip.Addr {
	if len(addrs) <= 2 {
		return addrs
	}
	primaryIs4 := addrs[0].Unmap().Is4()
	var primary, secondary []netip.Addr
	for _, addr := range addrs {
		if addr.Unmap().Is4() == primaryIs4 {
			primary = append(primary, addr)
		} else {
			secondary = append(secondary, addr)
		}
	}
	if len(secondary) == 0 {
		return addrs
	}
	out := make([]netip.Addr, 0, len(addrs))
	for i := range max(len(primary), len(secondary)) {
		if i < len(primary) {
			out = append(out, primary[i])
		}
		if i < len(secondary) {
			out = append(out, secondary[i])
		}
	}
	return out
}

func attemptDialContext(ctx context.Context, remaining int) (context.Context, context.CancelFunc) {
	if remaining <= 1 {
		return ctx, func() {}
	}
	budget := requestTimeout
	if deadline, ok := ctx.Deadline(); ok {
		budget = time.Until(deadline)
	}
	perAttempt := min(max(budget/time.Duration(remaining), minDialAttempt), maxDialAttempt)
	return context.WithTimeout(ctx, perAttempt)
}

func pinnedDialContext(
	dialFn func(ctx context.Context, network, address string) (net.Conn, error),
	lookup func(ctx context.Context, network, host string) ([]netip.Addr, error),
) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("%w: split host/port %q: %w", errPermanent, address, err)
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
				return nil, fmt.Errorf("%w: refusing connection to disallowed IP %s for %s", errPermanent, addr, host)
			}
		}
		ordered := interleaveAddrs(addrs)
		var errs []error
		for i, addr := range ordered {
			if err := ctx.Err(); err != nil {
				errs = append(errs, err)
				break
			}
			dialCtx, cancel := attemptDialContext(ctx, len(ordered)-i)
			conn, dialErr := dialFn(dialCtx, network, net.JoinHostPort(addr.Unmap().String(), port))
			cancel()
			if dialErr == nil {
				return conn, nil
			}
			errs = append(errs, dialErr)
		}
		return nil, errors.Join(errs...)
	}
}

func buildHTTPClient(host string) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:       nil,
		DialContext: pinnedDialContext(dialer.DialContext, net.DefaultResolver.LookupNetIP),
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
		Timeout:   requestTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return fmt.Errorf("%w: too many redirects (max %d)", errPermanent, maxRedirects)
			}
			if _, err := validateRemoteURL(req.URL.String(), host); err != nil {
				return err
			}
			req.Header.Set("User-Agent", userAgent)
			req.Header.Set("Accept", "application/json")
			return nil
		},
	}
}

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func retryDelay(attempt int, baseDelay time.Duration, retryAfter string) time.Duration {
	if baseDelay <= 0 {
		baseDelay = defaultRetryBase
	}
	maxDelay := max(defaultRetryMax, baseDelay)
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs > 0 {
		return min(time.Duration(secs)*time.Second, maxDelay)
	}
	shift := max(attempt-1, 0)
	upper := min(baseDelay<<shift, maxDelay)
	half := upper / 2
	if half <= 0 {
		return upper
	}
	//nolint:gosec // Non-cryptographic jitter for HTTP retry backoff.
	return half + time.Duration(randv2.Int64N(int64(half)+1))
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func fetchHTTPS(ctx context.Context, rawURL string, client *http.Client, host string, retryBase time.Duration) ([]byte, error) {
	if _, err := validateRemoteURL(rawURL, host); err != nil {
		return nil, err
	}
	httpClient := client
	if httpClient == nil {
		httpClient = buildHTTPClient(host)
		defer httpClient.CloseIdleConnections()
	}

	var lastErr error
	for attempt := 1; attempt <= maxFetchAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("fetch %s: %w", rawURL, err)
		}
		data, retryAfter, retryable, err := fetchOnce(ctx, httpClient, rawURL)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if !retryable || attempt == maxFetchAttempts || ctx.Err() != nil {
			return nil, err
		}
		if err := sleepWithContext(ctx, retryDelay(attempt, retryBase, retryAfter)); err != nil {
			return nil, fmt.Errorf("fetch %s: %w", rawURL, err)
		}
	}
	return nil, lastErr
}

func fetchOnce(ctx context.Context, httpClient *http.Client, rawURL string) ([]byte, string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		return nil, "", false, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		retryable := !errors.Is(err, errPermanent) && ctx.Err() == nil
		return nil, "", retryable, fmt.Errorf("fetch %s: %w", rawURL, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		finalURL := req.URL
		if resp.Request != nil && resp.Request.URL != nil {
			finalURL = resp.Request.URL
		}
		err := fmt.Errorf("unexpected HTTP status %d for %s", resp.StatusCode, finalURL.String())
		return nil, resp.Header.Get("Retry-After"), isRetryableStatus(resp.StatusCode), err
	}

	data, err := readBounded(resp.Body)
	if err != nil {
		retryable := !errors.Is(err, errPermanent) && ctx.Err() == nil
		return nil, "", retryable, err
	}
	return data, "", false, nil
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
	raw, err := io.ReadAll(&io.LimitedReader{R: r, N: maxBytes + 1})
	if err != nil {
		return nil, fmt.Errorf("read payload: %w", err)
	}
	if len(raw) > maxBytes {
		return nil, fmt.Errorf("%w: payload exceeds maximum allowed size of %d bytes", errPermanent, maxBytes)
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

func validateRemoteURL(rawURL, host string) (*url.URL, error) {
	if unsafeURLCharsRE.MatchString(rawURL) || hasForbiddenUnicode(rawURL) {
		return nil, fmt.Errorf("%w: unsafe characters in URL: %q", errPermanent, rawURL)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid URL %q: %w", errPermanent, rawURL, err)
	}
	if parsed.Scheme != "https" || parsed.Host != host || parsed.User != nil || parsed.Opaque != "" {
		return nil, fmt.Errorf("%w: untrusted URL origin: %q", errPermanent, rawURL)
	}
	return parsed, nil
}

func validateArticleURL(rawURL, host string) error {
	parsed, err := validateRemoteURL(rawURL, host)
	if err != nil {
		return err
	}
	rawPath, ok := strings.CutPrefix(rawURL, "https://"+host)
	if !ok || rawPath != parsed.Path || strings.Contains(rawPath, "//") || !allowedArticlePathRE.MatchString(rawPath) {
		return fmt.Errorf("article URL must be a canonical %q path: %q", allowedPathPrefix, rawURL)
	}
	for seg := range strings.SplitSeq(rawPath, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("article URL must be a canonical %q path: %q", allowedPathPrefix, rawURL)
		}
	}
	return nil
}

func validateArticleDate(raw string) (time.Time, string, error) {
	if len(raw) == len(time.DateOnly) {
		t, err := time.Parse(time.DateOnly, raw)
		if err != nil {
			return time.Time{}, "", fmt.Errorf("invalid article date: %w", err)
		}
		utc := t.UTC()
		return utc, utc.Format(time.DateOnly), nil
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

func parseArticle(item rawArticle, host string) (parsedArticle, error) {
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
	if err := validateArticleURL(*item.URL, host); err != nil {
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
		article: article{
			title: escapedTitle,
			url:   *item.URL,
			date:  displayDate,
		},
	}, nil
}

func locateMarkers(text, readmePath string) (start, end int, err error) {
	if strings.Count(text, startMarker) != 1 || strings.Count(text, endMarker) != 1 {
		return 0, 0, fmt.Errorf("expected exactly one %q and one %q in %s", startMarker, endMarker, readmePath)
	}
	start = strings.Index(text, startMarker)
	end = strings.Index(text, endMarker)
	if start >= end {
		return 0, 0, fmt.Errorf("marker %q must appear before %q in %s", startMarker, endMarker, readmePath)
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

func createRootTemp(root *os.Root, base string) (*os.File, string, error) {
	for range maxTempCreateTries {
		name := "." + base + "." + rand.Text() + ".tmp"
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return f, name, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	return nil, "", errors.New("exhausted unique temp file attempts")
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

	tmp, tmpBase, err := createRootTemp(root, base)
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = root.Remove(tmpBase)
		}
	}()

	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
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
