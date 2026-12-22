package api

import (
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"ai-chat/internal/auth"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/mock"
)

const testOwner = "owner@example.com"

func testSPA() fstest.MapFS {
	return fstest.MapFS{
		"index.html":      {Data: []byte("<!doctype html><title>app</title>")},
		"assets/app.js":   {Data: []byte("console.log(1)")},
		"share-init.js":   {Data: []byte("/* share init */")},
		"theme-init.js":   {Data: []byte("/* theme */")},
		"favicon.svg":     {Data: []byte("<svg/>")},
		"privacy.html":    {Data: []byte("<!doctype html><title>개인정보 처리방침</title>")},
		"build-id.txt":    {Data: []byte("b1")},
		"assets/style.cs": {Data: []byte("x")},
	}
}

// ownerHits counts requests that reached the owner mux (past the route
// marker and owner auth).
type ownerHits struct {
	next http.Handler
	n    int
}

func (o *ownerHits) ServeHTTP(w http.ResponseWriter, r *http.Request) { o.n++; o.next.ServeHTTP(w, r) }

// testRoot builds the production root: owner chain + public chain.
func testRoot(t *testing.T, s *Server, required bool) (http.Handler, *ownerHits) {
	t.Helper()
	mux := http.NewServeMux()
	s.Register(mux)
	mux.Handle("/", SPAHandler(testSPA()))
	hits := &ownerHits{next: mux}
	return NewRoot(RootConfig{Owner: hits, Public: s.GuestHandler(testSPA()),
		Auth:        auth.Options{Header: "X-Auth-Request-Email", AllowedEmails: []string{testOwner}},
		RouteHeader: "X-AI-Chat-Route", RouteHeaderRequired: required}), hits
}

