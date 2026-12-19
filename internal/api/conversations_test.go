package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestConversationPagination(t *testing.T) {
	store := newFakeStore()
	_, ts := newTestServer(t, store, Options{})
	const n = 7
	for i := 0; i < n; i++ {
		createConv(t, ts.URL, map[string]any{"title": fmt.Sprint("c", i)})
	}
	var seen []string
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > n {
			t.Fatal("too many pages")
		}
		url := ts.URL + "/api/conversations?limit=3"
		if cursor != "" {
			url += "&cursor=" + cursor
		}
		var page conversationPage
		if code := doJSON(t, "GET", url, nil, &page); code != 200 {
			t.Fatalf("page: %d", code)
		}
		for _, c := range page.Conversations {
			seen = append(seen, c.Title)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if got := strings.Join(seen, ","); got != "c6,c5,c4,c3,c2,c1,c0" {
		t.Fatalf("pages = %s", got)
	}
	for _, q := range []string{"limit=0", "limit=x", "cursor=%21%21", "cursor=YWJj"} {
		if code := doJSON(t, "GET", ts.URL+"/api/conversations?"+q, nil, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, code)
		}
	}
	var page conversationPage
	doJSON(t, "GET", ts.URL+"/api/conversations?limit=1000", nil, &page)
	if len(page.Conversations) != n || page.NextCursor != nil {
		t.Fatalf("large limit: %d", len(page.Conversations))
	}
}
