package profileops

import (
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"errors"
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
	"time"
)

func sampleArticle(date, slug, title, rawURL string) RawArticle {
	return RawArticle{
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
	client := buildHTTPClient(parsed.Host, nil)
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
		Articles []RawArticle `json:"articles"`
	}{
		Articles: []RawArticle{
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

	changed, err := UpdateReadme(t.Context(), UpdateOptions{Source: source, ReadmePath: readme, Limit: 3})
	if err != nil {
		t.Fatalf("UpdateReadme: %v", err)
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

	changedAgain, err := UpdateReadme(t.Context(), UpdateOptions{Source: source, ReadmePath: readme, Limit: 3})
	if err != nil {
		t.Fatalf("second UpdateReadme: %v", err)
	}
	if changedAgain {
		t.Fatal("expected changed=false on idempotent second update")
	}
}

func TestSortsSameDayTimestampsAndNormalizesOffsets(t *testing.T) {
	t.Parallel()
	raw := []RawArticle{
		sampleArticle("2026-10-02T09:00:00Z", "zeta", "Morning", "https://www.fmind.dev/articles/ok/"),
		sampleArticle("2026-10-02T18:00:00Z", "alpha", "Evening", "https://www.fmind.dev/articles/ok/"),
		sampleArticle("2026-10-03T01:00:00Z", "utc-early", "UTC early", "https://www.fmind.dev/articles/ok/"),
		sampleArticle("2026-10-02T23:00:00-05:00", "offset-later", "Offset later", "https://www.fmind.dev/articles/ok/"),
	}

	got, err := SelectArticles(raw, 4, AllowedHost)
	if err != nil {
		t.Fatalf("SelectArticles: %v", err)
	}
	want := []Article{
		{Title: "Offset later", URL: "https://www.fmind.dev/articles/ok/", Date: "2026-10-03"},
		{Title: "UTC early", URL: "https://www.fmind.dev/articles/ok/", Date: "2026-10-03"},
		{Title: "Evening", URL: "https://www.fmind.dev/articles/ok/", Date: "2026-10-02"},
		{Title: "Morning", URL: "https://www.fmind.dev/articles/ok/", Date: "2026-10-02"},
	}
	if len(got) != len(want) {
		t.Fatalf("len=%d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestEscapesMarkdownMetacharacters(t *testing.T) {
	t.Parallel()
	raw := []RawArticle{
		sampleArticle("2026-10-01", "a", "  Agent\t[v2]\n  notes  ", "https://www.fmind.dev/articles/a/"),
		sampleArticle("2026-10-02T12:30:00Z", "b", `Post\](https://evil.example) \[more\](https://phish.example)`, "https://www.fmind.dev/articles/b/"),
		sampleArticle("2026-10-03T00:00:00+00:00", "c", `Post\`, "https://www.fmind.dev/articles/c/"),
		sampleArticle("2026-10-04", "d", "Typing `dict[str, int]` in Python", "https://www.fmind.dev/articles/d/"),
		sampleArticle("2026-10-05", "e", "Code `\\` span", "https://www.fmind.dev/articles/e/"),
		sampleArticle("2026-10-06", "f", "Python *args and **kwargs", "https://www.fmind.dev/articles/f/"),
		sampleArticle("2026-10-07", "g", "Using __init__ and ~tilde~", "https://www.fmind.dev/articles/g/"),
		sampleArticle("2026-10-08", "h", "AI &amp; ML", "https://www.fmind.dev/articles/h/"),
	}

	got, err := SelectArticles(raw, 8, AllowedHost)
	if err != nil {
		t.Fatalf("SelectArticles: %v", err)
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
		if got[i].Title != want {
			t.Errorf("title[%d] = %q, want %q", i, got[i].Title, want)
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
			if _, err := SelectArticles([]RawArticle{sampleArticle("2026-09-20", "x", "Ok", badURL)}, 3, AllowedHost); err == nil {
				t.Fatalf("expected error for bad URL %q", badURL)
			}
		})
	}

	badDates := []string{"not-a-date", "2026-02-30", "2026-09-20garbage"}
	for _, d := range badDates {
		t.Run("date/"+d, func(t *testing.T) {
			t.Parallel()
			if _, err := SelectArticles([]RawArticle{sampleArticle(d, "x", "Ok", "https://www.fmind.dev/articles/x/")}, 3, AllowedHost); err == nil {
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
			if _, err := SelectArticles([]RawArticle{sampleArticle("2026-09-20", "x", title, "https://www.fmind.dev/articles/x/")}, 3, AllowedHost); err == nil {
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
	}
	dir := t.TempDir()
	for i, body := range badJSONs {
		p := filepath.Join(dir, "bad-"+string(rune('a'+i))+".json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		if _, err := UpdateReadme(t.Context(), UpdateOptions{Source: p, ReadmePath: writeValidReadme(t, dir), Limit: 3}); err == nil {
			t.Errorf("expected error for JSON %s", body)
		}
	}

	if _, err := SelectArticles(nil, 3, AllowedHost); err == nil {
		t.Error("expected error for empty articles slice")
	}
	if _, err := SelectArticles([]RawArticle{sampleArticle("2026-09-20", "x", "Ok", "https://www.fmind.dev/articles/x/")}, 0, AllowedHost); err == nil {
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
		case "/err-500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"articles":[]}`))
		case "/oversized":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"a":"` + strings.Repeat("x", MaxBytes) + `"}`))
		case "/truncated":
			w.Header().Set("Content-Length", "50")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)

	client, host := newTestTLSClient(t, srv)
	articles, err := LoadPayload(t.Context(), srv.URL+"/api/profile", client, host)
	if err != nil {
		t.Fatalf("LoadPayload redirect success: %v", err)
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
		if hdr != "fmind-profile-updater|application/json" {
			t.Fatalf("unexpected headers: %q", hdr)
		}
	}

	failCases := []struct {
		path    string
		wantErr string
	}{
		{"/cross-host", "untrusted URL origin"},
		{"/downgrade", "untrusted URL origin"},
		{"/missing-loc", "unexpected HTTP status 302"},
		{"/loop", "too many redirects"},
		{"/err-500", "unexpected HTTP status 500"},
		{"/oversized", "exceeds maximum allowed size"},
		{"/truncated", "EOF"},
	}
	for _, tc := range failCases {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			_, err := LoadPayload(t.Context(), srv.URL+tc.path, client, host)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErr)) {
				t.Fatalf("LoadPayload(%s) err = %v, want substring %q", tc.path, err, tc.wantErr)
			}
		})
	}

	dir := t.TempDir()
	bigFile := filepath.Join(dir, "big.json")
	if err := os.WriteFile(bigFile, []byte(`{"a":"`+strings.Repeat("x", MaxBytes)+`"}`), 0o600); err != nil {
		t.Fatalf("write big file: %v", err)
	}
	if _, err := LoadPayload(t.Context(), bigFile, nil, AllowedHost); err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
		t.Fatalf("oversized local file err = %v", err)
	}

	for _, badSource := range []string{"http://www.fmind.dev/api/profile", "https://evil.example/api/profile"} {
		if _, err := LoadPayload(t.Context(), badSource, nil, AllowedHost); err == nil || !strings.Contains(err.Error(), "untrusted URL origin") {
			t.Fatalf("bad source %q err = %v", badSource, err)
		}
	}
}

func TestHTTPClientHardeningAndProxyScheme(t *testing.T) {
	t.Parallel()
	client := NewHTTPClient(func(*http.Request) (*url.URL, error) {
		return url.Parse("socks5://" + "user" + ":" + "secret" + "@proxy.internal:1080")
	})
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

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, DefaultSource, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if _, err := transport.Proxy(req); err == nil || !strings.Contains(err.Error(), "unsupported proxy scheme") {
		t.Fatalf("expected unsupported proxy scheme error, got %v", err)
	} else if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "user") {
		t.Fatalf("proxy error leaked credentials: %v", err)
	}

	for _, scheme := range []string{"http", "https"} {
		pClient := NewHTTPClient(func(*http.Request) (*url.URL, error) {
			return url.Parse(scheme + "://proxy.internal:8080")
		})
		pTransport, ok := pClient.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("expected *http.Transport, got %T", pClient.Transport)
		}
		got, err := pTransport.Proxy(req)
		if err != nil || got == nil || got.Scheme != scheme {
			t.Fatalf("scheme %s: got=%v err=%v", scheme, got, err)
		}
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
		if _, err := UpdateReadme(t.Context(), UpdateOptions{Source: source, ReadmePath: link, Limit: 3}); err == nil || !strings.Contains(err.Error(), "non-regular") {
			t.Fatalf("expected non-regular file refusal, got %v", err)
		}

		readme := filepath.Join(dir, "README.md")
		if err := os.WriteFile(readme, []byte(original), 0o640); err != nil {
			t.Fatalf("write readme: %v", err)
		}
		if _, err := UpdateReadme(t.Context(), UpdateOptions{Source: source, ReadmePath: readme, Limit: 3}); err != nil {
			t.Fatalf("UpdateReadme: %v", err)
		}
		st, err := os.Stat(readme)
		if err != nil {
			t.Fatalf("stat readme: %v", err)
		}
		if st.Mode().Perm() != 0o640 {
			t.Fatalf("mode = %o, want 0640", st.Mode().Perm())
		}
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
		if _, err := UpdateReadme(t.Context(), UpdateOptions{Source: source, ReadmePath: p, Limit: 3}); err == nil {
			t.Errorf("expected marker error for %s", name)
		}
	}
}

func TestUpdateReadmeCheckOnlyAndEarlyLimitValidation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	readme := writeValidReadme(t, dir)
	source := filepath.Join(dir, "profile.json")
	if err := os.WriteFile(source, []byte(`{"articles":[{"date":"2026-09-20","slug":"ok","title":"Ok","url":"https://www.fmind.dev/articles/ok/"}]}`), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}

	if _, err := UpdateReadme(t.Context(), UpdateOptions{Source: filepath.Join(dir, "missing.json"), ReadmePath: readme, Limit: 0}); err == nil || !strings.Contains(err.Error(), "limit must be positive") {
		t.Fatalf("expected early limit error, got %v", err)
	}

	changed, err := UpdateReadme(t.Context(), UpdateOptions{Source: source, ReadmePath: readme, Limit: 3, CheckOnly: true})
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
		"10.0.0.1",
		"192.168.1.1",
		"fc00::1",
		"169.254.169.254",
		"fe80::1%eth0",
		"fd00:ec2::254",
		"100.64.0.1",
		"64:ff9b::1",
		"::ffff:127.0.0.1",
		"::ffff:0:1.2.3.4",
	}
	for _, rawIP := range disallowed {
		addr := netip.MustParseAddr(rawIP)
		if !isDisallowedIP(addr) {
			t.Errorf("expected %s to be disallowed", rawIP)
		}
		dialFn := pinnedDialContext(&net.Dialer{Timeout: time.Second}, func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{addr}, nil
		})
		if conn, err := dialFn(t.Context(), "tcp", "www.fmind.dev:443"); err == nil || !strings.Contains(err.Error(), "disallowed IP") {
			if conn != nil {
				_ = conn.Close()
			}
			t.Errorf("dial(%s): expected disallowed IP error, got %v", rawIP, err)
		}
	}

	mixedDial := pinnedDialContext(&net.Dialer{Timeout: time.Second}, func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.2")}, nil
	})
	if conn, err := mixedDial(t.Context(), "tcp", "www.fmind.dev:443"); err == nil || !strings.Contains(err.Error(), "disallowed IP") {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("mixed public+private DNS should fail closed, got %v", err)
	}

	emptyDial := pinnedDialContext(&net.Dialer{Timeout: time.Second}, func(context.Context, string, string) ([]netip.Addr, error) {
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
		allowDial := pinnedDialContext(&net.Dialer{Timeout: time.Second}, func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{addr}, nil
		})
		if _, err := allowDial(canceledCtx, "tcp", "www.fmind.dev:443"); !errors.Is(err, context.Canceled) {
			t.Errorf("public IP %s should pass validation to dialer, got %v", rawIP, err)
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
