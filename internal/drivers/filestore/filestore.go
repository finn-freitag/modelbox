// Package filestore downloads model files into a directory that a backend
// reads them from. It is shared by the drivers whose models are plain files
// (whispercpp, sdcpp).
//
// A file is written to a hidden temporary file next to its target while it is
// hashed, checked against sha256 and the size cap, synced and atomically
// renamed into place. Downloads only go to allowlisted https hosts.
package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/drivers"
)

const (
	maxRedirects = 5
	// stallTimeout aborts a download that delivers no data for this long.
	stallTimeout     = 2 * time.Minute
	progressInterval = 500 * time.Millisecond
)

// File is a model file to install. The caller has validated Name (relative to
// the store's directory, without "..") and URL.
type File struct {
	Name   string
	URL    string
	SHA256 string
	// Size is the exact size; 0 = unknown.
	Size int64
}

// Store manages the files below one directory. It is safe for concurrent use.
type Store struct {
	dir     string
	driver  string // prefix of error messages
	maxSize int64
	dl      *http.Client
	log     *slog.Logger

	resumeDelay time.Duration // grows with every failure in a row

	mu       sync.Mutex
	verified map[string]verifiedFile // file name -> last verified state
	files    map[string]*sync.Mutex  // per file name download lock
}

type verifiedFile struct {
	size    int64
	modTime time.Time
	sha256  string
}

// New returns a store for dir, which is created if it is missing. transport
// may be nil.
func New(driver, dir string, maxSize int64, transport http.RoundTripper, log *slog.Logger) (*Store, error) {
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("%s: models_dir must be an absolute path", driver)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("%s: models_dir: %w", driver, err)
	}
	if transport == nil {
		transport = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: time.Minute,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	dir = filepath.Clean(dir)
	removeTemp(dir)
	return &Store{resumeDelay: 2 * time.Second, dir: dir, driver: driver, maxSize: maxSize, log: log,
		dl:       &http.Client{Transport: transport, CheckRedirect: checkRedirect},
		verified: map[string]verifiedFile{}, files: map[string]*sync.Mutex{}}, nil
}

// tempMark is part of the names of unfinished downloads.
const tempMark = ".part-"

// removeTemp deletes what an interrupted process left behind.
func removeTemp(dir string) {
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && strings.HasPrefix(e.Name(), ".") && strings.Contains(e.Name(), tempMark) {
			_ = os.Remove(p)
		}
		return nil
	})
}

// Path is the absolute path of a file.
func (d *Store) Path(name string) string { return filepath.Join(d.dir, filepath.FromSlash(name)) }

// checkRedirect allows at most maxRedirects https redirects to Hugging Face
// hosts (huggingface.co, hf.co and its CDN subdomains such as
// us.aws.cdn.hf.co / cdn-lfs.hf.co). The original URL is validated with
// catalog.ValidateDownloadURL before the request; the sha256 check remains
// the integrity guarantee.
var errRedirect = errors.New("redirect refused")

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return fmt.Errorf("%w: too many redirects (> %d)", errRedirect, maxRedirects)
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("%w: non-https URL %s://%s", errRedirect, req.URL.Scheme, req.URL.Host)
	}
	if !redirectHostAllowed(req.URL.Hostname()) || req.URL.Port() != "" || req.URL.User != nil {
		return fmt.Errorf("%w: host %q", errRedirect, req.URL.Host)
	}
	return nil
}

func redirectHostAllowed(h string) bool {
	h = strings.ToLower(h)
	return h == "huggingface.co" || h == "hf.co" || strings.HasSuffix(h, ".hf.co") || strings.HasSuffix(h, ".huggingface.co")
}

// PermanentError marks failures that retrying cannot fix (checksum
// mismatch, invalid reference, file too large, HTTP 404/403).
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string   { return e.Err.Error() }
func (e *PermanentError) Unwrap() error   { return e.Err }
func (e *PermanentError) Permanent() bool { return true }

// Permanent returns a formatted PermanentError.
func Permanent(format string, args ...any) error {
	return &PermanentError{Err: fmt.Errorf(format, args...)}
}

