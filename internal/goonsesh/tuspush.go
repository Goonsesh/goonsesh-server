package goonsesh

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// "Send to Goonsesh Cloud": a video of this library uploaded to the member's private library on
// goonsesh.com. goonsesh.com asks its cloud for a signed upload of ONE new video (the same one the
// browser gets for an upload from a disk) and hands it to this server, which sends the file itself —
// no file of many gigabytes through the browser, and no Bunny key on this machine: the signature opens
// that one upload and runs out.
//
// The protocol is TUS 1.0.0 (Bunny Stream's resumable upload): create, then PATCH in chunks; after an
// error, HEAD says how much arrived and the upload carries on from there.

// BunnyTusEndpoint is the one address a push may go to. The page names it, so the page could name
// another: anything else is refused (ValidPushEndpoint) — this server never sends a file elsewhere.
const BunnyTusEndpoint = "https://video.bunnycdn.com/tusupload"

// pushHeaders are the only headers of the cloud's upload passed on (Bunny's signed-upload headers).
var pushHeaders = []string{"AuthorizationSignature", "AuthorizationExpire", "VideoId", "LibraryId"}

// PushUpload is the cloud's answer for a new upload, as goonsesh.com hands it over.
type PushUpload struct {
	Endpoint string            `json:"endpoint"`
	Headers  map[string]string `json:"headers"`
	Metadata map[string]string `json:"metadata"`
}

// ValidPushEndpoint: only Bunny's own TUS address.
func ValidPushEndpoint(endpoint string) bool {
	return endpoint == BunnyTusEndpoint
}

// Pusher sends files with TUS.
type Pusher struct {
	Client    *http.Client
	ChunkSize int64
	// Retries after an error before the push gives up; Backoff is the wait before attempt n (1-based).
	Retries int
	Backoff func(attempt int) time.Duration
}

// NewPusher: 50 MB chunks, five retries with a doubling wait.
func NewPusher() *Pusher {
	return &Pusher{
		Client:    &http.Client{Timeout: 10 * time.Minute},
		ChunkSize: 50 << 20,
		Retries:   5,
		Backoff:   func(attempt int) time.Duration { return time.Duration(1<<attempt) * time.Second },
	}
}

// encodeTusMetadata: "key base64(value)" pairs, comma-separated, keys in order.
func encodeTusMetadata(meta map[string]string) string {
	keys := make([]string, 0, len(meta))
	for key := range meta {
		if key != "" && !strings.ContainsAny(key, " ,") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, key+" "+base64.StdEncoding.EncodeToString([]byte(meta[key])))
	}
	return strings.Join(pairs, ",")
}

// VideoMimeType is the filetype TUS metadata names for a container.
func VideoMimeType(container string) string {
	switch strings.ToLower(container) {
	case "mp4", "m4v":
		return "video/mp4"
	case "mov":
		return "video/quicktime"
	case "matroska", "mkv":
		return "video/x-matroska"
	case "webm":
		return "video/webm"
	case "avi":
		return "video/x-msvideo"
	case "wmv":
		return "video/x-ms-wmv"
	case "flv":
		return "video/x-flv"
	case "mpegts", "ts", "m2ts":
		return "video/mp2t"
	case "mpeg", "mpg":
		return "video/mpeg"
	}
	return "application/octet-stream"
}

func (p *Pusher) request(ctx context.Context, up PushUpload, method, target string, body io.Reader, size int64) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Tus-Resumable", "1.0.0")
	for _, name := range pushHeaders {
		if value := up.Headers[name]; value != "" {
			req.Header.Set(name, value)
		}
	}
	if body != nil {
		req.ContentLength = size
		req.Header.Set("Content-Type", "application/offset+octet-stream")
	}
	return req, nil
}

// create starts the upload and answers where its bytes go — an address on the endpoint's own host.
func (p *Pusher) create(ctx context.Context, up PushUpload, size int64, filetype string) (string, error) {
	req, err := p.request(ctx, up, http.MethodPost, up.Endpoint, nil, 0)
	if err != nil {
		return "", err
	}
	meta := map[string]string{}
	for key, value := range up.Metadata {
		meta[key] = value
	}
	meta["filetype"] = filetype
	req.Header.Set("Upload-Length", strconv.FormatInt(size, 10))
	req.Header.Set("Upload-Metadata", encodeTusMetadata(meta))
	resp, err := p.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("creating the upload: %s", resp.Status)
	}
	base, err := url.Parse(up.Endpoint)
	if err != nil {
		return "", err
	}
	location, err := base.Parse(resp.Header.Get("Location"))
	if err != nil || location.Scheme != base.Scheme || location.Host != base.Host {
		return "", errors.New("the upload's address is not on the upload server")
	}
	return location.String(), nil
}

// offset asks how much of the upload has arrived.
func (p *Pusher) offset(ctx context.Context, up PushUpload, location string) (int64, error) {
	req, err := p.request(ctx, up, http.MethodHead, location, nil, 0)
	if err != nil {
		return 0, err
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return 0, fmt.Errorf("asking the upload's offset: %s", resp.Status)
	}
	return strconv.ParseInt(resp.Header.Get("Upload-Offset"), 10, 64)
}

// patch sends one chunk from `offset` and answers the new offset.
func (p *Pusher) patch(ctx context.Context, up PushUpload, location string, file *os.File, offset, size int64) (int64, error) {
	length := min(p.ChunkSize, size-offset)
	req, err := p.request(ctx, up, http.MethodPatch, location, io.NewSectionReader(file, offset, length), length)
	if err != nil {
		return offset, err
	}
	req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
	resp, err := p.Client.Do(req)
	if err != nil {
		return offset, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return offset, fmt.Errorf("sending the file: %s", resp.Status)
	}
	next, err := strconv.ParseInt(resp.Header.Get("Upload-Offset"), 10, 64)
	if err != nil || next <= offset {
		return offset, errors.New("the upload server did not take the chunk")
	}
	return next, nil
}

// Push uploads the file at `path` as `filetype`. `progress` (may be nil) hears how much has arrived.
func (p *Pusher) Push(ctx context.Context, up PushUpload, path, filetype string, progress func(sent, total int64)) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	report := func(sent int64) {
		if progress != nil {
			progress(sent, size)
		}
	}

	var location string
	var offset int64
	failures := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var stepErr error
		switch {
		case location == "":
			location, stepErr = p.create(ctx, up, size, filetype)
		case offset >= size:
			report(size)
			return nil
		default:
			var next int64
			next, stepErr = p.patch(ctx, up, location, file, offset, size)
			if stepErr == nil {
				offset = next
				report(offset)
			}
		}
		if stepErr == nil {
			failures = 0
			continue
		}
		failures++
		if failures > p.Retries {
			return stepErr
		}
		if p.Backoff != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(p.Backoff(failures)):
			}
		}
		if location != "" {
			// Carry on from what arrived.
			if arrived, err := p.offset(ctx, up, location); err == nil {
				offset = arrived
			}
		}
	}
}
