package sysupdate

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// occulited B-215: a 304 confirms the answer the ETag was sent for. With the channel changed while
// that request was under way the answer is gone, and the check left a time beside no answer - the
// Updates page's "No release check yet." next to "checked <date>". The check asks anew instead.
func TestNotModifiedAfterTheChannelChanged(t *testing.T) {
	rel := func(tag string, pre bool, v string) string {
		return fmt.Sprintf(`{"tag_name":"%s","prerelease":%t,"html_url":"https://example.org/%s","assets":[{"name":"openccu-lite-x86_64-ova-%s.zip","browser_download_url":"https://example.org/%s","size":1}]}`, tag, pre, tag, v, v)
	}
	list := "[" + rel("v1.1.0-beta.1", true, "1.1.0-beta.1") + "," + rel("v1.0.1", false, "1.0.1") + "]"
	var s *Service
	conditional, plain := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"one"` {
			conditional++
			s.SetChannel(ChannelBeta) // the user changes the channel while the check waits for its answer
			w.WriteHeader(http.StatusNotModified)
			return
		}
		plain++
		w.Header().Set("ETag", `"one"`)
		fmt.Fprint(w, list)
	}))
	t.Cleanup(srv.Close)
	s = New(fakeRoot(t, "VERSION=1\nPRODUCT=ova\nPLATFORM=ova\nVARIANT=lite\nLITE=1.0.0\n"), srv.URL, true, nil)
	if err := s.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := s.State(); st.Available == nil || st.Available.Version != "1.0.1" || st.Checked == "" {
		t.Fatalf("the first check: %+v", st)
	}
	// the second check sends the ETag; the channel changes under it and the feed answers 304
	if err := s.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if conditional != 1 || plain != 2 {
		t.Errorf("requests: %d with the ETag, %d without; want 1 and 2 (the 304 confirmed nothing, so the feed is asked anew)", conditional, plain)
	}
	st := s.State()
	if st.Channel != ChannelBeta || st.Error != "" || st.Checked == "" || st.Available == nil || st.Available.Version != "1.1.0-beta.1" {
		t.Errorf("after the change: %+v (available %+v)", st, st.Available)
	}
	// never a check time without an answer
	if st.Checked != "" && st.Available == nil && st.Error == "" && !st.NoneInChannel {
		t.Errorf("checked without an answer: %+v", st)
	}
}

// A 304 that still confirms the remembered answer is a check: its time moves on, the answer stays.
func TestNotModifiedKeepsTheAnswer(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("If-None-Match") == `"one"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"one"`)
		fmt.Fprint(w, `[{"tag_name":"v1.0.1","html_url":"https://example.org/v1.0.1","assets":[{"name":"openccu-lite-x86_64-ova-1.0.1.zip","browser_download_url":"https://example.org/a","size":1}]}]`)
	}))
	t.Cleanup(srv.Close)
	s := New(fakeRoot(t, "VERSION=1\nPRODUCT=ova\nPLATFORM=ova\nVARIANT=lite\nLITE=1.0.0\n"), srv.URL, true, nil)
	for i := 0; i < 2; i++ {
		if err := s.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if st := s.State(); requests != 2 || st.Available == nil || st.Available.Version != "1.0.1" || st.Checked == "" || st.Error != "" {
		t.Errorf("%d requests, %+v", requests, st)
	}
}

// A feed that answers 304 to a request that carried no ETag is asked once more, not for ever.
func TestNotModifiedWithoutAnETag(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusNotModified)
	}))
	t.Cleanup(srv.Close)
	s := New(fakeRoot(t, "VERSION=1\nPRODUCT=ova\nPLATFORM=ova\nVARIANT=lite\nLITE=1.0.0\n"), srv.URL, true, nil)
	err := s.Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 304") {
		t.Errorf("err = %v", err)
	}
	if st := s.State(); requests != 2 || st.Error == "" || st.Checked == "" || st.Available != nil {
		t.Errorf("%d requests, %+v", requests, st)
	}
}
