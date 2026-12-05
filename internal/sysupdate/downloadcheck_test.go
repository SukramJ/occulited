package sysupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// streamZip is a zip of the release's shape - one image with its checksum beside it, a FAT and a
// Linux partition of whole MiB - whose image does not match that checksum when broken is set.
func streamZip(t *testing.T, broken bool) []byte {
	t.Helper()
	const mib = 1 << 20
	img := make([]byte, 512+2*mib)
	put := func(n int, typ byte, start, size int) {
		e := img[446+16*n:]
		e[4] = typ
		binary.LittleEndian.PutUint32(e[8:], uint32(start/512))
		binary.LittleEndian.PutUint32(e[12:], uint32(size/512))
	}
	put(0, 0x0c, 512, mib)
	put(1, 0x83, 512+mib, mib)
	img[510], img[511] = 0x55, 0xAA
	sum := sha256.Sum256(img)
	line := hex.EncodeToString(sum[:])
	if broken {
		line = strings.Repeat("0", 64)
	}
	const name = "openccu-lite-x86_64-ova-2.img"
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, m := range []struct {
		name string
		body []byte
	}{{name, img}, {name + ".sha256", []byte(line + "  " + name + "\n")}, {"EULA.en", []byte("en")}, {"EULA.de", []byte("de")}} {
		f, err := w.Create(m.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(m.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// occulited task 223: a download is checked in full whether its release publishes a checksum or
// not - a matching published checksum does not stand in for the image's own.
func TestDownloadIsCheckedInFull(t *testing.T) {
	feed := func(t *testing.T, body []byte, withSum bool) *Service {
		t.Helper()
		sum := sha256.Sum256(body)
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/latest":
				assets := fmt.Sprintf(`{"name":"openccu-lite-x86_64-ova-2.zip","browser_download_url":"%s/a","size":%d}`, srv.URL, len(body))
				if withSum {
					assets += fmt.Sprintf(`,{"name":"openccu-lite-x86_64-ova-2.zip.sha256","browser_download_url":"%s/s","size":1}`, srv.URL)
				}
				fmt.Fprintf(w, `{"tag_name":"t","assets":[%s]}`, assets)
			case "/a":
				_, _ = w.Write(body)
			case "/s":
				fmt.Fprintf(w, "%s  x\n", hex.EncodeToString(sum[:]))
			}
		}))
		t.Cleanup(srv.Close)
		s := New(fakeRoot(t, "VERSION=1\nPRODUCT=ova\nPLATFORM=ova\nVARIANT=lite\n"), srv.URL+"/latest", true, nil)
		if err := s.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, withSum := range []bool{true, false} {
		t.Run(fmt.Sprintf("published checksum %v", withSum), func(t *testing.T) {
			s := feed(t, streamZip(t, false), withSum)
			staged, err := s.Download(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !staged.Checked || (staged.SHA256 != "") != withSum {
				t.Errorf("%+v", staged)
			}
			// an image that does not match the archive's checksum is refused, the published
			// checksum of the archive matching or not
			s = feed(t, streamZip(t, true), withSum)
			if _, err := s.Download(context.Background()); err == nil || s.Root.StagedSystemUpdate() != nil {
				t.Errorf("an image that does not match its checksum was staged: %v", err)
			}
			if p := s.Progress(); p == nil || p.Phase != PhaseFailed {
				t.Errorf("progress %+v", p)
			}
		})
	}
}
