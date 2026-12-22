// Package nextcloud is the adapter for Nextcloud over WebDAV.
//
// What it relies on, measured against Nextcloud 35 (docs/spikes.md):
//
//   - Every write is a chunked upload v2. The final MOVE of the upload's
//     .file carries the precondition on the target: a WebDAV If with the
//     target's ETag (replace) or Overwrite: F (create). If-Match on that MOVE
//     would test the upload folder, not the target. A single PUT is never
//     used: one cut short overwrites the file in place with half the bytes.
//   - Nextcloud keeps an ETag when a file is written twice within the same
//     second, so a stale tag can pass. The adapter waits out the second
//     before it trusts a tag it read or wrote, and compares the size as
//     well. Two writes in the same second with the same size remain the
//     known residual risk.
//   - The GET of a file carries the ETag of the delivered bytes; a GET with
//     If-Match therefore returns exactly the version it names.
//   - An open lock (files_lock, an office session) shows in PROPFIND as
//     nc:lock; a write by anyone else gets 423.
//   - Team folders and shares are mount roots at the top level
//     (nc:is-mount-root); they never move.
package nextcloud

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/guard"
	"github.com/wir-drei-digital/files/internal/httpx"
	"github.com/wir-drei-digital/files/internal/names"
)

// ChunkSize of an upload: small enough that a chunk passes a proxy's body
// timeout on a slow link (10 MiB in 60 s needs about 0.17 MiB/s).
const ChunkSize = 10 << 20

// SecondWait is how long the adapter waits for the storage's clock to pass
// the second of a write before it trusts the write's tag.
const SecondWait = 1100 * time.Millisecond

// SearchLimit caps search hits when the query names none.
const SearchLimit = 50

const (
	davFiles   = "remote.php/dav/files/"
	davUploads = "remote.php/dav/uploads/"
)

// Routes are every route the adapter sends to, for the guard. basePath is
// the path of the server address ("" or "/nextcloud"), user the WebDAV user.
// The guard matches decoded paths, so the login goes in as it is, not escaped.
func Routes(basePath, user string) []guard.Route {
	b := regexp.QuoteMeta(strings.TrimSuffix(basePath, "/"))
	u := regexp.QuoteMeta(user)
	files := b + "/" + davFiles + u + "(/.*)?"
	upload := b + "/" + davUploads + u + "/files-[0-9a-z]+"
	return []guard.Route{
		guard.R("PROPFIND", files, guard.Read),
		guard.R(http.MethodGet, files, guard.Read),
		guard.R("SEARCH", b+"/remote.php/dav/", guard.Read),
		guard.R("MKCOL", files, guard.Mkdir),
		guard.R("MOVE", files, guard.Move),
		guard.R("MKCOL", upload, guard.Staging),
		guard.R(http.MethodPut, upload+"/[0-9]+", guard.Staging),
		guard.R(http.MethodDelete, upload, guard.Staging),
		guard.R("MOVE", upload+`/\.file`, guard.Replace),
	}
}

// Options configure the adapter.
type Options struct {
	// User is the WebDAV user id (the login of the account).
	User string
	// Sleep waits; tests replace it.
	Sleep func(time.Duration)
	// ChunkSize overrides ChunkSize (tests).
	ChunkSize int64
	// WebBase is the address people open documents at; defaults to the
	// client's base (in proxy mode that is the proxy, so the platform may
	// set the storage's real address).
	WebBase string
}

// Adapter talks to one Nextcloud account.
type Adapter struct {
	c       *httpx.Client
	user    string
	base    string // client base without trailing slash
	prefix  string // decoded path prefix of a file href
	sleep   func(time.Duration)
	chunk   int64
	webBase string
	roots   map[string]bool // top-level names that are mount roots
}

