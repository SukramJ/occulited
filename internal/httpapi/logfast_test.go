package httpapi

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hobbyquaker/occulited/internal/system"
)

// B-223: /log's journalctl ends with the request. The page drops the request of a filter it has
// moved on from; its journalctl must not be read to the end for nobody.
func TestLogReadEndsWithTheRequest(t *testing.T) {
	started, ended := make(chan struct{}), make(chan struct{})
	j := system.JournalLog{Run: func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		close(started)
		<-ctx.Done()
		close(ended)
		return nil, ctx.Err()
	}}
	srv := logDownloadServer(t, &SystemAPI{Root: logRoot(t), Log: j, Journal: &j})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/system/v1/log?unit=rfd", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("journalctl was not started")
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("journalctl outlived its request")
	}
	<-done
}

// B-223: a quiet stream writes a comment line now and then - what lets lighttpd notice that the
// browser has gone - and its journalctl ends when the reader does.
func TestLogStreamPingsAndEndsWithItsReader(t *testing.T) {
	ended := make(chan struct{})
	j := system.JournalLog{Stream: func(ctx context.Context, _ string, _ ...string) (io.ReadCloser, error) {
		pr, pw := io.Pipe()
		go func() {
			<-ctx.Done()
			pw.Close()
			close(ended)
		}()
		return pr, nil
	}}
	srv := logDownloadServer(t, &SystemAPI{Root: logRoot(t), Log: j, Journal: &j, LogStreamPing: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/system/v1/log/stream?unit=rfd&limit=0", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	r := bufio.NewReader(res.Body)
	for i := 0; i < 2; i++ {
		line, err := r.ReadString('\n')
		if err != nil || line != ": ping\n" {
			t.Fatalf("line %d: %q %v", i, line, err)
		}
		if blank, _ := r.ReadString('\n'); blank != "\n" {
			t.Fatalf("after the ping: %q", blank)
		}
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("journalctl -f outlived its stream")
	}
}
