package backup

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
)

// Uploads: a small backup goes up in one request, a large one in parts. What
// fails is sent again a few times. See
// docs/adr/0117-backups-in-parts.md.

// partRetries are the waits before a part, or a small backup, that failed is
// sent again.
var partRetries = []time.Duration{2 * time.Second, 15 * time.Second, time.Minute}

// abortTimeout bounds removing the parts of an upload that is given up. The
// agent may be stopping, and waits for it.
const abortTimeout = 10 * time.Second

// upload puts the first size bytes of a gzipped backup where slipd says.
func (r *Runner) upload(ctx context.Context, job *agentv1.Backup, body io.ReaderAt, size int64) error {
	var to *agentv1.GetBackupURLResponse
	err := r.again(ctx, func() (err error) {
		to, err = r.Upload(ctx, job.GetWorkload(), job.GetNumber(), size)
		switch status.Code(err) {
		case codes.OK, codes.Unknown, codes.Unavailable, codes.DeadlineExceeded:
			return err // slipd may just be out of reach
		}
		return refused{err}
	})
	if err != nil {
		return fmt.Errorf("get the upload URL: %w", err)
	}
	if m := to.GetMultipart(); m != nil {
		return r.uploadParts(ctx, m, body, size)
	}
	return r.again(ctx, func() error {
		_, err := r.put(ctx, to.GetUrl(), body, 0, size)
		return err
	})
}

// refused is an answer of the storage that sending the same again will not
// change.
type refused struct{ error }

// put uploads size bytes of body from offset on, and returns the ETag the
// storage gave them.
func (r *Runner) put(ctx context.Context, url string, body io.ReaderAt, offset, size int64) (string, error) {
	section := func() (io.ReadCloser, error) { return io.NopCloser(io.NewSectionReader(body, offset, size)), nil }
	first, _ := section()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, first)
	if err != nil {
		return "", refused{redact(err)}
	}
	req.ContentLength, req.GetBody = size, section
	req.Header.Set("Content-Type", "application/gzip")
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("upload: %w", redact(err))
	}
	defer resp.Body.Close()
	if err := answered(resp); err != nil {
		return "", err
	}
	return resp.Header.Get("ETag"), nil
}

// answered returns the error the storage answered with, if it is one.
func answered(resp *http.Response) error {
	if resp.StatusCode < 300 {
		return nil
	}
	err := fmt.Errorf("upload: storage answered %s%s", resp.Status, storageMessage(resp.Body))
	if resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout && resp.StatusCode != http.StatusTooManyRequests {
		return refused{err}
	}
	return err
}

// again runs try until it works, is refused, or was tried often enough.
func (r *Runner) again(ctx context.Context, try func() error) error {
	for i := 0; ; i++ {
		err := try()
		var no refused
		if err == nil || i == len(r.Retry) || ctx.Err() != nil || errors.As(err, &no) {
			return err
		}
		r.Log.Info("upload interrupted; sending it again", "in", r.Retry[i], "err", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(r.Retry[i]):
		}
	}
}

// completed is the list of parts that makes the object.
type completed struct {
	XMLName xml.Name        `xml:"CompleteMultipartUpload"`
	Parts   []completedPart `xml:"Part"`
}

type completedPart struct {
	Number int    `xml:"PartNumber"`
	ETag   string `xml:"ETag"`
}

// uploadParts uploads the first size bytes of body in parts. An upload that
// does not work leaves nothing in the bucket.
func (r *Runner) uploadParts(ctx context.Context, m *agentv1.MultipartUpload, body io.ReaderAt, size int64) (err error) {
	defer func() {
		if err != nil {
			r.abort(m.GetAbortUrl())
		}
	}()
	part := int64(m.GetPartSize())
	if part <= 0 || (size+part-1)/part != int64(len(m.GetPartUrls())) {
		return fmt.Errorf("upload: %d parts of %d bytes are not a backup of %d", len(m.GetPartUrls()), part, size)
	}
	var list completed
	for i, url := range m.GetPartUrls() {
		offset := int64(i) * part
		var tag string
		err := r.again(ctx, func() (err error) {
			tag, err = r.put(ctx, url, body, offset, min(part, size-offset))
			return err
		})
		if err != nil {
			return fmt.Errorf("part %d of %d: %w", i+1, len(m.GetPartUrls()), err)
		}
		if tag == "" {
			return fmt.Errorf("part %d of %d: the storage gave it no ETag", i+1, len(m.GetPartUrls()))
		}
		list.Parts = append(list.Parts, completedPart{Number: i + 1, ETag: tag})
	}
	doc, err := xml.Marshal(list)
	if err != nil {
		return err
	}
	if err := r.again(ctx, func() error { return r.complete(ctx, m.GetCompleteUrl(), doc) }); err != nil {
		return fmt.Errorf("put the parts together: %w", err)
	}
	return nil
}

// complete makes the object of its parts. The storage starts its answer
// before it is done, so one that says 200 can still end in an error.
func (r *Runner) complete(ctx context.Context, url string, doc []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(doc))
	if err != nil {
		return refused{redact(err)}
	}
	req.Header.Set("Content-Type", "application/xml")
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("upload: %w", redact(err))
	}
	defer resp.Body.Close()
	if err := answered(resp); err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("upload: %w", redact(err))
	}
	var answer struct {
		XMLName xml.Name
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	if err := xml.Unmarshal(raw, &answer); err != nil {
		return fmt.Errorf("upload: the storage did not say whether it worked: %w", err)
	}
	if answer.XMLName.Local != "CompleteMultipartUploadResult" {
		return fmt.Errorf("upload: storage answered %s: %s", answer.Code, answer.Message)
	}
	return nil
}

// abort removes the parts of an upload. slipd removes what this leaves with
// the service's next large backup.
func (r *Runner) abort(url string) {
	ctx, cancel := context.WithTimeout(context.Background(), abortTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		r.Log.Warn("remove the parts of an upload that failed", "err", redact(err))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		r.Log.Warn("remove the parts of an upload that failed", "err", answered(resp))
	}
}