// New binds the adapter to a client built with Routes.
func New(c *httpx.Client, o Options) *Adapter {
	base := strings.TrimSuffix(c.Base().String(), "/")
	bp := strings.TrimSuffix(c.Base().Path, "/")
	a := &Adapter{c: c, user: o.User, base: base, sleep: o.Sleep, chunk: o.ChunkSize, webBase: o.WebBase,
		prefix: bp + "/" + davFiles + o.User + "/"}
	if a.sleep == nil {
		a.sleep = time.Sleep
	}
	if a.chunk <= 0 {
		a.chunk = ChunkSize
	}
	if a.webBase == "" {
		a.webBase = base
	}
	return a
}

// Capabilities of Nextcloud.
func (a *Adapter) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{
		EditingVisible: true,
		Chunked:        true,
		ResidualRisk:   "two writes within the same second with the same size are not told apart",
	}
}

// --- paths -------------------------------------------------------------------

func escape(p string) string {
	if p == "" {
		return ""
	}
	segs := strings.Split(names.NFC(p), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func (a *Adapter) fileURL(p string) string {
	return a.c.URL(davFiles + url.PathEscape(a.user) + "/" + escape(p))
}

func (a *Adapter) uploadURL(id string, rest string) string {
	u := a.c.URL(davUploads + url.PathEscape(a.user) + "/" + id)
	if rest != "" {
		u += "/" + rest
	}
	return u
}

// pathOf turns an href into a path relative to the user's root.
func (a *Adapter) pathOf(href string) (string, bool) {
	if u, err := url.Parse(href); err == nil && u.Path != "" {
		href = u.EscapedPath()
	}
	segs := strings.Split(href, "/")
	for i, s := range segs {
		d, err := url.PathUnescape(s)
		if err != nil {
			return "", false
		}
		segs[i] = d
	}
	full := strings.Join(segs, "/")
	if !strings.HasSuffix(full, "/") && full+"/" == a.prefix {
		return "", true
	}
	if !strings.HasPrefix(full, a.prefix) {
		return "", false
	}
	return names.NFC(strings.TrimSuffix(strings.TrimPrefix(full, a.prefix), "/")), true
}

// --- requests ----------------------------------------------------------------

func (a *Adapter) do(ctx context.Context, method, u string, body io.Reader, hdr map[string]string, opts ...httpx.ReqOpt) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, errs.New(errs.Usage, "").Msg("bad request address")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return a.c.Do(req, opts...)
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
}

const propfindBody = `<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns" xmlns:nc="http://nextcloud.org/ns"><d:prop>
<d:getlastmodified/><d:getetag/><d:getcontentlength/><d:resourcetype/>
<oc:fileid/><oc:permissions/><nc:mount-type/><nc:is-mount-root/>
<nc:lock/><nc:lock-owner/><nc:lock-owner-type/>
</d:prop></d:propfind>`

type multistatus struct {
	Responses []response `xml:"DAV: response"`
}

type response struct {
	Href     string     `xml:"DAV: href"`
	Propstat []propstat `xml:"DAV: propstat"`
}

type propstat struct {
	Status string `xml:"DAV: status"`
	Prop   prop   `xml:"DAV: prop"`
}

type prop struct {
	LastModified string `xml:"DAV: getlastmodified"`
	ETag         string `xml:"DAV: getetag"`
	Length       string `xml:"DAV: getcontentlength"`
	Type         struct {
		Collection *struct{} `xml:"DAV: collection"`
	} `xml:"DAV: resourcetype"`
	FileID        string `xml:"http://owncloud.org/ns fileid"`
	Permissions   string `xml:"http://owncloud.org/ns permissions"`
	MountType     string `xml:"http://nextcloud.org/ns mount-type"`
	MountRoot     string `xml:"http://nextcloud.org/ns is-mount-root"`
	Lock          string `xml:"http://nextcloud.org/ns lock"`
	LockOwner     string `xml:"http://nextcloud.org/ns lock-owner"`
	LockOwnerType string `xml:"http://nextcloud.org/ns lock-owner-type"`
}

// item is one parsed PROPFIND or SEARCH response.
type item struct {
	path      string
	p         prop
	mountRoot bool
}

func (a *Adapter) parse(r io.Reader) ([]item, error) {
	var ms multistatus
	if err := xml.NewDecoder(io.LimitReader(r, 64<<20)).Decode(&ms); err != nil {
		return nil, errs.New(errs.Server, "unexpected").Msg("unreadable reply")
	}
	var out []item
	for _, res := range ms.Responses {
		p, ok := a.pathOf(res.Href)
		if !ok {
			continue
		}
		it := item{path: p}
		for _, ps := range res.Propstat {
			if strings.Contains(ps.Status, " 200") {
				it.p = ps.Prop
			}
		}
		it.mountRoot = it.p.MountRoot == "true" || it.p.MountRoot == "1"
		out = append(out, it)
	}
	return out, nil
}

// propfind returns the items and the server's Date of the reply.
func (a *Adapter) propfind(ctx context.Context, p, depth string) ([]item, time.Time, error) {
	resp, err := a.do(ctx, "PROPFIND", a.fileURL(p), strings.NewReader(propfindBody),
		map[string]string{"Depth": depth, "Content-Type": "application/xml; charset=utf-8"})
	if err != nil {
		return nil, time.Time{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusMultiStatus:
	case http.StatusNotFound:
		drain(resp)
		return nil, time.Time{}, errs.New(errs.NotFound, "")
	default:
		drain(resp)
		return nil, time.Time{}, a.c.Status(resp)
	}
	date, _ := http.ParseTime(resp.Header.Get("Date"))
	items, err := a.parse(resp.Body)
	return items, date, err
}

func trimTag(v string) string { return strings.Trim(strings.TrimPrefix(v, "W/"), `"`) }

func (a *Adapter) entry(it item) adapter.Entry {
	pr := it.p
	e := adapter.Entry{Path: it.path, Kind: adapter.KindFile, Version: pr.ETag, ID: pr.FileID}
	if pr.Type.Collection != nil {
		e.Kind = adapter.KindFolder
	} else {
		e.Size, _ = strconv.ParseInt(pr.Length, 10, 64)
	}
	if t, err := http.ParseTime(pr.LastModified); err == nil {
		e.Modified = t
	}
	if e.IsDir() {
		e.Writable = strings.ContainsAny(pr.Permissions, "CK")
	} else {
		e.Writable = strings.Contains(pr.Permissions, "W")
	}
	if (pr.Lock == "1" || pr.Lock == "true") && pr.LockOwner != a.user {
		e.Editing = "lock"
		if pr.LockOwnerType == "1" { // an app: an office session
			e.Editing = "editing"
		}
	}
	e.Root = it.path == "" || (it.mountRoot && !strings.Contains(it.path, "/"))
	if e.ID != "" {
		e.WebURL = a.webBase + "/index.php/f/" + url.PathEscape(e.ID)
	}
	return e
}

// withTop fills TopRoot from the top-level mount roots, read once.
func (a *Adapter) withTop(ctx context.Context, e adapter.Entry) adapter.Entry {
	if e.Path == "" {
		return e
	}
	top, _, _ := strings.Cut(e.Path, "/")
	if a.roots == nil {
		a.roots = map[string]bool{}
		if items, _, err := a.propfind(ctx, "", "1"); err == nil {
			for _, it := range items {
				if it.mountRoot && it.path != "" {
					a.roots[it.path] = true
				}
			}
		}
	}
	if a.roots[top] {
		e.TopRoot = top
	}
	return e
}

func (a *Adapter) stat(ctx context.Context, p string) (adapter.Entry, time.Time, error) {
	items, date, err := a.propfind(ctx, p, "0")
	if err != nil {
		return adapter.Entry{}, date, err
	}
	for _, it := range items {
		if it.path == names.NFC(p) {
			return a.withTop(ctx, a.entry(it)), date, nil
		}
	}
	return adapter.Entry{}, date, errs.New(errs.Server, "unexpected").Msg("the reply did not name the item")
}

// Stat describes one item.
func (a *Adapter) Stat(ctx context.Context, p string) (adapter.Entry, error) {
	e, _, err := a.stat(ctx, p)
	return e, err
}

// List returns one level; Nextcloud answers it in one reply.
func (a *Adapter) List(ctx context.Context, dir, _ string) ([]adapter.Entry, string, error) {
	items, _, err := a.propfind(ctx, dir, "1")
	if err != nil {
		return nil, "", err
	}
	var out []adapter.Entry
	self := names.NFC(dir)
	for _, it := range items {
		if it.path == self {
			if it.p.Type.Collection == nil {
				return nil, "", errs.New(errs.Usage, "").Msg("not a folder")
			}
			continue
		}
		out = append(out, a.withTop(ctx, a.entry(it)))
	}
	return out, "", nil
}

// --- search ------------------------------------------------------------------

func likeLiteral(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(r.Replace(names.NFC(s))))
	return b.String()
}

func xmlText(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Search finds names containing the text (no content search on Nextcloud).
func (a *Adapter) Search(ctx context.Context, q adapter.Query) ([]adapter.Entry, bool, error) {
	if q.Content {
		return nil, false, errs.New(errs.Usage, "").Msg("this storage cannot search contents")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = SearchLimit
	}
	scope := "/files/" + a.user
	if q.In != "" {
		scope += "/" + names.NFC(strings.Trim(q.In, "/"))
	}
	body := `<?xml version="1.0" encoding="utf-8"?>
<d:searchrequest xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns" xmlns:nc="http://nextcloud.org/ns"><d:basicsearch>
<d:select><d:prop><d:getlastmodified/><d:getetag/><d:getcontentlength/><d:resourcetype/><oc:fileid/><oc:permissions/><nc:mount-type/><nc:is-mount-root/><nc:lock/><nc:lock-owner/><nc:lock-owner-type/></d:prop></d:select>
<d:from><d:scope><d:href>` + xmlText(scope) + `</d:href><d:depth>infinity</d:depth></d:scope></d:from>
<d:where><d:like><d:prop><d:displayname/></d:prop><d:literal>%` + likeLiteral(q.Text) + `%</d:literal></d:like></d:where>
<d:orderby><d:order><d:prop><d:displayname/></d:prop><d:ascending/></d:order></d:orderby>
<d:limit><d:nresults>` + strconv.Itoa(limit+1) + `</d:nresults></d:limit>
</d:basicsearch></d:searchrequest>`
	resp, err := a.do(ctx, "SEARCH", a.c.URL("remote.php/dav/"), strings.NewReader(body),
		map[string]string{"Content-Type": "text/xml; charset=utf-8"})
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusMultiStatus:
	case http.StatusNotFound:
		drain(resp)
		return nil, false, errs.New(errs.NotFound, "")
	default:
		drain(resp)
		return nil, false, a.c.Status(resp)
	}
	items, err := a.parse(resp.Body)
	if err != nil {
		return nil, false, err
	}
	var out []adapter.Entry
	for _, it := range items {
		if it.path == "" {
			continue
		}
		out = append(out, a.withTop(ctx, a.entry(it)))
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// findByID looks up where an item with this id lives now.
func (a *Adapter) findByID(ctx context.Context, id string) (string, bool) {
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return "", false
	}
	body := `<?xml version="1.0" encoding="utf-8"?>
<d:searchrequest xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:basicsearch>
<d:select><d:prop><oc:fileid/></d:prop></d:select>
<d:from><d:scope><d:href>` + xmlText("/files/"+a.user) + `</d:href><d:depth>infinity</d:depth></d:scope></d:from>
<d:where><d:eq><d:prop><oc:fileid/></d:prop><d:literal>` + id + `</d:literal></d:eq></d:where>
<d:limit><d:nresults>2</d:nresults></d:limit>
</d:basicsearch></d:searchrequest>`
	resp, err := a.do(ctx, "SEARCH", a.c.URL("remote.php/dav/"), strings.NewReader(body),
		map[string]string{"Content-Type": "text/xml; charset=utf-8"})
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMultiStatus {
		drain(resp)
		return "", false
	}
	items, err := a.parse(resp.Body)
	if err != nil || len(items) != 1 || items[0].p.FileID != id {
		return "", false
	}
	return items[0].path, true
}

// gone tells deleted from moved.
func (a *Adapter) gone(ctx context.Context, id string) error {
	if id != "" {
		if np, ok := a.findByID(ctx, id); ok {
			return errs.New(errs.Gone, "moved").With("new_path", np)
		}
	}
	return errs.New(errs.Gone, "deleted")
}

// --- download ----------------------------------------------------------------

// sameSecond reports whether the item was written in the second the server
// answered in: another write in that second could keep the tag.
func sameSecond(e adapter.Entry, date time.Time) bool {
	return !date.IsZero() && !e.Modified.IsZero() && !e.Modified.Before(date.Truncate(time.Second))
}

// Download writes the file's bytes to w and returns the entry of exactly
// those bytes: the GET carries If-Match on a tag read once the item's second
// had passed, so the bytes and the tag belong together.
func (a *Adapter) Download(ctx context.Context, p string, w io.Writer) (adapter.Entry, error) {
	for attempt := 0; ; attempt++ {
		st, date, err := a.stat(ctx, p)
		if err != nil {
			return adapter.Entry{}, err
		}
		if st.IsDir() {
			return adapter.Entry{}, errs.New(errs.Usage, "").Msg("is a folder")
		}
		if sameSecond(st, date) {
			a.sleep(SecondWait)
			if st, _, err = a.stat(ctx, p); err != nil {
				return adapter.Entry{}, err
			}
		}
		// identity: a server that compresses answers with another ETag
		// (Apache: "<tag>-gzip"), and the bytes would not be the file's.
		resp, err := a.do(ctx, http.MethodGet, a.fileURL(p), nil,
			map[string]string{"If-Match": st.Version, "Accept-Encoding": "identity"})
		if err != nil {
			return adapter.Entry{}, err
		}
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusPreconditionFailed:
			drain(resp)
			if attempt == 0 {
				continue
			}
			return adapter.Entry{}, errs.New(errs.Busy, "version_unstable")
		case http.StatusNotFound:
			drain(resp)
			return adapter.Entry{}, errs.New(errs.NotFound, "")
		default:
			drain(resp)
			return adapter.Entry{}, a.c.Status(resp)
		}
		if tag := resp.Header.Get("ETag"); tag != "" && trimTag(tag) != trimTag(st.Version) {
			drain(resp)
			return adapter.Entry{}, errs.New(errs.Busy, "version_unstable")
		}
		n, err := io.Copy(w, resp.Body)
		resp.Body.Close()
		if err != nil {
			if e := errs.As(err); e != nil {
				return adapter.Entry{}, e
			}
			if _, ok := err.(interface{ Timeout() bool }); ok {
				return adapter.Entry{}, errs.New(errs.Transport, "timeout")
			}
			return adapter.Entry{}, err
		}
		if n != st.Size {
			return adapter.Entry{}, errs.New(errs.Transport, "network").Msg("the download was cut short")
		}
		return st, nil
	}
}

// --- uploads -----------------------------------------------------------------

func uploadID(ctx context.Context) string {
	if op, ok := adapter.OpFrom(ctx); ok && op.Upload != "" {
		return op.Upload
	}
	b := make([]byte, 8)
	rand.Read(b)
	return "files-" + hex.EncodeToString(b)
}

// upload sends body as chunks into an upload folder and ends with the final
// MOVE onto p carrying cond (If or Overwrite: F). On a failure before the
// final MOVE it removes the upload folder.
func (a *Adapter) upload(ctx context.Context, p string, body adapter.Body, cond map[string]string) (*http.Response, error) {
	id := uploadID(ctx)
	dest := a.fileURL(p)
	total := strconv.FormatInt(body.Size(), 10)
	resp, err := a.do(ctx, "MKCOL", a.uploadURL(id, ""), nil, map[string]string{"Destination": dest})
	if err != nil {
		return nil, err
	}
	drain(resp)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusMethodNotAllowed {
		return nil, a.c.Status(resp)
	}
	cleanup := func() { _ = a.abandon(context.WithoutCancel(ctx), id) }
	size := body.Size()
	for n, off := 1, int64(0); off < size || n == 1; n++ {
		l := min(a.chunk, size-off)
		sec := io.NewSectionReader(body, off, l)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, a.uploadURL(id, fmt.Sprintf("%05d", n)), sec)
		req.ContentLength = l
		if l == 0 {
			req.Body = http.NoBody
		}
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(io.NewSectionReader(body, off, l)), nil }
		req.Header.Set("Destination", dest)
		req.Header.Set("OC-Total-Length", total)
		resp, err := a.c.Do(req)
		if err != nil {
			cleanup()
			return nil, err
		}
		drain(resp)
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
			cleanup()
			return nil, a.c.Status(resp)
		}
		off += l
	}
	hdr := map[string]string{"Destination": dest, "OC-Total-Length": total}
	for k, v := range cond {
		hdr[k] = v
	}
	resp, err = a.do(ctx, "MOVE", a.uploadURL(id, ".file"), nil, hdr, httpx.WaitLong())
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 500 {
		// The upload was refused; its folder stays otherwise.
		defer cleanup()
	}
	return resp, nil
}