// CheckFile validates the download URL and checksum of a file.
func CheckFile(driver, rawURL, sha string) error {
	if err := catalog.ValidateDownloadURL(rawURL); err != nil {
		return &PermanentError{Err: fmt.Errorf("%s: %w", driver, err)}
	}
	if len(sha) != 64 || strings.ToLower(sha) != sha {
		return Permanent("%s: sha256 must be 64 lowercase hex characters", driver)
	}
	if _, err := hex.DecodeString(sha); err != nil {
		return Permanent("%s: invalid sha256", driver)
	}
	return nil
}

func (d *Store) lock(name string) *sync.Mutex {
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.files[name]
	if !ok {
		m = &sync.Mutex{}
		d.files[name] = m
	}
	return m
}

// Digest returns "sha256:<hex>" of a file verified in this process whose size
// and modification time have not changed since, else "".
func (d *Store) Digest(name string, fi fs.FileInfo) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if v, ok := d.verified[name]; ok && v.size == fi.Size() && v.modTime.Equal(fi.ModTime()) {
		return "sha256:" + v.sha256
	}
	return ""
}

// Ensure installs f unless a file with the expected sha256 is present.
func (d *Store) Ensure(ctx context.Context, f File, progress drivers.ProgressFunc) error {
	if err := d.ensure(ctx, f, progress); err != nil {
		return fmt.Errorf("%s: %w", d.driver, err)
	}
	return nil
}

func (d *Store) ensure(ctx context.Context, f File, progress drivers.ProgressFunc) error {
	lk := d.lock(f.Name)
	lk.Lock()
	defer lk.Unlock()

	target := d.Path(f.Name)
	if ok, err := d.verifyExisting(ctx, target, f.Name, f.SHA256); err != nil {
		return err
	} else if ok {
		if progress != nil {
			if fi, err := os.Stat(target); err == nil {
				progress(fi.Size(), fi.Size())
			}
		}
		return nil
	}
	return d.download(ctx, f, target, progress)
}

// Remove deletes a file; a missing one is not an error.
func (d *Store) Remove(name string) error {
	lk := d.lock(name)
	lk.Lock()
	defer lk.Unlock()
	if err := os.Remove(d.Path(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: remove %s: %w", d.driver, name, err)
	}
	d.mu.Lock()
	delete(d.verified, name)
	d.mu.Unlock()
	return nil
}

// verifyExisting reports whether target exists with the wanted hash. A
// file with different content is left in place (the download replaces it
// atomically).
func (d *Store) verifyExisting(ctx context.Context, target, name, want string) (bool, error) {
	fi, err := os.Stat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w", err)
	}
	if !fi.Mode().IsRegular() {
		return false, Permanent("%s exists and is not a regular file", target)
	}
	d.mu.Lock()
	v, ok := d.verified[name]
	d.mu.Unlock()
	if ok && v.size == fi.Size() && v.modTime.Equal(fi.ModTime()) {
		return v.sha256 == want, nil
	}
	sum, err := hashFile(ctx, target)
	if err != nil {
		return false, fmt.Errorf("hash %s: %w", name, err)
	}
	d.mu.Lock()
	d.verified[name] = verifiedFile{size: fi.Size(), modTime: fi.ModTime(), sha256: sum}
	d.mu.Unlock()
	if sum != want {
		d.log.Warn("existing model file has unexpected sha256; downloading again", "file", name, "have", sum, "want", want)
	}
	return sum == want, nil
}

