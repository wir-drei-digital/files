//go:build !proxyonly

package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/store"
)

// fakeNextcloud serves Login Flow v2: the flow is approved after approveAfter
// polls; server and login of the result can be changed.
type fakeNextcloud struct {
	srv          *httptest.Server
	polls        atomic.Int32
	approveAfter int32
	// hiccup answers the first poll with this status (503, 429).
	hiccup       int
	loginName    string
	resultServer string
	pollEndpoint string
	userAgent    string
	revoked      atomic.Int32
}

func newFake(t *testing.T) *fakeNextcloud {
	f := &fakeNextcloud{approveAfter: 2, loginName: "agent"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/index.php/login/v2":
			f.userAgent = r.Header.Get("User-Agent")
			ep := f.pollEndpoint
			if ep == "" {
				ep = f.srv.URL + "/index.php/login/v2/poll"
			}
			json.NewEncoder(w).Encode(map[string]any{
				"poll":  map[string]string{"token": "tok", "endpoint": ep},
				"login": f.srv.URL + "/index.php/login/v2/flow/abc",
			})
		case r.Method == "POST" && r.URL.Path == "/index.php/login/v2/poll":
			r.ParseForm()
			if r.Form.Get("token") != "tok" {
				w.WriteHeader(400)
				return
			}
			if n := f.polls.Add(1); n < f.approveAfter {
				if n == 1 && f.hiccup != 0 {
					w.WriteHeader(f.hiccup)
					return
				}
				w.WriteHeader(404)
				return
			}
			srv := f.resultServer
			if srv == "" {
				srv = f.srv.URL
			}
			json.NewEncoder(w).Encode(map[string]string{"server": srv, "loginName": f.loginName, "appPassword": "app-pw"})
		case r.Method == "DELETE" && r.URL.Path == "/ocs/v2.php/core/apppassword":
			if u, p, ok := r.BasicAuth(); !ok || u == "" || p != "app-pw" || r.Header.Get("OCS-APIRequest") != "true" {
				w.WriteHeader(401)
				return
			}
			f.revoked.Add(1)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeNextcloud) flow() *Flow {
	return &Flow{Server: f.srv.URL, UserAgent: "files CLI on testhost", AllowCustomBase: true,
		Poll: time.Millisecond, Timeout: 5 * time.Second}
}

func TestLoginFlow(t *testing.T) {
	f := newFake(t)
	fl := f.flow()
	var shown string
	fl.Show = func(u string) { shown = u }
	c, err := fl.Nextcloud(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.Login != "agent" || c.Secret != "app-pw" || c.Server != f.srv.URL {
		t.Fatalf("credential %+v", c)
	}
	if !strings.HasSuffix(shown, "/flow/abc") || f.userAgent != "files CLI on testhost" {
		t.Fatalf("shown %q ua %q", shown, f.userAgent)
	}
}

func TestLoginRefusesForeignPollEndpoint(t *testing.T) {
	f := newFake(t)
	f.pollEndpoint = "https://evil.example/poll"
	_, err := f.flow().Nextcloud(context.Background())
	if !errs.Is(err, errs.Refused, "other_account") {
		t.Fatalf("got %v", err)
	}
	if f.polls.Load() != 0 {
		t.Fatal("polled a foreign endpoint")
	}
}

func TestLoginOtherServerIsRevoked(t *testing.T) {
	f := newFake(t)
	f.resultServer = "https://other.example"
	_, err := f.flow().Nextcloud(context.Background())
	if !errs.Is(err, errs.Refused, "other_account") || f.revoked.Load() != 1 {
		t.Fatalf("err %v revoked %d", err, f.revoked.Load())
	}
}

func TestLoginTimesOut(t *testing.T) {
	f := newFake(t)
	f.approveAfter = 1 << 30
	fl := f.flow()
	fl.Timeout = 20 * time.Millisecond
	_, err := fl.Nextcloud(context.Background())
	if !errs.Is(err, errs.Auth, "not_connected") {
		t.Fatalf("got %v", err)
	}
}

func TestLoginSurvivesAHiccup(t *testing.T) {
	for _, code := range []int{503, 502, 429} {
		f := newFake(t)
		f.approveAfter = 3
		f.hiccup = code
		if _, err := f.flow().Nextcloud(context.Background()); err != nil {
			t.Fatalf("%d during the poll ended the sign-in: %v", code, err)
		}
	}
}

func TestServerWithUserinfoRefused(t *testing.T) {
	if _, err := CheckServer("https://u:p@cloud.example.ch", false); err == nil {
		t.Fatal("userinfo accepted")
	}
}

func TestCheckServerWantsHTTPS(t *testing.T) {
	if _, err := CheckServer("http://cloud.example.ch", false); err == nil {
		t.Fatal("plain http accepted")
	}
	if _, err := CheckServer("https://cloud.example.ch/nc/", false); err != nil {
		t.Fatal(err)
	}
}

func TestRevoke(t *testing.T) {
	f := newFake(t)
	if err := Revoke(context.Background(), nil, f.srv.URL, Credential{Login: "agent", Secret: "app-pw"}); err != nil || f.revoked.Load() != 1 {
		t.Fatalf("err %v revoked %d", err, f.revoked.Load())
	}
	// An app password that is gone already answers 401: fine.
	if err := Revoke(context.Background(), nil, f.srv.URL, Credential{Login: "agent", Secret: "old"}); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialRoundTrip(t *testing.T) {
	st, err := store.Open(store.StorageKeychain, t.TempDir(), "firma", &store.MemKeychain{})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := Load(st); err != nil || c != nil {
		t.Fatalf("empty store: %v %v", c, err)
	}
	want := Credential{Backend: "nextcloud", Server: "https://cloud.example.ch", Login: "agent", Secret: "s"}
	if err := Save(st, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(st)
	if err != nil || *got != want {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestReadToken(t *testing.T) {
	if tok, err := ReadToken(strings.NewReader("  abc \nrest")); err != nil || tok != "abc" {
		t.Fatalf("%q %v", tok, err)
	}
	if _, err := ReadToken(strings.NewReader("\n")); !errs.Is(err, errs.Usage) {
		t.Fatalf("got %v", err)
	}
}

func TestSigners(t *testing.T) {
	r, _ := http.NewRequest("GET", "https://x", nil)
	Bearer{"t"}.Sign(r)
	if r.Header.Get("Authorization") != "Bearer t" {
		t.Fatal("bearer")
	}
	Basic{"u", "p"}.Sign(r)
	if u, p, ok := r.BasicAuth(); !ok || u != "u" || p != "p" {
		t.Fatal("basic")
	}
}
