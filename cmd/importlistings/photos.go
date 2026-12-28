package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	s3provider "github.com/atharva-ng/crunch/internal/providers/impl/s3"
	"github.com/atharva-ng/crunch/internal/providers/interfaces"
)

// Photo rules as the admin upload (catalogService media.go / values.yaml).
const maxPhotoBytes = 10 << 20

var photoTypes = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/webp": ".webp"}

// mediaTarget is where listing photos live (env, like the service).
type mediaTarget struct {
	Region, Bucket, BaseURL string
	access, secret          string
}

func mediaTargetFromEnv() mediaTarget {
	return mediaTarget{
		Region: os.Getenv("AWS_REGION"), Bucket: os.Getenv("AWS_S3_PUBLIC_BUCKET"),
		BaseURL: strings.TrimRight(os.Getenv("PUBLIC_MEDIA_BASE_URL"), "/"),
		access:  os.Getenv("AWS_ACCESS_KEY_ID"), secret: os.Getenv("AWS_SECRET_ACCESS_KEY"),
	}
}

func (m mediaTarget) problems() []string {
	var out []string
	if m.Bucket == "" {
		out = append(out, "AWS_S3_PUBLIC_BUCKET is not set")
	}
	if m.BaseURL == "" {
		out = append(out, "PUBLIC_MEDIA_BASE_URL is not set")
	}
	if m.Region == "" {
		out = append(out, "AWS_REGION is not set")
	}
	if m.access == "" || m.secret == "" {
		out = append(out, "AWS keys are not set")
	}
	return out
}

func (m mediaTarget) client() (interfaces.S3, error) {
	return s3provider.NewS3(m.Region, m.access, m.secret, time.Minute, time.Minute, 4)
}

var safeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// fetchPhotos downloads every row's Image URL (read-only GETs) and checks it
// is a photo the site accepts. Errors are per row.
func fetchPhotos(ctx context.Context, plan []planRow) (map[int]*photo, map[int]string) {
	ok, bad := map[int]*photo{}, map[int]string{}
	hc := &http.Client{Timeout: 45 * time.Second}
	for _, p := range plan {
		if p.ImageURL == "" {
			continue
		}
		ph, err := fetchPhoto(ctx, hc, p.ImageURL)
		if err != nil {
			bad[p.Row] = err.Error()
			continue
		}
		ok[p.Row] = ph
	}
	return ok, bad
}

func fetchPhoto(ctx context.Context, hc *http.Client, raw string) (*photo, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("not a web link")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "listing-import/1.0")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPhotoBytes+1))
	if err != nil {
		return nil, fmt.Errorf("download failed: %v", err)
	}
	if len(data) == 0 || len(data) > maxPhotoBytes {
		return nil, fmt.Errorf("photo is %d bytes (limit 10 MB)", len(data))
	}
	ct := http.DetectContentType(data)
	ext, ok := photoTypes[ct]
	if !ok {
		return nil, fmt.Errorf("not a JPEG, PNG or WebP photo (%s)", ct)
	}
	base := strings.TrimSuffix(path.Base(u.Path), path.Ext(u.Path))
	base = strings.Trim(safeName.ReplaceAllString(base, "-"), "-.")
	if base == "" {
		base = "photo"
	}
	if len(base) > 80 {
		base = base[:80]
	}
	return &photo{Filename: base + ext, ContentType: ct, Bytes: data}, nil
}

// uploadPhotos copies the photos to the public bucket, then fetches each
// through the site's media URL: if the bucket isn't the one the site serves,
// this fails before anything is written to the database.
func uploadPhotos(ctx context.Context, m mediaTarget, rows []built, photos map[int]*photo) ([]string, error) {
	if p := m.problems(); len(p) > 0 {
		return nil, fmt.Errorf("media storage not configured: %s", strings.Join(p, "; "))
	}
	c, err := m.client()
	if err != nil {
		return nil, err
	}
	var keys []string
	hc := &http.Client{Timeout: 30 * time.Second}
	for _, b := range rows {
		if b.Media == nil {
			continue
		}
		ph := photos[b.Plan.Row]
		if err := c.UploadFileUsingBytes(ctx, b.Media.Key, m.Bucket, ph.Bytes); err != nil {
			deletePhotos(context.Background(), m, keys)
			return nil, fmt.Errorf("row %d: upload: %v", b.Plan.Row, err)
		}
		keys = append(keys, b.Media.Key)
		info, found, err := c.HeadObject(ctx, m.Bucket, b.Media.Key)
		if err != nil || !found || info.Size != int64(len(ph.Bytes)) || info.ContentType != ph.ContentType {
			deletePhotos(context.Background(), m, keys)
			return nil, fmt.Errorf("row %d: stored photo doesn't match (found=%v size=%d type=%s err=%v)", b.Plan.Row, found, info.Size, info.ContentType, err)
		}
	}
	// One served-through-the-site check is enough to prove the wiring.
	if len(keys) > 0 {
		resp, err := hc.Get(m.BaseURL + "/" + keys[0])
		if err == nil {
			resp.Body.Close()
		}
		if err != nil || resp.StatusCode != http.StatusOK {
			deletePhotos(context.Background(), m, keys)
			code := 0
			if resp != nil {
				code = resp.StatusCode
			}
			return nil, fmt.Errorf("the site's media URL doesn't serve the uploaded photo (HTTP %d, %v): wrong bucket?", code, err)
		}
	}
	return keys, nil
}

func deletePhotos(ctx context.Context, m mediaTarget, keys []string) {
	c, err := m.client()
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not delete %d uploaded photos: %v\n", len(keys), err)
		return
	}
	for _, k := range keys {
		if err := c.DeleteFile(ctx, m.Bucket, k); err != nil {
			fmt.Fprintf(os.Stderr, "could not delete photo %s: %v\n", k, err)
		}
	}
}