func (a *Adapter) abandon(ctx context.Context, id string) error {
	resp, err := a.do(ctx, http.MethodDelete, a.uploadURL(id, ""), nil, nil)
	if err != nil {
		return err
	}
	drain(resp)
	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusOK, http.StatusNotFound:
		return nil
	}
	return a.c.Status(resp)
}

// Abandon removes the upload folder an op left behind.
func (a *Adapter) Abandon(ctx context.Context, op adapter.Op) error {
	if op.Upload == "" {
		return nil
	}
	return a.abandon(ctx, op.Upload)
}

// written decides which entry a write returns: once the second of the write
// has passed, the item must still have the write's id, tag and size;
// otherwise another write came in the same second and the version is not
// known (empty).
func (a *Adapter) written(ctx context.Context, p, tag, id string, size int64) (adapter.Entry, error) {
	a.sleep(SecondWait)
	st, _, err := a.stat(ctx, p)
	if err != nil {
		return adapter.Entry{Path: names.NFC(p), Kind: adapter.KindFile, Size: size, ID: id}, nil
	}
	if tag == "" || trimTag(st.Version) != trimTag(tag) || st.Size != size || (id != "" && st.ID != id) {
		st.Version = ""
	}
	return st, nil
}

func fileID(h http.Header) string {
	v := h.Get("OC-FileId")
	i := 0
	for i < len(v) && v[i] >= '0' && v[i] <= '9' {
		i++
	}
	n := strings.TrimLeft(v[:i], "0")
	if n == "" && i > 0 {
		n = "0"
	}
	return n
}

