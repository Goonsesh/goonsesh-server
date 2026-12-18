package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestCloudFiles(t *testing.T) {
	data := bytes.Repeat([]byte("test media bytes"), 10000)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Referer() != "https://goonsesh.com" {
			w.WriteHeader(403)
			return
		}
		http.ServeContent(w, r, "test.mp4", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	prev := cloudHTTP
	cloudHTTP = srv.Client()
	defer func() { cloudHTTP = prev }()
	f := cloudFile{URL: srv.URL, Size: int64(len(data)), Ext: "mp4"}
	plan := cloudPlan{ID: 1, Kind: "scene", Files: []cloudFile{f}, Revision: "rev"}
	if !plan.valid() {
		t.Fatal("valid video refused")
	}
	ctx := context.Background()
	tmp, err := os.CreateTemp(t.TempDir(), "copy")
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	if err := plan.write(ctx, tmp); err != nil || !f.matchesVideo(ctx, tmp) {
		t.Fatalf("file copy: %v", err)
	}
	if _, err = tmp.WriteAt([]byte("changed"), int64(len(data)-7)); err != nil {
		t.Fatal(err)
	}
	if f.matchesVideo(ctx, tmp) {
		t.Fatal("different last block accepted")
	}
	f.Ext = "jpg"
	f.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	plan.Kind = "gallery"
	plan.Files = []cloudFile{f, f}
	var archive bytes.Buffer
	if err = plan.write(ctx, &archive); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	if err != nil || len(z.File) != 2 || z.File[1].Name != "00002.jpg" {
		t.Fatal("invalid archive")
	}
	plan.Files[1].SHA256 = "bad"
	if plan.write(ctx, io.Discard) == nil {
		t.Fatal("changed photo accepted")
	}
	plan.Files[0].Ext = "../bad"
	if plan.valid() {
		t.Fatal("invalid file name accepted")
	}
	plan.Files[0] = f
	plan.Files[0].URL = "http://example.test"
	if plan.valid() {
		t.Fatal("plain HTTP accepted")
	}
	f.Size++
	if _, err := f.copyTo(ctx, io.Discard); err == nil {
		t.Fatal("short response accepted")
	}
}

func TestCloudHistoryReplaysAreIdempotent(t *testing.T) {
	if dates := missingCloudDates([]time.Time{time.Unix(1, 0)}, []int64{1000, 2000, 2000}); len(dates) != 1 || dates[0].Unix() != 2 {
		t.Fatal(dates)
	}
}
