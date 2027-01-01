// Package s3 signs requests to S3-compatible storage with AWS Signature
// Version 4: presigned URLs for nodes to upload and download backups, and
// the few requests dokd makes itself. See docs/adr/0012-databases.md.
package s3

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/netguard"
)

// Client reaches one bucket.
type Client struct {
	// Endpoint is the storage's URL, such as https://s3.us-east-1.amazonaws.com.
	Endpoint  string
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string
	// PathStyle puts the bucket in the path instead of the host name.
	PathStyle bool
	HTTP      *http.Client
	// Now defaults to time.Now.
	Now func() time.Time
}

const (
	algorithm       = "AWS4-HMAC-SHA256"
	unsignedPayload = "UNSIGNED-PAYLOAD"
	timeFormat      = "20060102T150405Z"
)

// MaxExpiry is the longest a presigned URL can last.
const MaxExpiry = 7 * 24 * time.Hour

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

// object returns the URL of an object.
func (c *Client) object(key string) (*url.URL, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("storage endpoint %q is not a URL", c.Endpoint)
	}
	key = strings.TrimLeft(key, "/")
	if c.PathStyle {
		u.Path = "/" + c.Bucket + "/" + key
	} else {
		u.Host = c.Bucket + "." + u.Host
		u.Path = "/" + key
	}
	u.RawPath = encodePath(u.Path)
	return u, nil
}

// Presign returns a URL anyone can use, until it expires, to make one
// request: GET to download an object, PUT to upload one.
func (c *Client) Presign(method, key string, expires time.Duration) (string, error) {
	return c.presign(method, key, nil, expires)
}

func (c *Client) presign(method, key string, query url.Values, expires time.Duration) (string, error) {
	if expires <= 0 || expires > MaxExpiry {
		return "", fmt.Errorf("a presigned URL lasts up to %s", MaxExpiry)
	}
	u, err := c.object(key)
	if err != nil {
		return "", err
	}
	now := c.now()
	q := url.Values{}
	maps.Copy(q, query)
	q.Set("X-Amz-Algorithm", algorithm)
	q.Set("X-Amz-Credential", c.AccessKey+"/"+c.scope(now))
	q.Set("X-Amz-Date", now.Format(timeFormat))
	q.Set("X-Amz-Expires", strconv.Itoa(int(expires/time.Second)))
	q.Set("X-Amz-SignedHeaders", "host")
	signed := canonicalQuery(q)
	canonical := strings.Join([]string{method, u.RawPath, signed, "host:" + u.Host + "\n", "host", unsignedPayload}, "\n")
	u.RawQuery = signed + "&X-Amz-Signature=" + c.signature(now, canonical)
	return u.String(), nil
}

// do makes a signed request with a body held in memory.
func (c *Client) do(ctx context.Context, method, key string, body []byte) (*http.Response, error) {
	sum := sha256.Sum256(body)
	return c.send(ctx, c.requests(), method, key, nil, bytes.NewReader(body), int64(len(body)), hex.EncodeToString(sum[:]))
}

// send makes a signed request; payload is the body's SHA-256 in hex.
func (c *Client) send(ctx context.Context, client *http.Client, method, key string, query url.Values, body io.Reader, size int64, payload string) (*http.Response, error) {
	u, err := c.object(key)
	if err != nil {
		return nil, err
	}
	q := canonicalQuery(query)
	u.RawQuery = q
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	if size == 0 {
		req.Body = http.NoBody
	}
	now := c.now()
	req.Header.Set("X-Amz-Content-Sha256", payload)
	req.Header.Set("X-Amz-Date", now.Format(timeFormat))
	signed := "host;x-amz-content-sha256;x-amz-date"
	headers := "host:" + u.Host + "\nx-amz-content-sha256:" + payload + "\nx-amz-date:" + now.Format(timeFormat) + "\n"
	canonical := strings.Join([]string{method, u.RawPath, q, headers, signed, payload}, "\n")
	req.Header.Set("Authorization", fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		algorithm, c.AccessKey, c.scope(now), signed, c.signature(now, canonical)))
	return client.Do(req)
}

// Transport reaches storage, which may run on this server.
var Transport = netguard.Transport(netguard.NoMetadata)

// requests is the client for what is quick.
func (c *Client) requests() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: Transport}
}