// Replace writes body over p while p is still at base.
func (a *Adapter) Replace(ctx context.Context, p string, base adapter.Entry, body adapter.Body) (adapter.Entry, error) {
	if base.Version == "" {
		return adapter.Entry{}, errs.New(errs.Refused, "no_precondition")
	}
	cur, _, err := a.stat(ctx, p)
	if errs.Is(err, errs.NotFound) {
		return adapter.Entry{}, a.gone(ctx, base.ID)
	}
	if err != nil {
		return adapter.Entry{}, err
	}
	if cur.IsDir() || (base.ID != "" && cur.ID != base.ID) {
		return adapter.Entry{}, errs.New(errs.Changed, "")
	}
	// An open edit first: taking a lock changes the tag as well.
	if cur.Editing != "" {
		return adapter.Entry{}, errs.New(errs.Locked, cur.Editing)
	}
	// A size change under the same tag is a write within the tag's second.
	if trimTag(cur.Version) != trimTag(base.Version) || cur.Size != base.Size {
		return adapter.Entry{}, errs.New(errs.Changed, "")
	}
	if !cur.Writable {
		return adapter.Entry{}, errs.New(errs.Forbidden, "")
	}
	cond := map[string]string{"If": "<" + a.fileURL(p) + `> (["` + trimTag(base.Version) + `"])`}
	resp, err := a.upload(ctx, p, body, cond)
	if err != nil {
		return adapter.Entry{}, err
	}
	drain(resp)
	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusCreated:
		return a.written(ctx, p, resp.Header.Get("ETag"), cur.ID, body.Size())
	case http.StatusPreconditionFailed:
		return adapter.Entry{}, errs.New(errs.Changed, "")
	case http.StatusNotFound:
		return adapter.Entry{}, a.gone(ctx, base.ID)
	case http.StatusLocked:
		return adapter.Entry{}, errs.New(errs.Locked, "lock")
	}
	return adapter.Entry{}, a.c.Status(resp)
}