func hashFile(ctx context.Context, p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, &ctxReader{ctx: ctx, r: f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// maxResumes bounds how often a download continues without getting any
// further data.
const maxResumes = 5

// download fetches f into target. A connection that breaks is continued with
// a range request: image models are many gigabytes large.
func (d *Store) download(ctx context.Context, f File, target string, progress drivers.ProgressFunc) (err error) {
	if f.Size > d.maxSize {
		return Permanent("%s is %d bytes, exceeds max_download_size %d", f.Name, f.Size, d.maxSize)
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	out, err := os.CreateTemp(dir, "."+filepath.Base(target)+tempMark+"*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer func() {
		out.Close() // no-op after the explicit Close
		if err != nil {
			os.Remove(tmp)
		}
	}()
	if err := out.Chmod(0o644); err != nil {
		return err
	}

	t := &transfer{d: d, f: f, out: out, hash: sha256.New(), total: f.Size, progress: progress}
	for failures := 0; ; {
		before := t.done
		more, err := t.fetch(ctx)
		if err == nil {
			break
		}
		if t.done > before {
			failures = 0
		}
		if failures++; !more || failures > maxResumes || ctx.Err() != nil {
			return fmt.Errorf("download %s: %w", f.Name, err)
		}
		d.log.Warn("download interrupted, continuing", "file", f.Name, "at", t.done, "err", err)
		select {
		case <-time.After(time.Duration(failures) * d.resumeDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	sum := hex.EncodeToString(t.hash.Sum(nil))
	if sum != f.SHA256 {
		return Permanent("sha256 mismatch for %s: expected %s, got %s", f.Name, f.SHA256, sum)
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		return err
	}
	syncDir(dir)
	if fi, err := os.Stat(target); err == nil {
		d.mu.Lock()
		d.verified[f.Name] = verifiedFile{size: fi.Size(), modTime: fi.ModTime(), sha256: sum}
		d.mu.Unlock()
	}
	if progress != nil {
		progress(t.done, t.done)
	}
	d.log.Info("model downloaded", "file", f.Name, "bytes", t.done)
	return nil
}

// transfer is the state of one download across several connections.
type transfer struct {
	d           *Store
	f           File
	out         *os.File
	hash        hash.Hash
	done, total int64 // total 0 = unknown
	progress    drivers.ProgressFunc
	last        time.Time
}

// fetch requests the file from offset done on and reads it to the end. more
// reports whether continuing after an error makes sense.
func (t *transfer) fetch(ctx context.Context) (more bool, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.f.URL, nil)
	if err != nil {
		return false, &PermanentError{Err: err}
	}
	req.Header.Set("User-Agent", "modelbox-node")
	if t.done > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", t.done))
	}
	resp, err := t.d.dl.Do(req)
	if err != nil {
		if errors.Is(err, errRedirect) {
			return false, &PermanentError{Err: err}
		}
		return t.done > 0, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		if t.done > 0 { // the server ignored the range: start over
			if err := t.restart(); err != nil {
				return false, err
			}
		}
	case http.StatusPartialContent:
		if t.done == 0 || !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", t.done)) {
			return false, fmt.Errorf("unexpected range %q", resp.Header.Get("Content-Range"))
		}
	case http.StatusNotFound, http.StatusForbidden, http.StatusUnauthorized, http.StatusGone:
		// Signed CDN links can expire: when continuing, ask for a new one.
		if t.done > 0 {
			return true, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return false, Permanent("HTTP %d", resp.StatusCode)
	default:
		return t.done > 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength >= 0 {
		total := t.done + resp.ContentLength
		if t.f.Size > 0 && total != t.f.Size {
			return false, Permanent("server offers %d bytes, expected %d", total, t.f.Size)
		}
		t.total = total
	}
	if t.total > t.d.maxSize {
		return false, Permanent("%d bytes exceed max_download_size %d", t.total, t.d.maxSize)
	}

	// Stall watchdog: cancel when no data arrives for stallTimeout.
	stall := time.AfterFunc(stallTimeout, func() { cancel(fmt.Errorf("no data for %s", stallTimeout)) })
	defer stall.Stop()

	buf := make([]byte, 256<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(stallTimeout)
			if t.done+int64(n) > t.d.maxSize {
				return false, Permanent("exceeds max_download_size %d", t.d.maxSize)
			}
			if _, err := t.out.Write(buf[:n]); err != nil {
				return false, fmt.Errorf("write: %w", err)
			}
			t.hash.Write(buf[:n])
			t.done += int64(n)
			if t.progress != nil && time.Since(t.last) >= progressInterval {
				t.last = time.Now()
				t.progress(t.done, t.total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) {
				rerr = c
			}
			return true, rerr
		}
	}
	if t.total > 0 && t.done != t.total {
		return t.done < t.total, fmt.Errorf("got %d of %d bytes", t.done, t.total)
	}
	return false, nil
}

func (t *transfer) restart() error {
	if _, err := t.out.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := t.out.Truncate(0); err != nil {
		return err
	}
	t.hash.Reset()
	t.done = 0
	return nil
}

func syncDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		f.Close()
	}
}
