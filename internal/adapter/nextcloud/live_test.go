package nextcloud

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wir-drei-digital/files/internal/adapter/conformance"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/httpx"
)

// The live suite runs against the Nextcloud of e2e/nextcloud (compose.yaml
// and setup.sh): FILES_LIVE=1 go test ./internal/adapter/nextcloud/.

func liveBase() string {
	if u := os.Getenv("FILES_E2E_URL"); u != "" {
		return u
	}
	return "http://127.0.0.1:8090"
}

func appPassword(t *testing.T, user string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "e2e", "nextcloud", ".state", user+".apppassword"))
	if err != nil {
		t.Fatalf("run e2e/nextcloud/setup.sh first: %v", err)
	}
	return strings.TrimSpace(string(b))
}

type basicSigner struct{ user, pw string }

func (s basicSigner) Sign(r *http.Request) error { r.SetBasicAuth(s.user, s.pw); return nil }

// dropReply forwards the next final upload MOVE and then loses its reply.
type dropReply struct {
	next http.RoundTripper
	arm  atomic.Bool
}

func (d *dropReply) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := d.next.RoundTrip(r)
	if err == nil && r.Method == "MOVE" && strings.HasSuffix(r.URL.Path, "/.file") && d.arm.CompareAndSwap(true, false) {
		resp.Body.Close()
		return nil, errors.New("connection reset by peer")
	}
	return resp, err
}

// human acts as another user of the same team folder, over plain WebDAV.
type human struct {
	t    *testing.T
	user string
	pw   string
}

func (h human) req(method, p string, body io.Reader, hdr map[string]string) int {
	h.t.Helper()
	req, _ := http.NewRequest(method, liveBase()+"/remote.php/dav/files/"+h.user+"/"+escape(p), body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	req.SetBasicAuth(h.user, h.pw)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func (h human) Put(p, data string) {
	h.Folder(dir(p))
	if c := h.req("PUT", p, strings.NewReader(data), nil); c >= 300 {
		h.t.Fatalf("human put %s: %d", p, c)
	}
}

func (h human) Folder(p string) {
	if p == "" {
		return
	}
	cur := ""
	for _, seg := range strings.Split(p, "/") {
		cur = strings.TrimPrefix(cur+"/"+seg, "/")
		h.req("MKCOL", cur, nil, nil)
	}
}

func (h human) Rename(src, dst string) {
	if c := h.req("MOVE", src, nil, map[string]string{"Destination": liveBase() + "/remote.php/dav/files/" + h.user + "/" + escape(dst)}); c >= 300 {
		h.t.Fatalf("human rename: %d", c)
	}
}

// lock takes a files_lock user lock, as a person opening the file would.
func (h human) lock(p string) {
	if c := h.req("LOCK", p, nil, map[string]string{"X-User-Lock": "1"}); c >= 300 {
		h.t.Fatalf("human lock: %d", c)
	}
	h.t.Cleanup(func() { h.req("UNLOCK", p, nil, map[string]string{"X-User-Lock": "1"}) })
}

func dir(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return ""
}

func liveAdapter(t *testing.T, tr http.RoundTripper) *Adapter {
	t.Helper()
	st, err := copies.Open(t.TempDir(), "live")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(liveBase())
	c, err := httpx.New(httpx.Options{
		Base: liveBase(), Routes: Routes(u.Path, "daniel"), AllowCustomBase: true,
		Signer: basicSigner{"daniel", appPassword(t, "daniel")}, Store: st,
		Policy: httpx.Policy{StopOn401: true, LockoutOn429: 30 * 60 * 1e9}, Transport: tr,
	})
	if err != nil {
		t.Fatal(err)
	}
	return New(c, Options{User: "daniel"})
}

func TestLiveConformance(t *testing.T) {
	if os.Getenv("FILES_LIVE") != "1" {
		t.Skip("FILES_LIVE=1 runs against the e2e Nextcloud")
	}
	conformance.Run(t, func(t *testing.T) conformance.Env {
		b := make([]byte, 4)
		rand.Read(b)
		root := fmt.Sprintf("Brand/conf-%s", hex.EncodeToString(b))
		h := human{t: t, user: "michael", pw: appPassword(t, "michael")}
		h.Folder(root)
		t.Cleanup(func() { h.req("DELETE", root, nil, nil) })
		drop := &dropReply{next: http.DefaultTransport}
		return conformance.Env{
			Adapter:       liveAdapter(t, drop),
			Human:         h,
			Root:          root,
			LoseNextReply: func() { drop.arm.Store(true) },
			Edit:          h.lock,
		}
	})
}