// parentOK checks the folder a new item goes into.
func (a *Adapter) parentOK(ctx context.Context, p string) error {
	d := names.Dir(names.NFC(p))
	st, _, err := a.stat(ctx, d)
	if errs.Is(err, errs.NotFound) {
		return errs.New(errs.NoFolder, "")
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errs.New(errs.NoFolder, "")
	}
	if !st.Writable {
		return errs.New(errs.Forbidden, "")
	}
	return nil
}

// Create writes a new file; exists when the name is taken.
func (a *Adapter) Create(ctx context.Context, p string, body adapter.Body) (adapter.Entry, error) {
	if err := a.parentOK(ctx, p); err != nil {
		return adapter.Entry{}, err
	}
	resp, err := a.upload(ctx, p, body, map[string]string{"Overwrite": "F"})
	if err != nil {
		return adapter.Entry{}, err
	}
	drain(resp)
	switch resp.StatusCode {
	case http.StatusCreated, http.StatusNoContent:
		return a.written(ctx, p, resp.Header.Get("ETag"), fileID(resp.Header), body.Size())
	case http.StatusPreconditionFailed:
		return adapter.Entry{}, errs.New(errs.Exists, "")
	case http.StatusConflict, http.StatusNotFound:
		return adapter.Entry{}, errs.New(errs.NoFolder, "")
	}
	return adapter.Entry{}, a.c.Status(resp)
}

