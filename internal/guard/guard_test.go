package guard

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wir-drei-digital/files/internal/errs"
)

const dav = `/remote\.php/dav/files/[^/]+/.*`
const uploads = `/remote\.php/dav/uploads/[^/]+/.*`

func nextcloudRoutes() []Route {
	return []Route{
		R("PROPFIND", dav, Read),
		R("GET", dav, Read),
		R("MKCOL", uploads, Staging),
		R("PUT", uploads, Staging),
		R("MOVE", uploads+`/\.file`, Replace),
		R("MKCOL", dav, Mkdir),
		R("MOVE", dav, Move),
	}
}

func newGuard(t *testing.T) (*Guard, *int) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	t.Cleanup(srv.Close)
	return &Guard{Next: http.DefaultTransport, Routes: nextcloudRoutes()}, &hits
}

func req(t *testing.T, method, url string, h map[string]string) *http.Request {
	r, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return r
}

const base = "https://cloud.example.ch"

func TestGuardRefusals(t *testing.T) {
	g, _ := newGuard(t)
	dest := base + "/remote.php/dav/files/daniel/Brand/Angebot.docx"
	cases := []struct {
		name   string
		r      *http.Request
		refuse bool
	}{
		{"read", req(t, "GET", dest, nil), false},
		{"unregistered", req(t, "DELETE", dest, nil), true},
		{"PUT straight onto a file", req(t, "PUT", dest, nil), true},
		{"move without Overwrite", req(t, "MOVE", dest, map[string]string{"Destination": dest + "x"}), true},
		{"move with If on source only", req(t, "MOVE", dest, map[string]string{"Destination": dest + "x", "If": `<` + dest + `> (["abc"])`}), true},
		{"move with Overwrite T", req(t, "MOVE", dest, map[string]string{"Destination": dest + "x", "Overwrite": "T"}), true},
		{"move with Overwrite F", req(t, "MOVE", dest, map[string]string{"Destination": dest + "x", "Overwrite": "F"}), false},
		{"dot-dot in a staging path", req(t, "PUT", base+"/remote.php/dav/uploads/daniel/../../files/daniel/a", nil), true},
		{"encoded dot-dot in a staging path", req(t, "PUT", base+"/remote.php/dav/uploads/daniel/%2e%2e/x", nil), true},
		{"encoded slash", req(t, "PUT", base+"/remote.php/dav/uploads/daniel/a%2Fb", nil), true},
		{"encoded backslash", req(t, "PUT", base+"/remote.php/dav/uploads/daniel/a%5cb", nil), true},
		{"dot-dot in Destination", req(t, "MOVE", dest, map[string]string{"Destination": base + "/remote.php/dav/files/daniel/../x", "Overwrite": "F"}), true},
		{"assembly with If on destination", req(t, "MOVE", base+"/remote.php/dav/uploads/daniel/u1/.file", map[string]string{"Destination": dest, "If": `<` + dest + `> (["abc"])`}), false},
		{"assembly with If on another file", req(t, "MOVE", base+"/remote.php/dav/uploads/daniel/u1/.file", map[string]string{"Destination": dest, "If": `<` + dest + `.bak> (["abc"])`}), true},
		{"assembly as create", req(t, "MOVE", base+"/remote.php/dav/uploads/daniel/u1/.file", map[string]string{"Destination": dest, "Overwrite": "F"}), false},
		{"assembly without anything", req(t, "MOVE", base+"/remote.php/dav/uploads/daniel/u1/.file", map[string]string{"Destination": dest}), true},
		{"mkcol", req(t, "MKCOL", dest, nil), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := g.Check(c.r)
			if c.refuse != (err != nil) {
				t.Fatalf("refuse=%v, err=%v", c.refuse, err)
			}
			if err != nil && !errs.Is(err, errs.Refused, "no_precondition") {
				t.Fatalf("want refused/no_precondition, got %v", err)
			}
		})
	}
}

func TestGuardGraph(t *testing.T) {
	g := &Guard{Routes: []Route{
		R("PATCH", `/v1\.0/drives/[^/]+/items/[^/]+`, Move),
		R("PUT", `/v1\.0/drives/[^/]+/items/[^/]+/content`, Replace),
	}}
	u := "https://graph.microsoft.com/v1.0/drives/d/items/i"
	if g.Check(req(t, "PATCH", u, nil)) == nil {
		t.Fatal("PATCH without conflictBehavior passed")
	}
	if g.Check(req(t, "PATCH", u+"?@microsoft.graph.conflictBehavior=fail", nil)) != nil {
		t.Fatal("PATCH with conflictBehavior=fail refused")
	}
	if g.Check(req(t, "PATCH", u+"?@microsoft.graph.conflictBehavior=replace", nil)) == nil {
		t.Fatal("conflictBehavior=replace passed")
	}
	if g.Check(req(t, "PUT", u+"/content", map[string]string{"If-Match": "*"})) == nil {
		t.Fatal("If-Match: * passed as a precondition")
	}
	if g.Check(req(t, "PUT", u+"/content", map[string]string{"If-Match": `"etag"`})) != nil {
		t.Fatal("If-Match refused")
	}
}

func TestGuardProxyModeForbidsAuthorization(t *testing.T) {
	g := &Guard{Routes: nextcloudRoutes(), ProxyMode: true}
	r := req(t, "GET", base+"/remote.php/dav/files/daniel/a", map[string]string{"Authorization": "Basic x"})
	if !errs.Is(g.Check(r), errs.Refused) {
		t.Fatal("authorization passed in proxy mode")
	}
}

func TestGuardNativeNoOverwriteNeedsProof(t *testing.T) {
	r := R("POST", `/2/drive/1/files/\d+/rename`, NativeNoOverwrite)
	g := &Guard{Routes: []Route{r}}
	u := "https://api.infomaniak.com/2/drive/1/files/5/rename"
	if g.Check(req(t, "POST", u, nil)) == nil {
		t.Fatal("unproven route passed")
	}
	g.Routes[0].Proven = true
	if g.Check(req(t, "POST", u, nil)) != nil {
		t.Fatal("proven route refused")
	}
}

func TestGuardRefusesBeforeSending(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer srv.Close()
	g := &Guard{Routes: nextcloudRoutes()}
	c := &http.Client{Transport: g}
	r, _ := http.NewRequest("PUT", srv.URL+"/remote.php/dav/files/daniel/a", nil)
	if _, err := c.Do(r); err == nil {
		t.Fatal("PUT passed")
	}
	if hits != 0 || g.Sent != 0 {
		t.Fatalf("request left: hits=%d sent=%d", hits, g.Sent)
	}
}