func serve(h http.Handler, method, target string, hdr map[string][]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for k, vs := range hdr {
		for _, v := range vs {
			r.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// ownerRoutes are every owner route (method, path).
var ownerRoutes = [][2]string{
	{"GET", "/api/me"}, {"GET", "/api/models"}, {"GET", "/api/conversations"}, {"POST", "/api/conversations"},
	{"GET", "/api/conversations/00000000-0000-0000-0000-000000000001"}, {"PATCH", "/api/conversations/00000000-0000-0000-0000-000000000001"},
	{"DELETE", "/api/conversations/00000000-0000-0000-0000-000000000001"}, {"POST", "/api/conversations/00000000-0000-0000-0000-000000000001/messages"},
	{"POST", "/api/conversations/00000000-0000-0000-0000-000000000001/regenerate"}, {"POST", "/api/conversations/00000000-0000-0000-0000-000000000001/edit"},
	{"POST", "/api/attachments"}, {"GET", "/api/attachments/00000000-0000-0000-0000-000000000001"},
	{"GET", "/api/messages/00000000-0000-0000-0000-000000000001/search-suggestion"},
	{"GET", "/api/share/settings"}, {"PUT", "/api/share/settings"}, {"GET", "/api/share/links"}, {"POST", "/api/share/links"},
	{"GET", "/api/share/templates"}, {"GET", "/api/share/audit"}, {"GET", "/"}, {"GET", "/shares"}, {"GET", "/c/x"},
}

func TestRouteMarkerPublicOnOwnerPaths(t *testing.T) {
	s := New(newFakeStore(), provider.NewRegistry(&mock.Provider{}), Options{Share: ShareOptions{Enabled: true}})
	for _, required := range []bool{false, true} {
		root, hits := testRoot(t, s, required)
		for _, rt := range ownerRoutes {
			for _, marker := range [][]string{{"public"}, {"PUBLIC"}, {"owner", "public"}, {"owner, public"}, {" public "}} {
				w := serve(root, rt[0], rt[1], map[string][]string{"X-Auth-Request-Email": {testOwner}, "X-AI-Chat-Route": marker,
					"Content-Type": {"application/json"}, "X-AI-Chat-Upload": {"1"}})
				if w.Code != http.StatusNotFound {
					t.Errorf("required=%v %s %s marker %q: %d, want 404", required, rt[0], rt[1], marker, w.Code)
				}
			}
		}
		if hits.n != 0 {
			t.Fatalf("a public request reached the owner mux %d times", hits.n)
		}
	}
}

func TestRouteMarkerRequired(t *testing.T) {
	s := New(newFakeStore(), provider.NewRegistry(&mock.Provider{}), Options{})
	root, hits := testRoot(t, s, true)
	for _, c := range []struct {
		marker []string
		want   int
	}{
		{nil, 403}, {[]string{"owner,owner"}, 403}, {[]string{"owner", "owner"}, 403}, {[]string{"Owner "}, 403},
		{[]string{" owner"}, 403}, {[]string{"OWNER"}, 403}, {[]string{""}, 403}, {[]string{"public,owner"}, 404},
		{[]string{"owner"}, 200},
	} {
		hdr := map[string][]string{"X-Auth-Request-Email": {testOwner}}
		if c.marker != nil {
			hdr["X-AI-Chat-Route"] = c.marker
		}
		if w := serve(root, "GET", "/api/me", hdr); w.Code != c.want {
			t.Errorf("marker %q: %d, want %d", c.marker, w.Code, c.want)
		}
	}
	if hits.n != 1 {
		t.Fatalf("owner mux reached %d times, want 1", hits.n)
	}
	// Without REQUIRED a missing marker passes (rollout step), auth still applies.
	root, _ = testRoot(t, s, false)
	if w := serve(root, "GET", "/api/me", map[string][]string{"X-Auth-Request-Email": {testOwner}}); w.Code != 200 {
		t.Fatalf("not required: %d", w.Code)
	}
	if w := serve(root, "GET", "/api/me", nil); w.Code != 401 {
		t.Fatalf("no identity: %d", w.Code)
	}
}

func TestRootPathTricksNeverReachOwner(t *testing.T) {
	s := New(newFakeStore(), provider.NewRegistry(&mock.Provider{}), Options{Share: ShareOptions{Enabled: true}})
	root, hits := testRoot(t, s, true)
	pub := map[string][]string{"X-Auth-Request-Email": {testOwner}, "X-AI-Chat-Route": {"public"}}
	for _, target := range []string{
		"/s/../api/conversations", "/s/abcdefghijkl/../../api/conversations", "/api/guest/../conversations",
		"/api/guest/%2e%2e/api/conversations", "/api/guest/%2E%2E/%2E%2E/api/me", "/api/guest%2Fx", "/api/guest%2fabcdefghijkl/me",
		"/s%2F..%2Fapi/conversations", "/api/guest/abcdefghijkl%5C..%5C..%5Capi%5Cme", "//api/guest/", "//api/conversations",
		"/S/abcdefghijkl", "/API/guest/abcdefghijkl/me", "/s/./../api/me", "/assets/../api/me",
	} {
		w := serve(root, "GET", target, pub)
		if w.Code == 200 && strings.Contains(w.Body.String(), "conversations") {
			t.Errorf("%s reached an owner handler: %d %s", target, w.Code, w.Body.String())
		}
	}
	if hits.n != 0 {
		t.Fatalf("path tricks reached the owner mux %d times", hits.n)
	}
	// Encoded separators are refused before branching.
	for _, target := range []string{"/api/guest%2Fx", "/s%2Fabc", "/api%5Cguest/x"} {
		if w := serve(root, "GET", target, nil); w.Code != 400 {
			t.Errorf("%s: %d, want 400", target, w.Code)
		}
	}
	// Branching by path only: a guest path with owner headers and no
	// cookie is the guest chain's 401, never the owner's data.
	w := serve(root, "GET", "/api/guest/abcdefghijkl/conversations", map[string][]string{"X-Auth-Request-Email": {testOwner}, "X-AI-Chat-Route": {"owner"}})
	if w.Code != 401 || !strings.Contains(w.Body.String(), CodeGuestSessionRequired) {
		t.Fatalf("guest path with owner identity: %d %s", w.Code, w.Body.String())
	}
}

func TestPublicChainServesSharePagesAndStatic(t *testing.T) {
	s := New(newFakeStore(), provider.NewRegistry(&mock.Provider{}), Options{})
	root, hits := testRoot(t, s, true)
	pub := map[string][]string{"X-AI-Chat-Route": {"public"}}
	for _, p := range []string{"/s/abcdefghijkl", "/s/abcdefghijkl/", "/s/abcdefghijkl/c/00000000-0000-0000-0000-000000000001"} {
		w := serve(root, "GET", p, pub)
		h := w.Header()
		if w.Code != 200 || h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" ||
			h.Get("X-Robots-Tag") != "noindex, nofollow" || h.Get("Content-Security-Policy") != ContentSecurityPolicy || h.Get("ETag") != "" {
			t.Errorf("%s: %d %v", p, w.Code, h)
		}
	}
	for _, p := range []string{"/s/ABC", "/s/abcdefghijk", "/s/abcdefghijkl/x", "/s"} {
		if w := serve(root, "GET", p, pub); w.Code != 404 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	for _, p := range []string{"/assets/app.js", "/share-init.js", "/theme-init.js", "/favicon.svg"} {
		if w := serve(root, "GET", p, pub); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	// The privacy policy: public, without owner auth, as HTML.
	if w := serve(root, "GET", PrivacyPath, pub); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") ||
		!strings.Contains(w.Body.String(), "개인정보 처리방침") || w.Header().Get("Content-Security-Policy") != ContentSecurityPolicy {
		t.Errorf("privacy: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	// With SHARE_LINKS off the share page still renders (terminal screen);
	// the guest API answers share_unavailable.
	w := serve(root, "POST", "/api/guest/abcdefghijkl/session", map[string][]string{"Content-Type": {"application/json"}})
	if w.Code != 404 || !strings.Contains(w.Body.String(), CodeShareUnavailable) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("share off: %d %s", w.Code, w.Body.String())
	}
	// The owner's share API is 404 too.
	if w := serve(root, "GET", "/api/share/links", map[string][]string{"X-Auth-Request-Email": {testOwner}, "X-AI-Chat-Route": {"owner"}}); w.Code != 404 {
		t.Fatalf("owner share API with sharing off: %d", w.Code)
	}
	if hits.n != 1 {
		t.Fatalf("owner hits %d", hits.n)
	}
}

func TestStripIdentity(t *testing.T) {
	var seen http.Header
	h := stripIdentity("X-My-Email", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = r.Header.Clone() }))
	r := httptest.NewRequest("GET", "/api/guest/x", nil)
	for _, k := range append(identityHeaders, "X-My-Email") {
		r.Header.Add(k, testOwner)
		r.Header.Add(k, "second")
	}
	r.Header.Set("x-auth-request-email", testOwner) // canonicalized anyway
	h.ServeHTTP(httptest.NewRecorder(), r)
	for _, k := range append(identityHeaders, "X-My-Email") {
		if len(seen.Values(k)) != 0 {
			t.Errorf("%s reached the guest chain", k)
		}
	}
}

// TestGuestFilesDoNotImportAuth: the guest chain never consults owner
// authentication (design 1.3).
func TestGuestFilesDoNotImportAuth(t *testing.T) {
	files, _ := filepath.Glob("guest*.go")
	if len(files) < 3 {
		t.Fatalf("guest files: %v", files)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "ai-chat/internal/auth" {
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}

func TestClientIP(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/31")}
	for _, c := range []struct {
		remote string
		xff    []string
		want   string
	}{
		{"203.0.113.9:5000", nil, "203.0.113.9"},
		{"203.0.113.9:5000", []string{"1.2.3.4"}, "203.0.113.9"}, // untrusted peer: XFF ignored
		{"10.0.0.1:443", []string{"9.9.9.9, 198.51.100.7"}, "198.51.100.7"},
		{"10.0.0.0:443", []string{"9.9.9.9", "198.51.100.8"}, "198.51.100.8"},
		{"10.0.0.1:443", []string{"not-an-ip"}, "10.0.0.1"},
		{"10.0.0.1:443", nil, "10.0.0.1"},
		{"10.0.0.2:443", []string{"198.51.100.7"}, "10.0.0.2"}, // outside the /31
		{"[::ffff:10.0.0.1]:443", []string{"198.51.100.9"}, "198.51.100.9"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := ClientIP(r, trusted).String(); got != c.want {
			t.Errorf("%s %v: %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}

func TestTokenBuckets(t *testing.T) {
	b := newTokenBuckets(10, time.Minute, 3)
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }
	for i := 0; i < 10; i++ {
		if ok, _ := b.allow("a"); !ok {
			t.Fatalf("request %d refused", i+1)
		}
	}
	ok, retry := b.allow("a")
	if ok || retry < 1 || retry > 6 {
		t.Fatalf("11th: %v %d", ok, retry)
	}
	if ok, _ := b.allow("b"); !ok {
		t.Fatal("another key is limited")
	}
	now = now.Add(6 * time.Second)
	if ok, _ := b.allow("a"); !ok {
		t.Fatal("not refilled")
	}
	// LRU: the oldest key is forgotten beyond maxKeys.
	b.allow("c")
	b.allow("d")
	if _, ok := b.keys["b"]; ok {
		t.Fatal("LRU did not evict the least recently used key")
	}
	if _, ok := b.keys["a"]; !ok {
		t.Fatal("LRU evicted a recently used key")
	}
}

func TestLimitKeyIPv6Prefix(t *testing.T) {
	key := func(remote string, bits int) string {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		return limitKey(r, nil, bits)
	}
	a, b := key("[2001:db8:1:2::1]:1", 64), key("[2001:db8:1:2:ffff::9]:1", 64)
	if a != b || a != "2001:db8:1:2::/64" {
		t.Fatalf("same /64: %q %q", a, b)
	}
	if key("[2001:db8:1:3::1]:1", 64) == a {
		t.Fatal("another /64 shares the key")
	}
	if key("[2001:db8:1:3::1]:1", 56) != key("[2001:db8:1:2::1]:1", 56) {
		t.Fatal("/56 keys differ within the /56")
	}
	if key("203.0.113.7:1", 64) != "203.0.113.7" {
		t.Fatal("IPv4 key")
	}
}

// PRIVACY_FILE replaces the bundled policy, with the same headers.
func TestPrivacyOverride(t *testing.T) {
	s := New(newFakeStore(), provider.NewRegistry(&mock.Provider{}), Options{PrivacyHTML: []byte("<!doctype html><title>own policy</title>")})
	root, hits := testRoot(t, s, true)
	w := serve(root, "GET", PrivacyPath, map[string][]string{"X-AI-Chat-Route": {"public"}})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "own policy") || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") ||
		w.Header().Get("Content-Security-Policy") != ContentSecurityPolicy || w.Header().Get("ETag") == "" || hits.n != 0 {
		t.Fatalf("privacy override: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
}