// Mkdir makes one folder.
func (a *Adapter) Mkdir(ctx context.Context, p string) (adapter.Entry, error) {
	resp, err := a.do(ctx, "MKCOL", a.fileURL(p), nil, nil)
	if err != nil {
		return adapter.Entry{}, err
	}
	drain(resp)
	switch resp.StatusCode {
	case http.StatusCreated:
		e, err := a.Stat(ctx, p)
		if err != nil {
			return adapter.Entry{Path: names.NFC(p), Kind: adapter.KindFolder}, nil
		}
		return e, nil
	case http.StatusMethodNotAllowed:
		return adapter.Entry{}, errs.New(errs.Exists, "")
	case http.StatusConflict, http.StatusNotFound:
		return adapter.Entry{}, errs.New(errs.NoFolder, "")
	}
	return adapter.Entry{}, a.c.Status(resp)
}

// Move renames or moves src to dst, never onto an existing item. A file
// moves only while it is still at src's version.
func (a *Adapter) Move(ctx context.Context, src adapter.Entry, dst string) (adapter.Entry, error) {
	cur, _, err := a.stat(ctx, src.Path)
	if errs.Is(err, errs.NotFound) {
		return adapter.Entry{}, a.gone(ctx, src.ID)
	}
	if err != nil {
		return adapter.Entry{}, err
	}
	if src.ID != "" && cur.ID != src.ID {
		return adapter.Entry{}, a.gone(ctx, src.ID)
	}
	if cur.Root {
		return adapter.Entry{}, errs.New(errs.Refused, "root")
	}
	if cur.Editing != "" {
		return adapter.Entry{}, errs.New(errs.Locked, cur.Editing)
	}
	if !cur.IsDir() && src.Version != "" && trimTag(cur.Version) != trimTag(src.Version) {
		return adapter.Entry{}, errs.New(errs.Changed, "")
	}
	hdr := map[string]string{"Destination": a.fileURL(dst), "Overwrite": "F"}
	if !cur.IsDir() {
		hdr["If"] = "<" + a.fileURL(src.Path) + `> (["` + trimTag(cur.Version) + `"])`
	}
	resp, err := a.do(ctx, "MOVE", a.fileURL(src.Path), nil, hdr)
	if err != nil {
		return adapter.Entry{}, err
	}
	drain(resp)
	switch resp.StatusCode {
	case http.StatusCreated, http.StatusNoContent:
		e := cur
		e.Path = names.NFC(dst)
		e.Root = false
		e.TopRoot = ""
		e = a.withTop(ctx, e)
		// Nextcloud keeps tag and id on a move; the reply names both.
		if fileID(resp.Header) != cur.ID || resp.Header.Get("ETag") == "" {
			e.Version = ""
		} else {
			e.Version = resp.Header.Get("ETag")
		}
		return e, nil
	case http.StatusPreconditionFailed:
		if _, _, err := a.stat(ctx, dst); err == nil {
			return adapter.Entry{}, errs.New(errs.Exists, "")
		}
		return adapter.Entry{}, errs.New(errs.Changed, "")
	case http.StatusNotFound:
		return adapter.Entry{}, a.gone(ctx, src.ID)
	case http.StatusConflict:
		return adapter.Entry{}, errs.New(errs.NoFolder, "")
	case http.StatusLocked:
		return adapter.Entry{}, errs.New(errs.Locked, "lock")
	}
	return adapter.Entry{}, a.c.Status(resp)
}

