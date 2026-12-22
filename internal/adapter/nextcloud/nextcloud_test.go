package nextcloud

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/guard"
	"github.com/wir-drei-digital/files/internal/httpx"
)

// fake answers with the measured replies of Nextcloud 35 for one item.
func fakeAdapter(t *testing.T, base string, h http.HandlerFunc) (*Adapter, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	st, err := copies.Open(t.TempDir(), "nc")
	if err != nil {
		t.Fatal(err)
	}
	c, err := httpx.New(httpx.Options{Base: srv.URL + base, Routes: Routes(base, "daniel"), AllowCustomBase: true,
		Store: st, Policy: httpx.Policy{StopOn401: true, LockoutOn429: 30 * time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	return New(c, Options{User: "daniel", Sleep: func(time.Duration) {}}), &hits
}

func TestPathOf(t *testing.T) {
	a, _ := fakeAdapter(t, "/nextcloud", func(http.ResponseWriter, *http.Request) {})
	for href, want := range map[string]string{
		"/nextcloud/remote.php/dav/files/daniel/":                             "",
		"/nextcloud/remote.php/dav/files/daniel":                              "",
		"/nextcloud/remote.php/dav/files/daniel/Brand/":                       "Brand",
		"/nextcloud/remote.php/dav/files/daniel/Projekte%20Michael/a%2bb.txt": "Projekte Michael/a+b.txt",
		"/nextcloud/remote.php/dav/files/daniel/Bu%cc%88ro":                   "Büro", // NFD comes back NFC
	} {
		got, ok := a.pathOf(href)
		if !ok || got != want {
			t.Errorf("%s: %q %v, want %q", href, got, ok, want)
		}
	}
	if _, ok := a.pathOf("/nextcloud/remote.php/dav/files/michael/x"); ok {
		t.Error("another user's href accepted")
	}
}

func TestRoutesStayInTheUsersArea(t *testing.T) {
	g := &guard.Guard{Routes: Routes("", "daniel")}
	for _, tc := range []struct {
		method, path string
		hdr          map[string]string
		ok           bool
	}{
		{"PROPFIND", "/remote.php/dav/files/daniel/a.txt", nil, true},
		{"PROPFIND", "/remote.php/dav/files/michael/a.txt", nil, false},
		{"GET", "/remote.php/dav/files/daniel/../michael/a.txt", nil, false},
		{"PUT", "/remote.php/dav/files/daniel/a.txt", nil, false}, // no single PUT
		{"DELETE", "/remote.php/dav/files/daniel/a.txt", nil, false},
		{"DELETE", "/remote.php/dav/uploads/daniel/files-abc123", nil, true},
		{"MOVE", "/remote.php/dav/uploads/daniel/files-abc/.file", map[string]string{"Destination": "/remote.php/dav/files/daniel/a.txt"}, false},
		{"MOVE", "/remote.php/dav/uploads/daniel/files-abc/.file", map[string]string{"Destination": "/remote.php/dav/files/daniel/a.txt", "If": `</remote.php/dav/files/daniel/a.txt> (["abc"])`}, true},
		{"MOVE", "/remote.php/dav/uploads/daniel/files-abc/.file", map[string]string{"Destination": "/remote.php/dav/files/daniel/a.txt", "Overwrite": "F"}, true},
		{"MOVE", "/remote.php/dav/files/daniel/a.txt", map[string]string{"Destination": "/remote.php/dav/files/daniel/b.txt"}, false},
		{"MOVE", "/remote.php/dav/files/daniel/a.txt", map[string]string{"Destination": "/remote.php/dav/files/daniel/b.txt", "Overwrite": "F"}, true},
		{"SEARCH", "/remote.php/dav/", nil, true},
	} {
		req, _ := http.NewRequest(tc.method, "https://cloud.example.ch"+tc.path, nil)
		for k, v := range tc.hdr {
			req.Header.Set(k, v)
		}
		if err := g.Check(req); (err == nil) != tc.ok {
			t.Errorf("%s %s %v: %v", tc.method, tc.path, tc.hdr, err)
		}
	}
}

// A login may hold characters the address escapes (a space, an apostrophe, an
// umlaut from LDAP). The guard sees the decoded path, so every request the
// adapter builds for such a login has to match its routes, and no other
// login's area does.
func TestLoginsThatNeedEscaping(t *testing.T) {
	for _, login := range []string{"daniel", "anna@example.ch", "Anna Muster", "o'brien", "Jörg", "a,b", "50%", "a%20b", "x+y", "a.b"} {
		g := &guard.Guard{Routes: Routes("/nextcloud", login)}
		st, err := copies.Open(t.TempDir(), "nc")
		if err != nil {
			t.Fatal(err)
		}
		c, err := httpx.New(httpx.Options{Base: "https://cloud.example.ch/nextcloud", Routes: Routes("/nextcloud", login),
			AllowCustomBase: true, Store: st})
		if err != nil {
			t.Fatal(err)
		}
		a := New(c, Options{User: login})
		file, upload := a.fileURL("Brand/Ä Bericht, 50% #1.docx"), a.uploadURL("files-abc123", "")
		for _, tc := range []struct {
			method, url string
			hdr         map[string]string
		}{
			{"PROPFIND", a.fileURL(""), nil},
			{"GET", file, nil},
			{"MKCOL", file, nil},
			{"MKCOL", upload, nil},
			{"PUT", a.uploadURL("files-abc123", "00001"), nil},
			{"DELETE", upload, nil},
			{"MOVE", a.uploadURL("files-abc123", ".file"), map[string]string{"Destination": file, "If": "<" + file + `> (["abc"])`}},
			{"MOVE", file, map[string]string{"Destination": a.fileURL("b.docx"), "Overwrite": "F"}},
		} {
			req, err := http.NewRequest(tc.method, tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.hdr {
				req.Header.Set(k, v)
			}
			if err := g.Check(req); err != nil {
				t.Errorf("login %q: %s %s refused: %v", login, tc.method, tc.url, err)
			}
			for _, other := range []string{"anna", "aXb", "a b", login + "x"} {
				og := &guard.Guard{Routes: Routes("/nextcloud", other)}
				if err := og.Check(req); err == nil {
					t.Errorf("login %q reached the area of %q: %s", other, login, tc.url)
				}
			}
		}
	}
}

func TestTrimTag(t *testing.T) {
	for in, want := range map[string]string{`"abc"`: "abc", "abc": "abc", `W/"abc"`: "abc", `"abc-gzip"`: "abc-gzip", "": ""} {
		if got := trimTag(in); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

func TestSearchLiteralIsEscaped(t *testing.T) {
	if got := likeLiteral(`100% sicher_v2 & <x>`); got != `100\% sicher\_v2 &amp; &lt;x&gt;` {
		t.Fatalf("got %q", got)
	}
}

func TestFileIDFromHeader(t *testing.T) {
	h := http.Header{"Oc-Fileid": {"00000243ocs93sjwcznm"}}
	if got := fileID(h); got != "243" {
		t.Fatalf("got %q", got)
	}
}

const statReply = `<?xml version="1.0"?>
<d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns" xmlns:nc="http://nextcloud.org/ns">
<d:response><d:href>/remote.php/dav/files/daniel/Brand/a.txt</d:href><d:propstat><d:prop>
<d:getlastmodified>Thu, 10 Dec 2026 12:00:00 GMT</d:getlastmodified><d:getetag>&quot;e1&quot;</d:getetag>
<d:getcontentlength>2</d:getcontentlength><d:resourcetype/><oc:fileid>7</oc:fileid><oc:permissions>RMGDNVW</oc:permissions>
<nc:lock>%LOCK%</nc:lock><nc:lock-owner>michael</nc:lock-owner><nc:lock-owner-type>%TYPE%</nc:lock-owner-type>
</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`

func TestLockShowsAsEditing(t *testing.T) {
	for _, tc := range []struct{ lock, typ, want string }{{"", "", ""}, {"1", "0", "lock"}, {"1", "1", "editing"}} {
		body := strings.NewReplacer("%LOCK%", tc.lock, "%TYPE%", tc.typ).Replace(statReply)
		a, hits := fakeAdapter(t, "", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Date", "Thu, 10 Dec 2026 12:00:05 GMT")
			w.WriteHeader(207)
			w.Write([]byte(body))
		})
		a.roots = map[string]bool{}
		e, err := a.Stat(t.Context(), "Brand/a.txt")
		if err != nil || e.Editing != tc.want || e.ID != "7" || e.Size != 2 || !e.Writable {
			t.Fatalf("%+v %v", e, err)
		}
		if tc.want != "" {
			base := e
			base.Editing = ""
			_, err := a.Replace(t.Context(), "Brand/a.txt", base, bytesBody("xy"))
			if !errs.Is(err, errs.Locked) || hits.Load() != 2 {
				t.Fatalf("replace of a locked file: %v after %d requests", err, hits.Load())
			}
		}
	}
}

// A size change under the same tag is a human write within the second of
// the tag: changed, nothing sent.
func TestSameTagOtherSizeIsChanged(t *testing.T) {
	body := strings.NewReplacer("%LOCK%", "", "%TYPE%", "").Replace(statReply)
	a, hits := fakeAdapter(t, "", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(207)
		w.Write([]byte(body))
	})
	a.roots = map[string]bool{}
	base := adapter.Entry{Path: "Brand/a.txt", Version: `"e1"`, ID: "7", Size: 5}
	_, err := a.Replace(t.Context(), "Brand/a.txt", base, bytesBody("xy"))
	if !errs.Is(err, errs.Changed) || hits.Load() != 1 {
		t.Fatalf("%v after %d requests", err, hits.Load())
	}
}

type bytesBody string

func (b bytesBody) ReadAt(p []byte, off int64) (int, error) {
	return strings.NewReader(string(b)).ReadAt(p, off)
}
func (b bytesBody) Size() int64 { return int64(len(b)) }
