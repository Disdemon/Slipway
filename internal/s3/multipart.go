package s3

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Multipart uploads: a large object goes up in parts, each of which can be
// sent again on its own, and one request then makes the object of them. See
// docs/adr/0114-backups-in-parts.md.

// MaxPut is the most a single PUT takes, be it an object or a part of one.
// Cloudflare's R2 stops a little below the 5 GiB of the others.
const MaxPut = 4995 << 20

// Upload is a multipart upload that has been started and not finished.
type Upload struct {
	Key     string    `xml:"Key"`
	ID      string    `xml:"UploadId"`
	Started time.Time `xml:"Initiated"`
}

// StartUpload starts a multipart upload of an object, and returns its ID. Its
// parts take up space until it is completed or aborted.
func (c *Client) StartUpload(ctx context.Context, key string) (string, error) {
	resp, err := c.send(ctx, c.requests(), http.MethodPost, key, url.Values{"uploads": {""}}, nil, 0, emptySHA256)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := responseError(resp, http.StatusOK); err != nil {
		return "", err
	}
	var u struct {
		ID string `xml:"UploadId"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&u); err != nil {
		return "", err
	}
	if u.ID == "" {
		return "", errors.New("storage: it gave the upload no ID")
	}
	return u.ID, nil
}

// AbortUpload gives a multipart upload up and removes its parts; one that is
// not there is no error.
func (c *Client) AbortUpload(ctx context.Context, key, id string) error {
	resp, err := c.send(ctx, c.requests(), http.MethodDelete, key, url.Values{"uploadId": {id}}, nil, 0, emptySHA256)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return responseError(resp, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
}

// Uploads returns up to a thousand unfinished multipart uploads of objects
// whose keys start with prefix. MinIO only finds those of the one object that
// prefix names, and removes old ones by itself.
func (c *Client) Uploads(ctx context.Context, prefix string) ([]Upload, error) {
	resp, err := c.send(ctx, c.requests(), http.MethodGet, "", url.Values{"uploads": {""}, "prefix": {prefix}}, nil, 0, emptySHA256)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := responseError(resp, http.StatusOK); err != nil {
		return nil, err
	}
	var page struct {
		Uploads []Upload `xml:"Upload"`
	}
	err = xml.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&page)
	return page.Uploads, err
}

// PresignPart returns a URL to PUT one part of a multipart upload to; the
// first is number 1.
func (c *Client) PresignPart(key, id string, number int, expires time.Duration) (string, error) {
	return c.presign(http.MethodPut, key, url.Values{"partNumber": {strconv.Itoa(number)}, "uploadId": {id}}, expires)
}

// PresignFinish returns a URL to POST a multipart upload's list of parts to,
// and one to DELETE it at.
func (c *Client) PresignFinish(key, id string, expires time.Duration) (complete, abort string, err error) {
	q := url.Values{"uploadId": {id}}
	if complete, err = c.presign(http.MethodPost, key, q, expires); err != nil {
		return "", "", err
	}
	abort, err = c.presign(http.MethodDelete, key, q, expires)
	return complete, abort, err
}
