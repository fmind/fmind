package main

import (
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func sampleArticle(date, slug, title, rawURL string) rawArticle {
	return rawArticle{
		Date:  new(date),
		Slug:  new(slug),
		Title: new(title),
		URL:   new(rawURL),
	}
}

func newTestTLSClient(t *testing.T, srv *httptest.Server) (*http.Client, string) {
	t.Helper()
	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	client := buildHTTPClient(parsed.Host)
	baseTransport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	srvTransport, ok := srv.Client().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected server *http.Transport, got %T", srv.Client().Transport)
	}
	baseTransport.TLSClientConfig = srvTransport.TLSClientConfig.Clone()
	baseTransport.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	return client, parsed.Host
}

func TestUpdateReadmeSortedAndIdempotent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source := filepath.Join(dir, "profile.json")
	readme := filepath.Join(dir, "README.md")

	payload := struct {
		Articles []rawArticle `json:"articles"`
	}{
		Articles: []rawArticle{
			sampleArticle("2026-06-25T00:00:00Z", "oldest", "Oldest post", "https://www.fmind.dev/articles/oldest/"),
			sampleArticle("2026-08-16T00:00:00Z", "alpha-tie", "Alpha tie", "https://www.fmind.dev/articles/alpha-tie/"),
			sampleArticle("2026-09-20T00:00:00Z", "newest", "Newest post", "https://www.fmind.dev/articles/newest/"),
			sampleArticle("2026-08-16T00:00:00Z", "zeta-tie", "Zeta tie", "https://www.fmind.dev/articles/zeta-tie/"),
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	if err := os.WriteFile(source, raw, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	if err := os.WriteFile(readme, []byte("# Header\n\n<!-- articles:start -->\n\n- old\n\n<!-- articles:end -->\n\nFooter\n"), 0o600); err != nil {
		t.Fatalf("write readme: %v", err)
	}

	changed, err := updateReadme(t.Context(), updateOptions{source: source, readmePath: readme, limit: 3})
	if err != nil {
		t.Fatalf("updateReadme: %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true on first update")
	}

	gotBytes, err := os.ReadFile(readme)
	if err != nil {
		t.Fatalf("read readme: %v", err)
	}
	want := "# Header\n\n" +
		"<!-- articles:start -->\n\n" +
		"- [Newest post](https://www.fmind.dev/articles/newest/) (2026-09-20)\n" +
		"- [Zeta tie](https://www.fmind.dev/articles/zeta-tie/) (2026-08-16)\n" +
		"- [Alpha tie](https://www.fmind.dev/articles/alpha-tie/) (2026-08-16)\n\n" +
		"<!-- articles:end -->\n\n" +
		"Footer\n"
	if string(gotBytes) != want {
		t.Fatalf("readme mismatch:\ngot:\n%s\nwant:\n%s", gotBytes, want)
	}

	changedAgain, err := updateReadme(t.Context(), updateOptions{source: source, readmePath: readme, limit: 3})
	if err != nil {
		t.Fatalf("second updateReadme: %v", err)
	}
	if changedAgain {
		t.Fatal("expected changed=false on idempotent second update")
	}
}

func TestSortsSameDayTimestampsAndNormalizesOffsets(t *testing.T) {
	t.Parallel()
	raw := []rawArticle{
		sampleArticle("2026-10-02T09:00:00Z", "zeta", "Morning", "https://www.fmind.dev/articles/ok/"),
		sampleArticle("2026-10-02T12:30:00", "naive", "Noon naive", "https://www.fmind.dev/articles/naive/"),
		sampleArticle("2026-10-02T18:00:00Z", "alpha", "Evening", "https://www.fmind.dev/articles/ok/"),
		sampleArticle("2026-10-03T01:00:00Z", "utc-early", "UTC early", "https://www.fmind.dev/articles/ok/"),
		sampleArticle("2026-10-02T23:00:00-05:00", "offset-later", "Offset later", "https://www.fmind.dev/articles/ok/"),
	}

	got, err := selectArticles(raw, 5, allowedHost)
	if err != nil {
		t.Fatalf("selectArticles: %v", err)
	}
	want := []article{
		{title: "Offset later", url: "https://www.fmind.dev/articles/ok/", date: "2026-10-03"},
		{title: "UTC early", url: "https://www.fmind.dev/articles/ok/", date: "2026-10-03"},
		{title: "Evening", url: "https://www.fmind.dev/articles/ok/", date: "2026-10-02"},
		{title: "Noon naive", url: "https://www.fmind.dev/articles/naive/", date: "2026-10-02"},
		{title: "Morning", url: "https://www.fmind.dev/articles/ok/", date: "2026-10-02"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestSelectArticlesDeterministicWithoutSlug(t *testing.T) {
	t.Parallel()
	raw := []rawArticle{
		{Date: new("2026-10-02T00:00:00Z"), Title: new("Alpha"), URL: new("https://www.fmind.dev/articles/alpha/")},
		{Date: new("2026-10-02T00:00:00Z"), Title: new("Zeta"), URL: new("https://www.fmind.dev/articles/zeta/")},
	}
	got, err := selectArticles(raw, 2, allowedHost)
	if err != nil {
		t.Fatalf("selectArticles: %v", err)
	}
	if got[0].url != "https://www.fmind.dev/articles/zeta/" || got[1].url != "https://www.fmind.dev/articles/alpha/" {
		t.Fatalf("expected deterministic descending URL tie-break, got %+v", got)
	}
}

func TestEscapesMarkdownMetacharacters(t *testing.T) {
	t.Parallel()
	raw := []rawArticle{
		sampleArticle("2026-10-01", "a", "  Agent\t[v2]\n  notes  ", "https://www.fmind.dev/articles/a/"),
		sampleArticle("2026-10-02T12:30:00Z", "b", `Post\](https://evil.example) \[more\](https://phish.example)`, "https://www.fmind.dev/articles/b/"),
		sampleArticle("2026-10-03T00:00:00+00:00", "c", `Post\`, "https://www.fmind.dev/articles/c/"),
		sampleArticle("2026-10-04", "d", "Typing `dict[str, int]` in Python", "https://www.fmind.dev/articles/d/"),
		sampleArticle("2026-10-05", "e", "Code `\\` span", "https://www.fmind.dev/articles/e/"),
		sampleArticle("2026-10-06", "f", "Python *args and **kwargs", "https://www.fmind.dev/articles/f/"),
		sampleArticle("2026-10-07", "g", "Using __init__ and ~tilde~", "https://www.fmind.dev/articles/g/"),
		sampleArticle("2026-10-08", "h", "AI &amp; ML", "https://www.fmind.dev/articles/h/"),
	}

	got, err := selectArticles(raw, 8, allowedHost)
	if err != nil {
		t.Fatalf("selectArticles: %v", err)
	}
	wantTitles := []string{
		"AI &amp; ML",
		`Using \_\_init\_\_ and \~tilde\~`,
		`Python \*args and \*\*kwargs`,
		"Code \\`\\\\\\` span",
		"Typing \\`dict\\[str, int\\]\\` in Python",
		`Post\\`,
		`Post\\\](https://evil.example) \\\[more\\\](https://phish.example)`,
		`Agent \[v2\] notes`,
	}
	for i, want := range wantTitles {
		if got[i].title != want {
			t.Errorf("title[%d] = %q, want %q", i, got[i].title, want)
		}
	}
}

func TestRejectsBadURLsDatesTitlesAndTypes(t *testing.T) {
	t.Parallel()
	badURLs := []string{
		"http://www.fmind.dev/articles/x/",
		"https://evil.example/articles/x/",
		"https://WWW.FMIND.DEV/articles/x/",
		"https://www.fmind.dev:8443/articles/x/",
		"https://www.fmind.dev:/articles/x/",
		"https://" + "user" + ":" + "pass" + "@www.fmind.dev/articles/x/",
		"https://www.fmind.dev/other/x/",
		"https://www.fmind.dev/articles/",
		"https://www.fmind.dev/articles/../other/",
		"https://www.fmind.dev/articles/%2e%2e/other/",
		"https://www.fmind.dev/articles/./x/",
		"https://www.fmind.dev/articles//x/",
		`https://www.fmind.dev/articles/x\`,
		"https://www.fmind.dev/articles/x`y/",
		"https://www.fmind.dev/articles/x?next=https://evil.example",
		"https://www.fmind.dev/articles/x?",
		"https://www.fmind.dev/articles/x#frag",
		"https://www.fmind.dev/articles/x#",
		"https://www.fmind.dev/articles/x%00/",
		"https://www.fmind.dev/articles/x%0a/",
		"https://www.fmind.dev/articles/x%20/",
		"https://www.fmind.dev/articles/x%60/",
		"https://www.fmind.dev/articles/a%2fb/",
		"https://www.fmind.dev/articles/a%2Fb/",
		"https://www.fmind.dev/articles/%61/",
		"https://www.fmind.dev/%61rticles/x/",
		"https://www.fmind.dev/articles/x(1)/",
		"https://www.fmind.dev/articles/x y/",
		"https://www.fmind.dev/articles/&period;&period;/other/",
		"https://www.fmind.dev/articles/x&quest;next=https:&sol;&sol;evil.example",
		"https://www.fmind.dev/articles/x&num;frag",
		"https://www.fmind.dev/articles/x&#47;y/",
		"https://www.fmind.dev/articles/x&#x2f;y/",
		"https://www.fmind.dev/articles/a&amp;b/",
		"https://www.fmind.dev/articles/caf\u00e9/",
		"https://www.fmind.dev/articles/x\x9by/",
		"https://www.fmind.dev/articles/x\u009by/",
		"https://www.fmind.dev/articles/x\u202ey/",
	}
	for _, badURL := range badURLs {
		t.Run("url/"+badURL, func(t *testing.T) {
			t.Parallel()
			if _, err := selectArticles([]rawArticle{sampleArticle("2026-09-20", "x", "Ok", badURL)}, 3, allowedHost); err == nil {
				t.Fatalf("expected error for bad URL %q", badURL)
			}
		})
	}

	badDates := []string{"not-a-date", "2026-02-30", "2026-09-20garbage"}
	for _, d := range badDates {
		t.Run("date/"+d, func(t *testing.T) {
			t.Parallel()
			if _, err := selectArticles([]rawArticle{sampleArticle(d, "x", "Ok", "https://www.fmind.dev/articles/x/")}, 3, allowedHost); err == nil {
				t.Fatalf("expected error for bad date %q", d)
			}
		})
	}

	badTitles := []string{
		"   ",
		"<script>alert(1)</script>",
		"bad\x1btitle",
		"bad\x9btitle",
		"bad\u009btitle",
		"bad\u202etitle",
		"bad&#x202e;title",
		"bad&rlm;title",
		"bad&#x9b;title",
		"bad&#xD800;title",
		"bad&#x110000;title",
	}
	for _, title := range badTitles {
		t.Run("title/"+title, func(t *testing.T) {
			t.Parallel()
			if _, err := selectArticles([]rawArticle{sampleArticle("2026-09-20", "x", title, "https://www.fmind.dev/articles/x/")}, 3, allowedHost); err == nil {
				t.Fatalf("expected error for bad title %q", title)
			}
		})
	}

	badJSONs := []string{
		`[]`,
		`null`,
		`{}`,
		`{"articles":null}`,
		`{"articles":"not-a-list"}`,
		`{"articles":["not-an-object"]}`,
		`{"articles":[{"date":20260920,"slug":"x","title":"Ok","url":"https://www.fmind.dev/articles/x/"}]}`,
		`{"articles":[{"date":"2026-09-20","slug":"x","title":"Ok","url":123}]}`,
		`{"articles":[{"date":"2026-09-20","slug":"x","title":null,"url":"https://www.fmind.dev/articles/x/"}]}`,
		`{"articles":[{"date":"2026-09-20","slug":42,"title":"Ok","url":"https://www.fmind.dev/articles/x/"}]}`,
		`{"articles":[{"slug":"x","title":"Ok","url":"https://www.fmind.dev/articles/x/"}]}`,
		`{"articles":[{"date":null,"slug":"x","title":"Ok","url":"https://www.fmind.dev/articles/x/"}]}`,
		`{"articles":[{"date":"2026-09-20","slug":"x","title":"Ok"}]}`,
		`{"articles":[{"date":"2026-09-20","slug":"x","title":"Ok","url":null}]}`,
	}
	dir := t.TempDir()
	for i, body := range badJSONs {
		p := filepath.Join(dir, "bad-"+string(rune('a'+i))+".json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		if _, err := updateReadme(t.Context(), updateOptions{source: p, readmePath: writeValidReadme(t, dir), limit: 3}); err == nil {
			t.Errorf("expected error for JSON %s", body)
		}
	}

	if _, err := selectArticles(nil, 3, allowedHost); err == nil {
		t.Error("expected error for empty articles slice")
	}
	if _, err := selectArticles([]rawArticle{sampleArticle("2026-09-20", "x", "Ok", "https://www.fmind.dev/articles/x/")}, 0, allowedHost); err == nil {
		t.Error("expected error for limit=0")
	}
}

func TestLoadPayloadTLSRedirectsAndFailures(t *testing.T) {
	t.Parallel()
	var (
		mu          sync.Mutex
		seenTargets []string
		seenHeaders []string
	)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenTargets = append(seenTargets, r.URL.RequestURI())
		seenHeaders = append(seenHeaders, r.Header.Get("User-Agent")+"|"+r.Header.Get("Accept"))
		mu.Unlock()
		switch r.URL.Path {
		case "/api/profile":
			http.Redirect(w, r, "/api/v2/profile?v=1&lang=en", http.StatusFound)
		case "/api/v2/profile":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"articles":[{"date":"2026-09-20T00:00:00Z","slug":"ok","title":"Ok","url":"https://www.fmind.dev/articles/ok/"}]}`))
		case "/cross-host":
			http.Redirect(w, r, "https://evil.example/api/profile", http.StatusFound)
		case "/downgrade":
			http.Redirect(w, r, "http://"+r.Host+"/api/v2/profile", http.StatusFound)
		case "/missing-loc":
			w.WriteHeader(http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/hop-1":
			http.Redirect(w, r, "/hop-2", http.StatusFound)
		case "/hop-2":
			http.Redirect(w, r, "/hop-3", http.StatusFound)
		case "/hop-3":
			http.Redirect(w, r, "/hop-4", http.StatusFound)
		case "/hop-4":
			http.Redirect(w, r, "/hop-5", http.StatusFound)
		case "/hop-5":
			http.Redirect(w, r, "/api/v2/profile", http.StatusFound)
		case "/hop-0":
			http.Redirect(w, r, "/hop-1", http.StatusFound)
		case "/redirect-500":
			http.Redirect(w, r, "/err-500", http.StatusFound)
		case "/err-500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"articles":[]}`))
		case "/err-404":
			w.WriteHeader(http.StatusNotFound)
		case "/oversized":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"a":"` + strings.Repeat("x", maxBytes) + `"}`))
		case "/truncated":
			w.Header().Set("Content-Length", "50")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)

	client, host := newTestTLSClient(t, srv)
	articles, err := loadPayload(t.Context(), srv.URL+"/api/profile", client, host, time.Millisecond)
	if err != nil {
		t.Fatalf("loadPayload redirect success: %v", err)
	}
	if len(articles) != 1 || articles[0].Slug == nil || *articles[0].Slug != "ok" {
		t.Fatalf("unexpected articles: %+v", articles)
	}
	mu.Lock()
	targets := slices.Clone(seenTargets)
	headers := slices.Clone(seenHeaders)
	mu.Unlock()
	if len(targets) != 2 || targets[0] != "/api/profile" || targets[1] != "/api/v2/profile?v=1&lang=en" {
		t.Fatalf("unexpected targets: %v", targets)
	}
	for _, hdr := range headers {
		if hdr != userAgent+"|application/json" {
			t.Fatalf("unexpected headers: %q", hdr)
		}
	}

	if _, err := loadPayload(t.Context(), srv.URL+"/hop-1", client, host, time.Millisecond); err != nil {
		t.Fatalf("5-redirect chain should succeed, got %v", err)
	}

	failCases := []struct {
		path    string
		wantErr string
	}{
		{"/cross-host", "untrusted URL origin"},
		{"/downgrade", "untrusted URL origin"},
		{"/missing-loc", "unexpected HTTP status 302"},
		{"/hop-0", "too many redirects"},
		{"/loop", "too many redirects"},
		{"/redirect-500", "/err-500"},
		{"/err-500", "unexpected HTTP status 500"},
		{"/err-404", "unexpected HTTP status 404"},
		{"/oversized", "exceeds maximum allowed size"},
		{"/truncated", "EOF"},
	}
	for _, tc := range failCases {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			_, err := loadPayload(t.Context(), srv.URL+tc.path, client, host, time.Millisecond)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErr)) {
				t.Fatalf("loadPayload(%s) err = %v, want substring %q", tc.path, err, tc.wantErr)
			}
		})
	}

	dir := t.TempDir()
	bigFile := filepath.Join(dir, "big.json")
	if err := os.WriteFile(bigFile, []byte(`{"a":"`+strings.Repeat("x", maxBytes)+`"}`), 0o600); err != nil {
		t.Fatalf("write big file: %v", err)
	}
	if _, err := loadPayload(t.Context(), bigFile, nil, allowedHost, time.Millisecond); err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
		t.Fatalf("oversized local file err = %v", err)
	}

	for _, badSource := range []string{"http://www.fmind.dev/api/profile", "https://evil.example/api/profile"} {
		if _, err := loadPayload(t.Context(), badSource, nil, allowedHost, time.Millisecond); err == nil || !strings.Contains(err.Error(), "untrusted URL origin") {
			t.Fatalf("bad source %q err = %v", badSource, err)
		}
	}
}

func TestFetchHTTPSRetriesAndBackoffDeterministic(t *testing.T) {
	t.Parallel()

	t.Run("recovers after transient 429 and 503 with Retry-After", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			attempts := 0
			start := time.Now()
			client := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					attempts++
					switch attempts {
					case 1:
						return &http.Response{
							StatusCode: http.StatusTooManyRequests,
							Header:     http.Header{"Retry-After": {"2"}},
							Body:       io.NopCloser(strings.NewReader("rate limited")),
							Request:    req,
						}, nil
					case 2:
						return &http.Response{
							StatusCode: http.StatusServiceUnavailable,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader("deploying")),
							Request:    req,
						}, nil
					default:
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader(`{"articles":[{"date":"2026-09-20","slug":"ok","title":"Ok","url":"https://www.fmind.dev/articles/ok/"}]}`)),
							Request:    req,
						}, nil
					}
				}),
			}

			articles, err := loadPayload(t.Context(), defaultSource, client, allowedHost, 0)
			if err != nil {
				t.Fatalf("expected recovery after retries, got %v", err)
			}
			if attempts != 3 || len(articles) != 1 {
				t.Fatalf("attempts=%d articles=%d, want 3 and 1", attempts, len(articles))
			}
			elapsed := time.Since(start)
			if elapsed < 2500*time.Millisecond || elapsed > 3100*time.Millisecond {
				t.Fatalf("elapsed=%v, want within [2.5s, 3.1s] (2s Retry-After + [0.5s, 1s] jittered backoff)", elapsed)
			}
		})
	})

	t.Run("does not retry permanent 404 or policy error", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				rt   roundTripFunc
			}{
				{
					name: "404",
					rt: func(req *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: http.StatusNotFound,
							Header:     make(http.Header),
							Body:       io.NopCloser(strings.NewReader("not found")),
							Request:    req,
						}, nil
					},
				},
				{
					name: "permanent dial refusal",
					rt: func(*http.Request) (*http.Response, error) {
						return nil, errors.Join(errPermanent, errors.New("disallowed IP"))
					},
				},
			} {
				attempts := 0
				client := &http.Client{
					Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
						attempts++
						return tc.rt(req)
					}),
				}
				if _, err := loadPayload(t.Context(), defaultSource, client, allowedHost, 0); err == nil {
					t.Fatalf("%s: expected error", tc.name)
				}
				if attempts != 1 {
					t.Fatalf("%s: attempts = %d, want 1 (no retry)", tc.name, attempts)
				}
			}
		})
	})

	t.Run("stops retrying when context is canceled during backoff", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			attempts := 0
			client := &http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					attempts++
					go func() {
						time.Sleep(100 * time.Millisecond)
						cancel()
					}()
					return &http.Response{
						StatusCode: http.StatusBadGateway,
						Header:     http.Header{"Retry-After": {"4"}},
						Body:       io.NopCloser(strings.NewReader("bad gateway")),
						Request:    req,
					}, nil
				}),
			}

			_, err := loadPayload(ctx, defaultSource, client, allowedHost, 0)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
			if attempts != 1 {
				t.Fatalf("attempts = %d, want 1", attempts)
			}
		})
	})
}

func TestHTTPClientHardening(t *testing.T) {
	t.Parallel()
	client := buildHTTPClient(allowedHost)
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	if transport.TLSClientConfig == nil || transport.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Fatalf("expected TLS 1.2 minimum, got %+v", transport.TLSClientConfig)
	}
	if !transport.DisableCompression {
		t.Fatal("expected DisableCompression=true")
	}
	if transport.Proxy != nil {
		t.Fatal("expected Proxy=nil to prevent ambient proxy SSRF bypass")
	}
}

func TestUpdateReadmeSymlinkModeAndMarkers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(source, []byte(`{"articles":[{"date":"2026-09-20","slug":"ok","title":"Ok","url":"https://www.fmind.dev/articles/ok/"}]}`), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}

	original := "<!-- articles:start -->\n\n- old\n\n<!-- articles:end -->\n"
	if runtime.GOOS != "windows" {
		target := filepath.Join(dir, "target.md")
		link := filepath.Join(dir, "link.md")
		if err := os.WriteFile(target, []byte(original), 0o600); err != nil {
			t.Fatalf("write target: %v", err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if _, err := updateReadme(t.Context(), updateOptions{source: source, readmePath: link, limit: 3}); err == nil || !strings.Contains(err.Error(), "non-regular") {
			t.Fatalf("expected non-regular file refusal, got %v", err)
		}

		readme := filepath.Join(dir, "README.md")
		if err := os.WriteFile(readme, []byte(original), 0o640); err != nil {
			t.Fatalf("write readme: %v", err)
		}
		if _, err := updateReadme(t.Context(), updateOptions{source: source, readmePath: readme, limit: 3}); err != nil {
			t.Fatalf("updateReadme: %v", err)
		}
		st, err := os.Stat(readme)
		if err != nil {
			t.Fatalf("stat readme: %v", err)
		}
		if st.Mode().Perm() != 0o640 {
			t.Fatalf("mode = %o, want 0640", st.Mode().Perm())
		}
	}

	// Trailing slash on a directory that contains a same-named file must fail closed, never mutate the inner file.
	subDir := filepath.Join(dir, "docs")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatalf("mkdir docs: %v", err)
	}
	innerFile := filepath.Join(subDir, "docs")
	if err := os.WriteFile(innerFile, []byte(original), 0o600); err != nil {
		t.Fatalf("write inner file: %v", err)
	}
	for _, badPath := range []string{
		subDir + string(os.PathSeparator),
		subDir,
		".",
		filepath.Join(subDir, ".."),
		string(os.PathSeparator),
	} {
		if _, err := updateReadme(t.Context(), updateOptions{source: source, readmePath: badPath, limit: 3}); err == nil {
			t.Errorf("expected path error for %q", badPath)
		}
	}
	gotInner, err := os.ReadFile(innerFile)
	if err != nil {
		t.Fatalf("read inner file: %v", err)
	}
	if string(gotInner) != original {
		t.Fatalf("trailing-slash path mutated inner file: %s", gotInner)
	}

	badDocs := map[string]string{
		"missing.md":   "# No markers\n",
		"dup_start.md": "<!-- articles:start -->\n<!-- articles:start -->\n<!-- articles:end -->\n",
		"dup_end.md":   "<!-- articles:start -->\n<!-- articles:end -->\n<!-- articles:end -->\n",
		"reversed.md":  "<!-- articles:end -->\n<!-- articles:start -->\n",
	}
	for name, content := range badDocs {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if _, err := updateReadme(t.Context(), updateOptions{source: source, readmePath: p, limit: 3}); err == nil {
			t.Errorf("expected marker error for %s", name)
		}
	}
}

func TestUpdateReadmeCheckOnlyAndEarlyValidation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	readme := writeValidReadme(t, dir)
	source := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(source, []byte(`{"articles":[{"date":"2026-09-20","slug":"ok","title":"Ok","url":"https://www.fmind.dev/articles/ok/"}]}`), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}

	if _, err := updateReadme(t.Context(), updateOptions{source: filepath.Join(dir, "missing.json"), readmePath: readme, limit: 0}); err == nil || !strings.Contains(err.Error(), "limit must be positive") {
		t.Fatalf("expected early limit error, got %v", err)
	}
	if _, err := updateReadme(t.Context(), updateOptions{source: "", readmePath: readme, limit: 3}); err == nil || !strings.Contains(err.Error(), "source must not be empty") {
		t.Fatalf("expected early source error, got %v", err)
	}

	changed, err := updateReadme(t.Context(), updateOptions{source: source, readmePath: readme, limit: 3, checkOnly: true})
	if err != nil || !changed {
		t.Fatalf("check-only got changed=%v err=%v, want true/nil", changed, err)
	}
	content, err := os.ReadFile(readme)
	if err != nil {
		t.Fatalf("read readme: %v", err)
	}
	if !strings.Contains(string(content), "- old") {
		t.Fatalf("check-only modified file: %s", content)
	}
}

func TestPinnedDialContextBlocksNonGlobalIPs(t *testing.T) {
	t.Parallel()
	disallowed := []string{
		"127.0.0.1",
		"::1",
		"::127.0.0.1",
		"10.0.0.1",
		"192.168.1.1",
		"fc00::1",
		"fec0::1",
		"169.254.169.254",
		"fe80::1%eth0",
		"fd00:ec2::254",
		"100.64.0.1",
		"64:ff9b::1",
		"2001::1",
		"2001:2::1",
		"2001:20::1",
		"2002:a9fe:a9fe::",
		"::ffff:127.0.0.1",
		"::ffff:0:1.2.3.4",
	}
	for _, rawIP := range disallowed {
		addr := netip.MustParseAddr(rawIP)
		if !isDisallowedIP(addr) {
			t.Errorf("expected %s to be disallowed", rawIP)
		}
		dialFn := pinnedDialContext((&net.Dialer{Timeout: time.Second}).DialContext, func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{addr}, nil
		})
		if conn, err := dialFn(t.Context(), "tcp", "www.fmind.dev:443"); err == nil || !strings.Contains(err.Error(), "disallowed IP") {
			if conn != nil {
				_ = conn.Close()
			}
			t.Errorf("dial(%s): expected disallowed IP error, got %v", rawIP, err)
		}
	}

	mixedDial := pinnedDialContext((&net.Dialer{Timeout: time.Second}).DialContext, func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.2")}, nil
	})
	if conn, err := mixedDial(t.Context(), "tcp", "www.fmind.dev:443"); err == nil || !strings.Contains(err.Error(), "disallowed IP") {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("mixed public+private DNS should fail closed, got %v", err)
	}

	emptyDial := pinnedDialContext((&net.Dialer{Timeout: time.Second}).DialContext, func(context.Context, string, string) ([]netip.Addr, error) {
		return nil, nil
	})
	if conn, err := emptyDial(t.Context(), "tcp", "www.fmind.dev:443"); err == nil || !strings.Contains(err.Error(), "no addresses") {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("empty DNS should fail closed, got %v", err)
	}

	for _, rawIP := range []string{"93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"} {
		addr := netip.MustParseAddr(rawIP)
		if isDisallowedIP(addr) {
			t.Errorf("expected public IP %s to be allowed", rawIP)
		}
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		dialed := false
		allowDial := pinnedDialContext(func(context.Context, string, string) (net.Conn, error) {
			dialed = true
			return nil, errors.New("should not dial canceled context")
		}, func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{addr}, nil
		})
		if _, err := allowDial(canceledCtx, "tcp", "www.fmind.dev:443"); !errors.Is(err, context.Canceled) {
			t.Errorf("public IP %s should pass validation and short-circuit canceled ctx, got %v", rawIP, err)
		}
		if dialed {
			t.Errorf("public IP %s invoked dialer despite canceled context", rawIP)
		}
	}
}

func TestPinnedDialContextInterleaveFallbackAndNetworkMapping(t *testing.T) {
	t.Parallel()
	var (
		gotIPNet string
		tried    []string
	)
	v6a := netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1946")
	v6b := netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1947")
	v4 := netip.MustParseAddr("93.184.216.34")

	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})

	dialFn := pinnedDialContext(func(ctx context.Context, _, addr string) (net.Conn, error) {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			t.Errorf("expected bounded per-attempt deadline for multi-address dial %s", addr)
		}
		tried = append(tried, addr)
		if len(tried) == 1 {
			return nil, errors.New("simulated ipv6 blackhole")
		}
		return clientConn, nil
	}, func(_ context.Context, ipNet, _ string) ([]netip.Addr, error) {
		gotIPNet = ipNet
		return []netip.Addr{v6a, v6b, v4}, nil
	})

	conn, err := dialFn(t.Context(), "tcp", "www.fmind.dev:443")
	if err != nil {
		t.Fatalf("fallback dial failed: %v", err)
	}
	if conn != clientConn {
		t.Fatalf("expected fallback connection, got %v", conn)
	}
	if gotIPNet != "ip" {
		t.Fatalf("ipNet = %q, want ip", gotIPNet)
	}
	wantTried := []string{"[2606:2800:220:1:248:1893:25c8:1946]:443", "93.184.216.34:443"}
	if !slices.Equal(tried, wantTried) {
		t.Fatalf("dial order = %v, want %v (IPv6/IPv4 interleaved)", tried, wantTried)
	}

	for tcpNet, wantNet := range map[string]string{"tcp4": "ip4", "tcp6": "ip6"} {
		var seen string
		mapped := pinnedDialContext(func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("stop")
		}, func(_ context.Context, ipNet, _ string) ([]netip.Addr, error) {
			seen = ipNet
			return []netip.Addr{v4}, nil
		})
		_, _ = mapped(t.Context(), tcpNet, "www.fmind.dev:443")
		if seen != wantNet {
			t.Errorf("network %s mapped to %q, want %q", tcpNet, seen, wantNet)
		}
	}
}

func writeValidReadme(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "valid-"+strings.ReplaceAll(t.Name(), "/", "_")+".md")
	if err := os.WriteFile(p, []byte("<!-- articles:start -->\n\n- old\n\n<!-- articles:end -->\n"), 0o600); err != nil {
		t.Fatalf("write valid readme: %v", err)
	}
	return p
}
