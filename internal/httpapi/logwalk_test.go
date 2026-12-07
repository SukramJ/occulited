package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/hobbyquaker/occulited/internal/system"
)

// pageReader is a log reader whose pages may come back cut short (B-226).
type pageReader struct {
	page system.LogPage
	err  error
	q    system.LogQuery
}

func (p *pageReader) Read(q system.LogQuery) ([]system.LogLine, error) {
	return p.ReadContext(context.Background(), q)
}

func (p *pageReader) ReadContext(ctx context.Context, q system.LogQuery) ([]system.LogLine, error) {
	pg, err := p.ReadPage(ctx, q)
	return pg.Lines, err
}

func (p *pageReader) ReadPage(_ context.Context, q system.LogQuery) (system.LogPage, error) {
	p.q = q
	return p.page, p.err
}

// B-226: a page cut short says that the log goes on past its far end; the read's time limit is an
// error the page can name.
func TestLogCutPageAndTimeout(t *testing.T) {
	lines := []system.LogLine{{Message: "a", Cursor: "s=1"}, {Message: "b", Cursor: "s=2"}}
	for _, tc := range []struct {
		query        string
		page         system.LogPage
		err          error
		older, newer bool
		code         string
	}{
		{"limit=200", system.LogPage{Lines: lines, Cut: true}, nil, true, false, ""},
		{"limit=200", system.LogPage{Lines: lines}, nil, false, false, ""},
		{"limit=200&before=s=9", system.LogPage{Lines: lines, Cut: true}, nil, true, true, ""},
		{"limit=200&head=1", system.LogPage{Lines: lines, Cut: true}, nil, false, true, ""},
		{"limit=200&after=s=0", system.LogPage{Lines: lines, Cut: true}, nil, true, true, ""},
		{"limit=200", system.LogPage{}, fmt.Errorf("%w (20s): journalctl: signal: killed", system.ErrLogTimeout), false, false, "timeout"},
		{"limit=200", system.LogPage{}, fmt.Errorf("journalctl: exit status 1"), false, false, ""},
	} {
		pr := &pageReader{page: tc.page, err: tc.err}
		srv := logDownloadServer(t, &SystemAPI{Root: logRoot(t), Log: pr})
		res, err := http.Get(srv.URL + "/api/system/v1/log?" + tc.query)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Lines     []system.LogLine `json:"lines"`
			Older     bool             `json:"older"`
			Newer     bool             `json:"newer"`
			Error     string           `json:"error"`
			ErrorCode string           `json:"error_code"`
		}
		err = json.NewDecoder(res.Body).Decode(&got)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("%s: %d %v", tc.query, res.StatusCode, err)
		}
		if got.Older != tc.older || got.Newer != tc.newer || got.ErrorCode != tc.code || (tc.err != nil) != (got.Error != "") {
			t.Errorf("%s %v: %+v", tc.query, tc.err, got)
		}
		if pr.q.Limit != 201 {
			t.Errorf("%s: asked for %d", tc.query, pr.q.Limit)
		}
	}
}