// Reconcile finds out what became of an op without a reply: a write by its
// bytes (size and SHA-256 after a download, the id for a replace), a folder
// by path and kind, a move by the id at the destination.
func (a *Adapter) Reconcile(ctx context.Context, op adapter.Op) (string, adapter.Entry, error) {
	switch op.Type {
	case "create", "replace":
		st, err := a.Stat(ctx, op.Path)
		if errs.Is(err, errs.NotFound) {
			return adapter.NotArrived, adapter.Entry{}, nil
		}
		if err != nil {
			return "", adapter.Entry{}, err
		}
		if st.IsDir() || st.Size != op.Size {
			return adapter.NotArrived, adapter.Entry{}, nil
		}
		if op.Type == "replace" && op.Base != nil && op.Base.ID != "" && st.ID != op.Base.ID {
			return adapter.NotArrived, adapter.Entry{}, nil
		}
		h := sha256.New()
		e, err := a.Download(ctx, op.Path, h)
		if err != nil {
			return "", adapter.Entry{}, err
		}
		if hex.EncodeToString(h.Sum(nil)) != op.SHA256 {
			return adapter.NotArrived, adapter.Entry{}, nil
		}
		return adapter.Arrived, e, nil
	case "mkdir":
		st, err := a.Stat(ctx, op.Path)
		if errs.Is(err, errs.NotFound) {
			return adapter.NotArrived, adapter.Entry{}, nil
		}
		if err != nil {
			return "", adapter.Entry{}, err
		}
		if st.IsDir() {
			return adapter.Arrived, st, nil
		}
		return adapter.NotArrived, adapter.Entry{}, nil
	case "move":
		if op.Base == nil {
			return adapter.NotArrived, adapter.Entry{}, nil
		}
		st, err := a.Stat(ctx, op.Dest)
		if errs.Is(err, errs.NotFound) {
			return adapter.NotArrived, adapter.Entry{}, nil
		}
		if err != nil {
			return "", adapter.Entry{}, err
		}
		if st.ID == op.Base.ID {
			return adapter.Arrived, st, nil
		}
		return adapter.NotArrived, adapter.Entry{}, nil
	}
	return adapter.NotArrived, adapter.Entry{}, nil
}