// transfers is the client for uploads and downloads that may be large:
// without a timeout of its own, so the context bounds them.
func (c *Client) transfers() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Transport: Transport}
}

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// PutFile uploads a file, which may be large (up to 5 GiB, a single PUT's
// limit).
func (c *Client) PutFile(ctx context.Context, key, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	resp, err := c.send(ctx, c.transfers(), http.MethodPut, key, nil, f, size, hex.EncodeToString(h.Sum(nil)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return responseError(resp, http.StatusOK)
}

// Get downloads an object onto w and returns its size.
func (c *Client) Get(ctx context.Context, key string, w io.Writer) (int64, error) {
	resp, err := c.send(ctx, c.transfers(), http.MethodGet, key, nil, nil, 0, emptySHA256)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := responseError(resp, http.StatusOK); err != nil {
		return 0, err
	}
	return io.Copy(w, resp.Body)
}

// Object is an object List found.
type Object struct {
	Key          string    `xml:"Key"`
	Size         int64     `xml:"Size"`
	LastModified time.Time `xml:"LastModified"`
}

// List returns the objects whose keys start with prefix.
func (c *Client) List(ctx context.Context, prefix string) ([]Object, error) {
	var all []Object
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := c.send(ctx, c.requests(), http.MethodGet, "", q, nil, 0, emptySHA256)
		if err != nil {
			return nil, err
		}
		var page struct {
			Contents  []Object `xml:"Contents"`
			Truncated bool     `xml:"IsTruncated"`
			Next      string   `xml:"NextContinuationToken"`
		}
		err = responseError(resp, http.StatusOK)
		if err == nil {
			err = xml.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&page)
		}
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		all = append(all, page.Contents...)
		if !page.Truncated || page.Next == "" {
			return all, nil
		}
		token = page.Next
	}
}

// Put uploads a small object.
func (c *Client) Put(ctx context.Context, key string, body []byte) error {
	resp, err := c.do(ctx, http.MethodPut, key, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return responseError(resp, http.StatusOK)
}

// Stat returns an object's size, and whether it is there.
func (c *Client) Stat(ctx context.Context, key string) (int64, bool, error) {
	resp, err := c.do(ctx, http.MethodHead, key, nil)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return 0, false, nil
	}
	if err := responseError(resp, http.StatusOK); err != nil {
		return 0, false, err
	}
	return resp.ContentLength, true, nil
}

// Delete removes an object; one that is not there is no error.
func (c *Client) Delete(ctx context.Context, key string) error {
	resp, err := c.do(ctx, http.MethodDelete, key, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return responseError(resp, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
}

// Check writes and removes a small object, to show the bucket can be used.
func (c *Client) Check(ctx context.Context, key string) error {
	if err := c.Put(ctx, key, []byte("dokforge\n")); err != nil {
		return err
	}
	return c.Delete(ctx, key)
}

// Error is an error response from the storage.
type Error struct {
	Status  int
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func (e *Error) Error() string {
	switch {
	case e.Code != "" && e.Message != "":
		return fmt.Sprintf("storage: %s: %s", e.Code, e.Message)
	case e.Code != "":
		return "storage: " + e.Code
	}
	return fmt.Sprintf("storage: HTTP %d", e.Status)
}

func responseError(resp *http.Response, ok ...int) error {
	for _, s := range ok {
		if resp.StatusCode == s {
			return nil
		}
	}
	e := &Error{Status: resp.StatusCode}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = xml.Unmarshal(body, e)
	return e
}

func (c *Client) scope(now time.Time) string {
	return now.Format("20060102") + "/" + c.Region + "/s3/aws4_request"
}

func (c *Client) signature(now time.Time, canonical string) string {
	sum := sha256.Sum256([]byte(canonical))
	toSign := strings.Join([]string{algorithm, now.Format(timeFormat), c.scope(now), hex.EncodeToString(sum[:])}, "\n")
	key := hmacSHA256([]byte("AWS4"+c.SecretKey), now.Format("20060102"))
	key = hmacSHA256(key, c.Region)
	key = hmacSHA256(key, "s3")
	key = hmacSHA256(key, "aws4_request")
	return hex.EncodeToString(hmacSHA256(key, toSign))
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// canonicalQuery sorts and encodes query parameters as SigV4 wants.
func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		for _, v := range q[k] {
			parts = append(parts, encode(k, true)+"="+encode(v, true))
		}
	}
	return strings.Join(parts, "&")
}

// encodePath encodes each segment of a path, keeping the slashes.
func encodePath(p string) string { return encode(p, false) }

// encode percent-encodes everything but unreserved characters, and slashes
// unless all is set.
func encode(s string, all bool) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
			c == '-' || c == '_' || c == '.' || c == '~' || (c == '/' && !all) {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}
